package promql

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/catalog"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/render.golden.json from the current renderer")

const goldenFile = "testdata/render.golden.json"

// goldenEnd is the fixed evaluation time of every golden query.
var goldenEnd = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type goldenCase struct {
	name string
	q    monitoring.QueryRequest
}

func window(fn monitoring.AggFn, d time.Duration) monitoring.Agg {
	return monitoring.Agg{Fn: fn, Range: d}
}

// testRenderer is the renderer over the built-in catalog and bindings.
func testRenderer(t testing.TB) Renderer {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadBindings(cat)
	if err != nil {
		t.Fatal(err)
	}
	return Renderer{Catalog: cat, Bindings: b}
}

func targets(ids ...string) monitoring.TargetSet {
	out := make(monitoring.TargetSet, len(ids))
	for i, id := range ids {
		out[i] = monitoring.Target{EntityID: id, Kind: "vm"}
	}
	return out
}

// goldenCases lists the queries the golden file records for a field: the
// time shapes (instant, graph, window), combining targets, collapsing and
// filtering sub-targets, top-k (one and two stages), and zero fill where the
// field has it.
func goldenCases(f monitoring.Field) []goldenCase {
	hour := time.Hour
	graph := func(q monitoring.QueryRequest) monitoring.QueryRequest {
		q.Step, q.Start, q.End = time.Minute, goldenEnd.Add(-6*time.Hour), goldenEnd
		return q
	}
	cases := []goldenCase{
		{"instant", monitoring.QueryRequest{}},
		{"graph", graph(monitoring.QueryRequest{})},
		{"graph/step=5m", monitoring.QueryRequest{Step: 5 * time.Minute, Start: goldenEnd.Add(-6 * time.Hour), End: goldenEnd}},
	}
	for _, fn := range []monitoring.AggFn{monitoring.AggAvg, monitoring.AggMin, monitoring.AggMax, monitoring.AggSum, monitoring.AggCount, monitoring.AggLast} {
		cases = append(cases,
			goldenCase{"window=" + string(fn) + "/1h", monitoring.QueryRequest{Window: window(fn, hour)}},
			goldenCase{"graph/window=" + string(fn) + "/1h", graph(monitoring.QueryRequest{Window: window(fn, hour)})},
		)
	}
	for _, fn := range []monitoring.AggFn{monitoring.AggAvg, monitoring.AggMin, monitoring.AggMax, monitoring.AggSum, monitoring.AggCount} {
		cases = append(cases,
			goldenCase{"across=" + string(fn), monitoring.QueryRequest{Across: fn}},
			goldenCase{"across=" + string(fn) + "/window=avg/1h", monitoring.QueryRequest{Across: fn, Window: window(monitoring.AggAvg, hour)}},
		)
	}
	cases = append(cases,
		goldenCase{"graph/across=avg", graph(monitoring.QueryRequest{Across: monitoring.AggAvg})},
		goldenCase{"topk=3/desc", monitoring.QueryRequest{TopK: &monitoring.TopK{N: 3, Desc: true}}},
		goldenCase{"topk=3/asc/window=max/1h", monitoring.QueryRequest{TopK: &monitoring.TopK{N: 3}, Window: window(monitoring.AggMax, hour)}},
		goldenCase{"topk=3/desc/across=max", monitoring.QueryRequest{TopK: &monitoring.TopK{N: 3, Desc: true}, Across: monitoring.AggMax}},
		goldenCase{"graph/topk=3/desc", graph(monitoring.QueryRequest{TopK: &monitoring.TopK{N: 3, Desc: true}})},
		goldenCase{"graph/topk=3/desc/window=max/1h", graph(monitoring.QueryRequest{TopK: &monitoring.TopK{N: 3, Desc: true}, Window: window(monitoring.AggMax, hour)})},
	)
	if kinds := monitoring.SubKinds(f.TargetKind()); len(kinds) > 0 {
		kind := kinds[len(kinds)-1]
		for _, fn := range []monitoring.AggFn{monitoring.AggAvg, monitoring.AggMin, monitoring.AggMax, monitoring.AggSum, monitoring.AggCount} {
			cases = append(cases, goldenCase{"within=" + string(fn), monitoring.QueryRequest{Within: &monitoring.Reduce{Kind: kind, Fn: fn}}})
		}
		cases = append(cases,
			goldenCase{"within=max/across=avg", monitoring.QueryRequest{Within: &monitoring.Reduce{Kind: kind, Fn: monitoring.AggMax}, Across: monitoring.AggAvg}},
			goldenCase{"within=sum/window=avg/1h", monitoring.QueryRequest{Within: &monitoring.Reduce{Kind: kind, Fn: monitoring.AggSum}, Window: window(monitoring.AggAvg, hour)}},
			goldenCase{"graph/within=max", graph(monitoring.QueryRequest{Within: &monitoring.Reduce{Kind: kind, Fn: monitoring.AggMax}})},
			goldenCase{"across=avg/groupby=sub", monitoring.QueryRequest{Across: monitoring.AggAvg, GroupBy: []string{kind}}},
			goldenCase{"topk=1/desc/per=sub", monitoring.QueryRequest{TopK: &monitoring.TopK{N: 1, Desc: true, PerKind: kind}}},
			goldenCase{"sub=x", monitoring.QueryRequest{Sub: map[string]string{kind: "x"}}},
			goldenCase{"graph/sub=x", graph(monitoring.QueryRequest{Sub: map[string]string{kind: "x"}})},
		)
	}
	if f.ZeroFill {
		cases = append(cases,
			goldenCase{"fillzero", monitoring.QueryRequest{FillZero: true}},
			goldenCase{"fillzero/window=max/1h", monitoring.QueryRequest{FillZero: true, Window: window(monitoring.AggMax, hour)}},
			goldenCase{"graph/fillzero", graph(monitoring.QueryRequest{FillZero: true})},
		)
	}
	return cases
}

// goldenQueries renders every golden case of every catalog field the way the
// planner does for targets that fit in one chunk. An error is recorded as its
// message, so the cases a query cannot be rendered for stay pinned too.
func goldenQueries(t testing.TB) map[string]string {
	t.Helper()
	r := testRenderer(t)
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
	for _, f := range r.Catalog.Fields() {
		if ok, _ := r.Bindings.Support(f.Name); !ok {
			_, err := r.Render(monitoring.QueryRequest{Field: f.Name, Targets: targets("a", "b")})
			record(f.Name+" | unsupported", "", err)
			continue
		}
		for _, c := range goldenCases(f) {
			q := c.q
			q.Field, q.Targets = f.Name, targets("a", "b")
			if q.Step == 0 && q.End.IsZero() {
				q.End = goldenEnd
			}
			key := f.Name + " | " + c.name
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

// normalized parses expr and prints it back, so two expressions compare equal
// when they mean the same PromQL however they are spaced or parenthesized.
func normalized(expr string) string {
	if len(expr) >= 7 && expr[:7] == "ERROR: " {
		return expr
	}
	e, err := parser.NewParser(parser.Options{}).ParseExpr(expr)
	if err != nil {
		return expr
	}
	return e.String()
}

// TestRenderGolden pins what the renderer gives for every catalog field in the
// ways views ask for it. Run go test ./internal/monitoring/backend/promql -run
// TestRenderGolden -update to accept new queries after checking the diff.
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
