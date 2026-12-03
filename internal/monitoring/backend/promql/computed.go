package promql

import (
	"maps"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// computedFn builds, per collector, the expression of a computed field: one
// value per entity id and sub-target, with no target selector and no rate
// range yet. It builds new trees on every call.
type computedFn func() map[string]parser.Expr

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

// hm is a field only hostmetrics fills.
func hm(build func() parser.Expr) computedFn {
	return func() map[string]parser.Expr {
		return map[string]parser.Expr{monitoring.CollectorHostmetrics: build()}
	}
}

// smi is a field only the nvidia_gpu receiver fills.
func smi(build func() parser.Expr) computedFn {
	return func() map[string]parser.Expr {
		return map[string]parser.Expr{monitoring.CollectorNvidiaSMI: build()}
	}
}

// amd is a field only the amd_gpu receiver fills.
func amd(build func() parser.Expr) computedFn {
	return func() map[string]parser.Expr {
		return map[string]parser.Expr{monitoring.CollectorAMDSMI: build()}
	}
}

// gpus is a field both GPU receivers fill, each from its own series.
func gpus(nvidia, amdgpu func() parser.Expr) computedFn {
	return func() map[string]parser.Expr {
		out := map[string]parser.Expr{}
		maps.Copy(out, smi(nvidia)())
		maps.Copy(out, amd(amdgpu)())
		return out
	}
}

// pick is the stored metric's series with label at value, summed per VM and
// the given sub-target labels: one value of a set the field name holds, such
// as memory.used from system_memory_usage_bytes{state="used"}.
func pick(metric, label, value string, by ...string) func() parser.Expr {
	return func() parser.Expr {
		return sumBy(sel(metric, eq(label, value)), append([]string{entity}, by...)...)
	}
}

// pickRate is pick for a counter: the per-second rate of the picked series.
func pickRate(metric, label, value string, by ...string) func() parser.Expr {
	return func() parser.Expr {
		return sumBy(rate(sel(metric, eq(label, value))), append([]string{entity}, by...)...)
	}
}

// share is the picked series over all of the metric's series, per VM and the
// given sub-target labels.
func share(metric, label, value string, by ...string) func() parser.Expr {
	return func() parser.Expr {
		keep := append([]string{entity}, by...)
		return div(sumBy(sel(metric, eq(label, value)), keep...), sumBy(sel(metric), keep...))
	}
}
