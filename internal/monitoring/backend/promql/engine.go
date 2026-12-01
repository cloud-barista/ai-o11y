package promql

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// SeriesLister returns the label sets of the stored series a selector picks.
type SeriesLister interface {
	Series(ctx context.Context, match string) ([]map[string]string, error)
}

// Engine is the query side of a Prometheus-family storage: the bindings, the
// renderer and the planner over one query API. Thanos and VictoriaMetrics
// each wrap one with what is their own (query parameters, write endpoints).
type Engine struct {
	catalog  monitoring.FieldCatalog
	bindings *Bindings
	planner  Planner
	series   SeriesLister
}

// NewEngine loads the bindings for cat and builds the engine over runner.
func NewEngine(cat monitoring.FieldCatalog, runner Runner, series SeriesLister, limits ChunkLimits) (*Engine, error) {
	if cat == nil {
		return nil, errors.New("engine needs a catalog")
	}
	b, err := LoadBindings(cat)
	if err != nil {
		return nil, err
	}
	return &Engine{
		catalog:  cat,
		bindings: b,
		planner:  Planner{Renderer: Renderer{Catalog: cat, Bindings: b}, Limits: limits, Runner: runner},
		series:   series,
	}, nil
}

// Support says whether the field is answered here, and why not.
func (e *Engine) Support(field string) (bool, string) { return e.bindings.Support(field) }

// Providers lists the collectors whose series fill the field.
func (e *Engine) Providers(field string) []string { return e.bindings.Providers(field) }

// Query answers q in the common result model. A field this storage does not
// fill answers Supported false with the reason.
func (e *Engine) Query(ctx context.Context, q monitoring.QueryRequest) (monitoring.Result, error) {
	f, err := e.catalog.Lookup(q.Field)
	if err != nil {
		return monitoring.Result{}, err
	}
	if ok, reason := e.bindings.Support(f.Name); !ok {
		return monitoring.Result{Field: f.Name, Unit: f.Unit, Supported: false, Reason: reason}, nil
	}
	ans, err := e.planner.Query(ctx, q)
	if err != nil {
		return monitoring.Result{}, err
	}
	return e.result(f, q, ans), nil
}

// SubTargets lists the values of a sub-target kind stored for a VM, such as
// its disks: the label values the series of a field of that kind carry for
// the VM's entity id.
func (e *Engine) SubTargets(ctx context.Context, t monitoring.Target, kind string) ([]string, error) {
	if e.series == nil {
		return nil, errors.New("engine cannot list series")
	}
	label, ok := e.bindings.label(kind)
	if !ok {
		return nil, fmt.Errorf("%w: no sub-target kind %q", ErrInvalidQuery, kind)
	}
	metrics := e.metricsOf(kind)
	if len(metrics) == 0 {
		return nil, fmt.Errorf("%w: no field is per %s", ErrInvalidQuery, kind)
	}
	seen := map[string]bool{}
	for _, m := range metrics {
		vs := sel(m, eq(entity, t.EntityID))
		sets, err := e.series.Series(ctx, vs.String())
		if err != nil {
			return nil, err
		}
		for _, set := range sets {
			if v := set[label]; v != "" {
				seen[v] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// metricsOf returns the stored metrics the fields per kind read, so the
// values of kind can be looked up where they are stored: a disk's device
// label in a disk metric, not a network one that shares the label name.
func (e *Engine) metricsOf(kind string) []string {
	seen := map[string]bool{}
	for _, f := range e.catalog.Fields() {
		if f.TargetKind() != kind {
			continue
		}
		bases, err := e.bindings.bases(f)
		if err != nil {
			continue
		}
		for _, b := range bases {
			parser.Inspect(b, func(n parser.Node, _ []parser.Node) error {
				if v, ok := n.(*parser.VectorSelector); ok && v.Name != "" && !strings.HasPrefix(v.Name, "system_cpu_time") {
					seen[v.Name] = true
				}
				return nil
			})
		}
		if len(seen) > 0 {
			break
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// Limits are how the engine splits a query over many targets.
func (e *Engine) Limits() ChunkLimits { return e.planner.Limits }
