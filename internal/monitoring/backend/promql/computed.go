package promql

import (
	"maps"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// lookup gives computed expressions the stored labels bindings.yaml names.
// Computed expressions name labels by our keys only, so bindings.yaml is the
// one place the stored label names are written:
//   - target is the label of a sub-target kind (monitoring.TargetDisk and the
//     others), from targets;
//   - pickLabel is the label a series is picked by its value (byState and the
//     others), from pick_labels.
type lookup struct {
	target    func(kind string) string
	pickLabel func(key string) string
}

// build builds one collector's expression of a computed field.
type build func(lbl lookup) parser.Expr

// computedFn builds, per collector, the expression of a computed field: one
// value per entity id and sub-target, with no target selector and no rate
// range yet. It builds new trees on every call.
type computedFn func(lbl lookup) map[string]parser.Expr

// computed holds the computed fields by name; computed_<area>.go fill it.
var computed = map[string]computedFn{}

func register(fields map[string]computedFn) {
	for name, fn := range fields {
		if _, dup := computed[name]; dup {
			panic("computed field registered twice: " + name)
		}
		computed[name] = fn
	}
}

// keep is the labels a value is kept apart by: the entity id and the labels
// of the given sub-target kinds.
func keep(lbl lookup, kinds ...string) []string {
	out := []string{entity}
	for _, k := range kinds {
		out = append(out, lbl.target(k))
	}
	return out
}

// hm is a field only hostmetrics fills.
func hm(b build) computedFn {
	return func(lbl lookup) map[string]parser.Expr {
		return map[string]parser.Expr{monitoring.CollectorHostmetrics: b(lbl)}
	}
}

// smi is a field only the nvidia_gpu receiver fills.
func smi(b build) computedFn {
	return func(lbl lookup) map[string]parser.Expr {
		return map[string]parser.Expr{monitoring.CollectorNvidiaSMI: b(lbl)}
	}
}

// amd is a field only the amd_gpu receiver fills.
func amd(b build) computedFn {
	return func(lbl lookup) map[string]parser.Expr {
		return map[string]parser.Expr{monitoring.CollectorAMDSMI: b(lbl)}
	}
}

// gpus is a field both GPU receivers fill, each from its own series.
func gpus(nvidia, amdgpu build) computedFn {
	return func(lbl lookup) map[string]parser.Expr {
		out := map[string]parser.Expr{}
		maps.Copy(out, smi(nvidia)(lbl))
		maps.Copy(out, amd(amdgpu)(lbl))
		return out
	}
}

// pick is the stored metric's series whose pick label key (byState and the
// others) is at value, summed per VM and the given sub-target kinds: one value
// of a set the field name holds, such as memory.used from
// system_memory_usage_bytes{state="used"}.
func pick(metric, key, value string, kinds ...string) build {
	return func(lbl lookup) parser.Expr {
		return sumBy(sel(metric, eq(lbl.pickLabel(key), value)), keep(lbl, kinds...)...)
	}
}

// pickRate is pick for a counter: the per-second rate of the picked series.
func pickRate(metric, key, value string, kinds ...string) build {
	return func(lbl lookup) parser.Expr {
		return sumBy(rate(sel(metric, eq(lbl.pickLabel(key), value))), keep(lbl, kinds...)...)
	}
}

// share is the picked series over all of the metric's series, per VM and the
// given sub-target kinds.
func share(metric, key, value string, kinds ...string) build {
	return func(lbl lookup) parser.Expr {
		by := keep(lbl, kinds...)
		return div(sumBy(sel(metric, eq(lbl.pickLabel(key), value)), by...), sumBy(sel(metric), by...))
	}
}
