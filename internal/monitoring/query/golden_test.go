package query

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/catalog"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/render.golden.json from the current renderer")

const goldenFile = "testdata/render.golden.json"

// goldenEnd is the fixed evaluation time of every golden query, so the
// expressions do not depend on when the test runs.
var goldenEnd = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// goldenCase is one way a screen asks for a row. The query names attributes
// the way a REST request does; goldenQueries turns them into series labels
// with ToSeriesLabels, as the REST handler does before the planner renders.
type goldenCase struct {
	name string
	q    monitoring.QuerySpec
}

func window(fn monitoring.AggFn, d time.Duration) monitoring.Agg {
	return monitoring.Agg{Fn: fn, Range: d}
}

// goldenCases lists the queries the golden file records for row: the
// time shapes (instant, graph, window), combining targets, collapsing the
// dimension, top-k (one and two stages), and taking the field apart by its
// attribute, with zero fill where the row has one.
func goldenCases(row monitoring.MetricRow) []goldenCase {
	hour := time.Hour
	graph := func(q monitoring.QuerySpec) monitoring.QuerySpec {
		q.Step, q.Start, q.End = time.Minute, goldenEnd.Add(-6*time.Hour), goldenEnd
		return q
	}
	cases := []goldenCase{
		{"instant", monitoring.QuerySpec{}},
		{"graph", graph(monitoring.QuerySpec{})},
		{"graph/step=5m", monitoring.QuerySpec{Step: 5 * time.Minute, Start: goldenEnd.Add(-6 * time.Hour), End: goldenEnd}},
	}
	for _, fn := range []monitoring.AggFn{monitoring.AggAvg, monitoring.AggMin, monitoring.AggMax, monitoring.AggSum, monitoring.AggCount, monitoring.AggLast} {
		cases = append(cases,
			goldenCase{"window=" + string(fn) + "/1h", monitoring.QuerySpec{Window: window(fn, hour)}},
			goldenCase{"graph/window=" + string(fn) + "/1h", graph(monitoring.QuerySpec{Window: window(fn, hour)})},
		)
	}
	for _, fn := range []monitoring.AggFn{monitoring.AggAvg, monitoring.AggMin, monitoring.AggMax, monitoring.AggSum, monitoring.AggCount} {
		cases = append(cases,
			goldenCase{"across=" + string(fn), monitoring.QuerySpec{Across: fn}},
			goldenCase{"across=" + string(fn) + "/window=avg/1h", monitoring.QuerySpec{Across: fn, Window: window(monitoring.AggAvg, hour)}},
		)
	}
	cases = append(cases,
		goldenCase{"graph/across=avg", graph(monitoring.QuerySpec{Across: monitoring.AggAvg})},
		goldenCase{"topk=3/desc", monitoring.QuerySpec{TopK: &monitoring.TopK{N: 3, Desc: true}}},
		goldenCase{"topk=3/asc/window=max/1h", monitoring.QuerySpec{TopK: &monitoring.TopK{N: 3}, Window: window(monitoring.AggMax, hour)}},
		goldenCase{"topk=3/desc/across=max", monitoring.QuerySpec{TopK: &monitoring.TopK{N: 3, Desc: true}, Across: monitoring.AggMax}},
		goldenCase{"graph/topk=3/desc", graph(monitoring.QuerySpec{TopK: &monitoring.TopK{N: 3, Desc: true}})},
		goldenCase{"graph/topk=3/desc/window=max/1h", graph(monitoring.QuerySpec{TopK: &monitoring.TopK{N: 3, Desc: true}, Window: window(monitoring.AggMax, hour)})},
	)
	if row.DimensionName != "" {
		dim := row.DimensionName
		for _, fn := range []monitoring.AggFn{monitoring.AggAvg, monitoring.AggMin, monitoring.AggMax, monitoring.AggSum, monitoring.AggCount} {
			cases = append(cases, goldenCase{"within=" + string(fn), monitoring.QuerySpec{Within: &monitoring.Reduce{Label: dim, Fn: fn}}})
		}
		cases = append(cases,
			goldenCase{"within=max/across=avg", monitoring.QuerySpec{Within: &monitoring.Reduce{Label: dim, Fn: monitoring.AggMax}, Across: monitoring.AggAvg}},
			goldenCase{"within=sum/window=avg/1h", monitoring.QuerySpec{Within: &monitoring.Reduce{Label: dim, Fn: monitoring.AggSum}, Window: window(monitoring.AggAvg, hour)}},
			goldenCase{"graph/within=max", graph(monitoring.QuerySpec{Within: &monitoring.Reduce{Label: dim, Fn: monitoring.AggMax}})},
			goldenCase{"across=avg/groupby=dim", monitoring.QuerySpec{Across: monitoring.AggAvg, GroupBy: []string{dim}}},
			goldenCase{"topk=1/desc/per=dim", monitoring.QuerySpec{TopK: &monitoring.TopK{N: 1, Desc: true, PerLabel: dim}}},
		)
	}
	if len(row.ZeroFill) > 0 {
		cases = append(cases,
			goldenCase{"fillzero", monitoring.QuerySpec{FillZero: true}},
			goldenCase{"fillzero/window=max/1h", monitoring.QuerySpec{FillZero: true, Window: window(monitoring.AggMax, hour)}},
			goldenCase{"graph/fillzero", graph(monitoring.QuerySpec{FillZero: true})},
		)
	}
	if row.Attribute != nil {
		attr := row.Attribute.Name
		cases = append(cases,
			goldenCase{"split", monitoring.QuerySpec{SplitBy: []string{attr}}},
			goldenCase{"split/window=avg/1h", monitoring.QuerySpec{SplitBy: []string{attr}, Window: window(monitoring.AggAvg, hour)}},
			goldenCase{"graph/split", graph(monitoring.QuerySpec{SplitBy: []string{attr}})},
			goldenCase{"split/across=avg/groupby=attr", monitoring.QuerySpec{SplitBy: []string{attr}, Across: monitoring.AggAvg, GroupBy: []string{attr}}},
			goldenCase{"where=bogus", monitoring.QuerySpec{Where: map[string]string{attr: "bogus"}}},
		)
		if len(row.ZeroFill) > 0 {
			cases = append(cases, goldenCase{"split/fillzero", monitoring.QuerySpec{SplitBy: []string{attr}, FillZero: true}})
		}
		for _, v := range row.Attribute.Values {
			cases = append(cases,
				goldenCase{"where=" + v, monitoring.QuerySpec{Where: map[string]string{attr: v}}},
				goldenCase{"where=" + v + "/window=max/1h", monitoring.QuerySpec{Where: map[string]string{attr: v}, Window: window(monitoring.AggMax, hour)}},
			)
			if len(row.ZeroFill) > 0 {
				cases = append(cases,
					goldenCase{"where=" + v + "/fillzero", monitoring.QuerySpec{Where: map[string]string{attr: v}, FillZero: true}},
					goldenCase{"where=" + v + "/fillzero/window=max/1h", monitoring.QuerySpec{Where: map[string]string{attr: v}, FillZero: true, Window: window(monitoring.AggMax, hour)}},
				)
			}
		}
	}
	return cases
}

// goldenQueries renders every golden case of every catalog row the way the
// planner does for targets that fit in one chunk: Render, or for a two-stage
// top-k the ranking query (RenderTopK) and the query without the top-k. An
// error is recorded as its message, so the cases a query cannot be rendered
// for stay pinned too.
func goldenQueries(t *testing.T) map[string]string {
	t.Helper()
	r := renderer(t)
	rows := catalog.Builtin()
	slices.SortFunc(rows, func(a, b monitoring.MetricRow) int { return strings.Compare(a.ID(), b.ID()) })
	out := map[string]string{}
	record := func(key, expr string, err error) {
		if _, dup := out[key]; dup {
			t.Fatalf("golden key %q recorded twice", key)
		}
		if err != nil {
			out[key] = "ERROR: " + err.Error()
			return
		}
		out[key] = expr
	}
	for _, row := range rows {
		if row.Gap != "" {
			_, err := r.Render(monitoring.QuerySpec{Metric: row.ID(), Targets: targets("a", "b")})
			record(row.ID()+" | gap", "", err)
			continue
		}
		for _, c := range goldenCases(row) {
			q := c.q
			q.Metric, q.Targets = row.ID(), targets("a", "b")
			if q.Step == 0 && q.End.IsZero() {
				q.End = goldenEnd
			}
			q = ToSeriesLabels(row, q)
			key := row.ID() + " | " + c.name
			if TwoStage(q) {
				expr, err := r.RenderTopK(q)
				record(key+" | stage1", expr, err)
				q.TopK = nil
				expr, err = r.Render(q)
				record(key+" | stage2", expr, err)
				continue
			}
			expr, err := r.Render(q)
			record(key, expr, err)
		}
	}
	return out
}

// normalized parses expr and prints it back, so two expressions compare
// equal when they mean the same PromQL however they are spaced or
// parenthesized. An error or an expression the parser refuses compares as
// written.
func normalized(expr string) string {
	if strings.HasPrefix(expr, "ERROR: ") {
		return expr
	}
	e, err := parser.NewParser(parser.Options{}).ParseExpr(expr)
	if err != nil {
		return expr
	}
	return e.String()
}

// TestRenderGolden pins what the renderer gives for every catalog row in the
// ways screens ask for it. A change to the catalog or the renderer that alters
// a query fails here; run go test ./internal/monitoring/query -run
// TestRenderGolden -update to accept the new queries after checking the diff.
func TestRenderGolden(t *testing.T) {
	got := goldenQueries(t)
	if *updateGolden {
		data, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(goldenFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenFile, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d queries to %s", len(got), goldenFile)
		return
	}
	data, err := os.ReadFile(goldenFile)
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is missing; run with -update to create it", goldenFile)
	}
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("%s: %v", goldenFile, err)
	}
	var diffs []string
	for key, w := range want {
		g, ok := got[key]
		switch {
		case !ok:
			diffs = append(diffs, fmt.Sprintf("%s: no longer rendered\n  want %s", key, w))
		case normalized(g) != normalized(w):
			diffs = append(diffs, fmt.Sprintf("%s:\n  got  %s\n  want %s", key, g, w))
		}
	}
	for key, g := range got {
		if _, ok := want[key]; !ok {
			diffs = append(diffs, fmt.Sprintf("%s: not in the golden file\n  got  %s", key, g))
		}
	}
	slices.Sort(diffs)
	for _, d := range diffs {
		t.Error(d)
	}
	if len(diffs) > 0 {
		t.Logf("%d of %d queries differ", len(diffs), len(want))
	}
}
