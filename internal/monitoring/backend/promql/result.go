package promql

import (
	"cmp"
	"math"
	"slices"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// result turns the stored series of q into the common result: each series'
// labels become its target by kind ({"vm": ..., "disk": ...}), a range result
// gets one timestamp list every series lines up with, null where a series has
// no point, and a top result keeps the ranking order.
func (e *Engine) result(f monitoring.Field, q monitoring.QueryRequest, ans Answer) monitoring.Result {
	res := monitoring.Result{Field: f.Name, Unit: f.Unit, Supported: true, Partial: ans.Partial}
	kindOf := map[string]string{entity: monitoring.TargetVM}
	for _, kind := range monitoring.SubKinds(f.TargetKind()) {
		if l, ok := e.bindings.label(kind); ok {
			kindOf[l] = kind
		}
	}
	target := func(labels map[string]string) map[string]string {
		out := map[string]string{}
		for l, v := range labels {
			if kind, ok := kindOf[l]; ok {
				out[kind] = v
			}
		}
		return out
	}
	switch {
	case q.Step > 0:
		res.Shape = monitoring.ShapeRange
		seen := map[int64]bool{}
		for _, s := range ans.Series {
			for _, p := range s.Points {
				seen[p.T.Unix()] = true
			}
		}
		for ts := range seen {
			res.Timestamps = append(res.Timestamps, ts)
		}
		slices.Sort(res.Timestamps)
		index := make(map[int64]int, len(res.Timestamps))
		for i, ts := range res.Timestamps {
			index[ts] = i
		}
		for _, s := range ans.Series {
			values := make([]*float64, len(res.Timestamps))
			for _, p := range s.Points {
				values[index[p.T.Unix()]] = number(p.V)
			}
			res.Series = append(res.Series, monitoring.ResultSeries{Target: target(s.Labels), Values: values})
		}
	default:
		res.Shape = monitoring.ShapeInstant
		if q.TopK != nil {
			res.Shape = monitoring.ShapeTop
		}
		series := slices.Clone(ans.Series)
		if q.TopK != nil {
			desc := q.TopK.Desc
			slices.SortStableFunc(series, func(a, b monitoring.Series) int {
				va, vb := last(a), last(b)
				if math.IsNaN(va) || math.IsNaN(vb) {
					return cmp.Compare(boolInt(math.IsNaN(va)), boolInt(math.IsNaN(vb)))
				}
				if desc {
					return cmp.Compare(vb, va)
				}
				return cmp.Compare(va, vb)
			})
		}
		for _, s := range series {
			res.Series = append(res.Series, monitoring.ResultSeries{Target: target(s.Labels), Value: number(last(s))})
		}
	}
	if res.Series == nil {
		res.Series = []monitoring.ResultSeries{}
	}
	return res
}

func last(s monitoring.Series) float64 {
	if len(s.Points) == 0 {
		return math.NaN()
	}
	return s.Points[len(s.Points)-1].V
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// number is v, or nil when it is not a number JSON can carry.
func number(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}
