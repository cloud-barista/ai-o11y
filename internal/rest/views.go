package rest

import (
	"slices"

	"github.com/cloud-barista/ai-o11y/internal/model"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// view is a fixed way the API shows a field: which series it keeps and how it
// combines them. The time (from, to, step) and the targets are request
// options; how the series are grouped is not, so a screen asks for a view by
// name rather than building a query.
type view struct {
	description string
	// subTargetsOnly views need a field with a sub-target.
	subTargetsOnly bool
	apply          func(f monitoring.Field, q *monitoring.QueryRequest, n int)
}

// defaultTopN is how many series top and bottom keep when n is not given.
const defaultTopN = 5

// views are the views every field can be asked for, by name.
var views = map[string]view{
	"default": {
		description: "One series per target, and per sub-target for a field that has them",
		apply:       func(monitoring.Field, *monitoring.QueryRequest, int) {},
	},
	"top": {
		description: "The n highest series (n, default 5), highest first",
		apply: func(_ monitoring.Field, q *monitoring.QueryRequest, n int) {
			q.TopK = &monitoring.TopK{N: n, Desc: true}
		},
	},
	"bottom": {
		description: "The n lowest series (n, default 5), lowest first",
		apply: func(_ monitoring.Field, q *monitoring.QueryRequest, n int) {
			q.TopK = &monitoring.TopK{N: n}
		},
	},
	"vm-sum": {
		description:    "Sub-targets added up per VM, such as every disk of a VM",
		subTargetsOnly: true,
		apply: func(f monitoring.Field, q *monitoring.QueryRequest, _ int) {
			q.Within = &monitoring.Reduce{Kind: innermost(f), Fn: monitoring.AggSum}
		},
	},
	"vm-max": {
		description:    "The highest sub-target per VM, such as the fullest file system of a VM",
		subTargetsOnly: true,
		apply: func(f monitoring.Field, q *monitoring.QueryRequest, _ int) {
			q.Within = &monitoring.Reduce{Kind: innermost(f), Fn: monitoring.AggMax}
		},
	},
	"fleet-avg": {
		description: "The average over every target asked for",
		apply:       func(_ monitoring.Field, q *monitoring.QueryRequest, _ int) { q.Across = monitoring.AggAvg },
	},
	"fleet-sum": {
		description: "The total over every target asked for",
		apply:       func(_ monitoring.Field, q *monitoring.QueryRequest, _ int) { q.Across = monitoring.AggSum },
	},
	"fleet-max": {
		description: "The highest value over every target asked for",
		apply:       func(_ monitoring.Field, q *monitoring.QueryRequest, _ int) { q.Across = monitoring.AggMax },
	},
	"fleet-min": {
		description: "The lowest value over every target asked for",
		apply:       func(_ monitoring.Field, q *monitoring.QueryRequest, _ int) { q.Across = monitoring.AggMin },
	},
}

// innermost is the sub-target kind a VM's values of f are split by last.
func innermost(f monitoring.Field) string {
	kinds := monitoring.SubKinds(f.TargetKind())
	if len(kinds) == 0 {
		return ""
	}
	return kinds[len(kinds)-1]
}

func viewNames() []string {
	names := make([]string, 0, len(views))
	for n := range views {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func viewInfos() []model.ViewInfo {
	out := make([]model.ViewInfo, 0, len(views))
	for _, n := range viewNames() {
		v := views[n]
		out = append(out, model.ViewInfo{Name: n, Description: v.description, SubTargetsOnly: v.subTargetsOnly})
	}
	return out
}
