// Package catalog is the metric catalog: the fields the API answers, kept as
// YAML under fields/ and built into the binary. It is storage neutral: names,
// units, kinds and targets only. How a storage fills a field is that storage's
// own binding (backend/promql for the Prometheus family).
package catalog

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

//go:embed fields/*.yaml fields/fields.schema.json
var files embed.FS

const schemaFile = "fields/fields.schema.json"

// Capabilities a field can require.
const (
	RequiresLinux = "os:linux"
)

// Catalog is the loaded field list.
type Catalog struct {
	fields []monitoring.Field
	byName map[string]monitoring.Field
}

var _ monitoring.FieldCatalog = (*Catalog)(nil)

// rawField is one YAML entry.
type rawField struct {
	Name        string   `yaml:"name"`
	Area        string   `yaml:"area"`
	Unit        string   `yaml:"unit"`
	Kind        string   `yaml:"kind"`
	Target      string   `yaml:"target"`
	ZeroFill    bool     `yaml:"zero_fill"`
	Requires    []string `yaml:"requires"`
	Description string   `yaml:"description"`
	Source      string   `yaml:"source"`
}

// Load reads the built-in catalog: every fields/*.yaml, each checked against
// fields.schema.json, the same schema editors read.
func Load() (*Catalog, error) {
	return load(files)
}

func load(fsys fs.FS) (*Catalog, error) {
	schema, err := compileSchema(fsys)
	if err != nil {
		return nil, err
	}
	names, err := fs.Glob(fsys, "fields/*.yaml")
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var fields []monitoring.Field
	for _, name := range names {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		fs, err := parseFile(schema, name, data)
		if err != nil {
			return nil, err
		}
		fields = append(fields, fs...)
	}
	return New(fields)
}

func compileSchema(fsys fs.FS) (*jsonschema.Schema, error) {
	data, err := fs.ReadFile(fsys, schemaFile)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", schemaFile, err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(schemaFile, doc); err != nil {
		return nil, fmt.Errorf("%s: %w", schemaFile, err)
	}
	return c.Compile(schemaFile)
}

// parseFile checks one YAML file against the schema and decodes its fields.
// The file's area must be its name, so a field is found where its area says.
func parseFile(schema *jsonschema.Schema, name string, data []byte) ([]monitoring.Field, error) {
	var generic any
	if err := yaml.Unmarshal(data, &generic); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	// Through JSON, so the schema sees what YAML made of each value: an
	// unquoted unit such as 1 stays a number and fails the string check.
	js, err := json.Marshal(generic)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if err := schema.Validate(inst); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var raws []rawField
	if err := yaml.Unmarshal(data, &raws); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	area := strings.TrimSuffix(path.Base(name), ".yaml")
	out := make([]monitoring.Field, 0, len(raws))
	for _, r := range raws {
		if r.Area != area {
			return nil, fmt.Errorf("%s: field %s has area %q; it belongs in %s.yaml", name, r.Name, r.Area, r.Area)
		}
		out = append(out, monitoring.Field{
			Name: r.Name, Area: r.Area, Unit: r.Unit, Kind: monitoring.MetricKind(r.Kind),
			Target: r.Target, ZeroFill: r.ZeroFill, Requires: r.Requires,
			Description: r.Description, Source: r.Source,
		})
	}
	return out, nil
}

// New builds a catalog from fields, refusing a name used twice.
func New(fields []monitoring.Field) (*Catalog, error) {
	c := &Catalog{byName: make(map[string]monitoring.Field, len(fields))}
	for _, f := range fields {
		if f.Name == "" {
			return nil, fmt.Errorf("a field has no name")
		}
		if _, dup := c.byName[f.Name]; dup {
			return nil, fmt.Errorf("field %s is defined twice", f.Name)
		}
		c.byName[f.Name] = f
		c.fields = append(c.fields, f)
	}
	return c, nil
}

// Lookup returns the field with name.
func (c *Catalog) Lookup(name string) (monitoring.Field, error) {
	f, ok := c.byName[name]
	if !ok {
		return monitoring.Field{}, fmt.Errorf("%w: %s", monitoring.ErrUnknownField, name)
	}
	return f, nil
}

// Fields returns every field, area by area in file order.
func (c *Catalog) Fields() []monitoring.Field {
	return slices.Clone(c.fields)
}
