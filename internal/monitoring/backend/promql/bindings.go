// Package promql is the storage implementation for the Prometheus family
// (Thanos, VictoriaMetrics): how each catalog field is filled from the stored
// series (bindings.yaml, computed_*.go, fill.go), how a QueryRequest becomes
// PromQL (query.go), and how the query is run over chunks of targets and
// turned into the common result (planner.go, result.go).
//
// Every storage of the family stores OTLP metrics under the same Prometheus
// names (dots to underscores, the unit and, for a counter, _total appended),
// so one set of bindings serves them all.
package promql

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/prometheus/prometheus/promql/parser"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

//go:embed bindings.yaml bindings.schema.json
var bindingFiles embed.FS

// Binding types.
const (
	bindSingle      = "single"
	bindComputed    = "computed"
	bindUnsupported = "unsupported"
)

// Keys of bindings.yaml pick_labels: the labels computed fields pick a series
// of a set by its value, such as memory.used by state="used". Computed
// expressions name these keys; pick_labels gives the stored label of each.
const (
	byState     = "state"
	byStatus    = "status"
	byDirection = "direction"
	byMIG       = "mig"
)

type binding struct {
	Type      string `yaml:"type"`
	Collector string `yaml:"collector"`
	Metric    string `yaml:"metric"`
	Reason    string `yaml:"reason"`
}

type bindingFile struct {
	Targets    map[string]string  `yaml:"targets"`
	PickLabels map[string]string  `yaml:"pick_labels"`
	Fields     map[string]binding `yaml:"fields"`
}

// Bindings say how every catalog field is filled in this storage family.
type Bindings struct {
	targets    map[string]string
	pickLabels map[string]string
	fields     map[string]binding
}

// LoadBindings reads bindings.yaml, checks it against bindings.schema.json
// and against cat: every catalog field is bound once, every computed field has
// its expression and every expression its field, and every sub-target kind a
// field or a computed expression uses, and every pick label key a computed
// expression uses, has a label.
func LoadBindings(cat monitoring.FieldCatalog) (*Bindings, error) {
	data, err := bindingFiles.ReadFile("bindings.yaml")
	if err != nil {
		return nil, err
	}
	schemaData, err := bindingFiles.ReadFile("bindings.schema.json")
	if err != nil {
		return nil, err
	}
	if err := checkSchema(schemaData, data); err != nil {
		return nil, fmt.Errorf("bindings.yaml: %w", err)
	}
	var file bindingFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("bindings.yaml: %w", err)
	}
	b := &Bindings{targets: file.Targets, pickLabels: file.PickLabels, fields: file.Fields}
	return b, b.check(cat)
}

func checkSchema(schemaData, data []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaData))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("bindings.schema.json", doc); err != nil {
		return err
	}
	schema, err := c.Compile("bindings.schema.json")
	if err != nil {
		return err
	}
	var generic any
	if err := yaml.Unmarshal(data, &generic); err != nil {
		return err
	}
	js, err := json.Marshal(generic)
	if err != nil {
		return err
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		return err
	}
	return schema.Validate(inst)
}

func (b *Bindings) check(cat monitoring.FieldCatalog) error {
	known := map[string]bool{}
	for _, f := range cat.Fields() {
		known[f.Name] = true
		bd, ok := b.fields[f.Name]
		if !ok {
			return fmt.Errorf("bindings.yaml: catalog field %s is not bound", f.Name)
		}
		for _, kind := range monitoring.SubKinds(f.TargetKind()) {
			if b.targets[kind] == "" {
				return fmt.Errorf("bindings.yaml: field %s is per %s, which targets gives no label", f.Name, kind)
			}
		}
		fn, has := computed[f.Name]
		if has {
			if err := b.checkComputed(f.Name, fn); err != nil {
				return err
			}
		}
		switch {
		case bd.Type == bindComputed && !has:
			return fmt.Errorf("field %s is computed but has no expression in computed_*.go", f.Name)
		case bd.Type != bindComputed && has:
			return fmt.Errorf("field %s has an expression in computed_*.go but is bound as %s", f.Name, bd.Type)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b.fields)) {
		if !known[name] {
			return fmt.Errorf("bindings.yaml: %s is not a catalog field", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(computed)) {
		if !known[name] {
			return fmt.Errorf("computed_*.go: %s is not a catalog field", name)
		}
	}
	return nil
}

// checkComputed builds the expressions of computed field name and fails if
// they name a sub-target kind targets gives no label for, or a pick label key
// pick_labels gives no label for.
func (b *Bindings) checkComputed(name string, fn computedFn) error {
	var kinds, keys []string
	record := func(from func(string) (string, bool), missing *[]string) func(string) string {
		return func(k string) string {
			l, ok := from(k)
			if !ok && !slices.Contains(*missing, k) {
				*missing = append(*missing, k)
			}
			return l
		}
	}
	fn(lookup{target: record(b.label, &kinds), pickLabel: record(b.pickLabel, &keys)})
	if len(kinds) > 0 {
		return fmt.Errorf("bindings.yaml: computed field %s is per %v, which targets gives no label", name, kinds)
	}
	if len(keys) > 0 {
		return fmt.Errorf("bindings.yaml: computed field %s picks by %v, which pick_labels gives no label", name, keys)
	}
	return nil
}

// lookup is the stored labels for computed expressions. LoadBindings has
// checked every kind and key they use has one, so a missing label is a bug.
func (b *Bindings) lookup() lookup {
	return lookup{
		target: func(kind string) string {
			l, ok := b.label(kind)
			if !ok {
				panic("bindings.yaml: targets gives no label for sub-target kind " + kind)
			}
			return l
		},
		pickLabel: func(key string) string {
			l, ok := b.pickLabel(key)
			if !ok {
				panic("bindings.yaml: pick_labels gives no label for key " + key)
			}
			return l
		},
	}
}

// pickLabel is the stored label of a pick label key.
func (b *Bindings) pickLabel(key string) (string, bool) {
	l, ok := b.pickLabels[key]
	return l, ok && l != ""
}

// label is the stored label of a sub-target kind.
func (b *Bindings) label(kind string) (string, bool) {
	l, ok := b.targets[kind]
	return l, ok && l != ""
}

// groupLabels are the labels one value of f is kept apart by: the entity id
// and the labels of its sub-target kinds.
func (b *Bindings) groupLabels(f monitoring.Field) []string {
	out := []string{entity}
	for _, kind := range monitoring.SubKinds(f.TargetKind()) {
		l, _ := b.label(kind)
		out = append(out, l)
	}
	return out
}

// Support says whether the field is answered here, and why not.
func (b *Bindings) Support(field string) (bool, string) {
	bd, ok := b.fields[field]
	switch {
	case !ok:
		return false, "Unknown field"
	case bd.Type == bindUnsupported:
		return false, bd.Reason
	default:
		return true, ""
	}
}

// Providers lists the collectors whose series fill the field.
func (b *Bindings) Providers(field string) []string {
	bd := b.fields[field]
	switch bd.Type {
	case bindSingle:
		return []string{bd.Collector}
	case bindComputed:
		return slices.Sorted(maps.Keys(computed[field](b.lookup())))
	default:
		return nil
	}
}

// bases returns, per collector, the expression of f before a request shapes
// it: one value per entity id and sub-target. Every call builds new trees, so
// a render can change them.
func (b *Bindings) bases(f monitoring.Field) (map[string]parser.Expr, error) {
	bd, ok := b.fields[f.Name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", monitoring.ErrUnknownField, f.Name)
	}
	switch bd.Type {
	case bindSingle:
		var v parser.Expr = sel(bd.Metric)
		if f.Kind == monitoring.KindRate {
			v = rate(sel(bd.Metric))
		}
		return map[string]parser.Expr{bd.Collector: sumBy(v, b.groupLabels(f)...)}, nil
	case bindComputed:
		return computed[f.Name](b.lookup()), nil
	default:
		return nil, fmt.Errorf("field %s is not supported: %s", f.Name, bd.Reason)
	}
}

// StoredMetrics lists the stored metrics the fields read from collector's
// series, so the collector's configuration can be checked to send them all.
func (b *Bindings) StoredMetrics(cat monitoring.FieldCatalog, collector string) []string {
	seen := map[string]bool{}
	for _, f := range cat.Fields() {
		bases, err := b.bases(f)
		if err != nil {
			continue
		}
		e, ok := bases[collector]
		if !ok {
			continue
		}
		parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
			if v, ok := n.(*parser.VectorSelector); ok && v.Name != "" {
				seen[v.Name] = true
			}
			return nil
		})
	}
	return slices.Sorted(maps.Keys(seen))
}
