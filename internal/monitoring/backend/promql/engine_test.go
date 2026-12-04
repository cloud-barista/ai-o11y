package promql

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	promparser "github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/promql/promqltest"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/catalog"
)

// promqlText matches a string literal that holds PromQL: a selector with
// braces, a range, or an aggregation or rate call.
var promqlText = regexp.MustCompile(`[a-zA-Z_]\{|\[\d+[smhd]\]|\b(sum|max|min|avg|count|group|rate|topk|bottomk|label_replace|or)\s*(by\s*)?\(`)

// TestNoPromQLText: the storage implementation builds PromQL as syntax trees.
// No Go source of the package (tests aside) holds PromQL as text.
func TestNoPromQLText(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err == nil && promqlText.MatchString(s) {
				t.Errorf("%s: string literal %q looks like PromQL; build it as a syntax tree", fset.Position(lit.Pos()), s)
			}
			return true
		})
	}
}

// evalData holds an hour of samples every 30s for two VMs: CPU time in two
// modes, memory and swap by state (b has no swap, so its swap series are
// missing), two disks with reads and writes, and one NVIDIA and one AMD GPU.
func evalData() string {
	var b strings.Builder
	b.WriteString("load 30s\n")
	w := func(f string, args ...any) { fmt.Fprintf(&b, "  "+f+"\n", args...) }
	for i, id := range []string{"a", "b"} {
		w(`{__name__="system_cpu_time_seconds_total",entity_id=%q,state="idle",cpu="0"} 0+%dx120`, id, 20-10*i)
		w(`{__name__="system_cpu_time_seconds_total",entity_id=%q,state="wait",cpu="0"} 0+%dx120`, id, 10)
		w(`{__name__="system_memory_usage_bytes",entity_id=%q,state="used"} %dx120`, id, 4000*(i+1))
		w(`{__name__="system_memory_usage_bytes",entity_id=%q,state="buffered"} %dx120`, id, 500)
		for _, d := range []string{"sda", "sdb"} {
			w(`{__name__="system_disk_io_bytes_total",entity_id=%q,device=%q,direction="read"} 0+300x120`, id, d)
			w(`{__name__="system_disk_io_bytes_total",entity_id=%q,device=%q,direction="write"} 0+60x120`, id, d)
		}
	}
	w(`{__name__="system_paging_usage_bytes",entity_id="a",state="used"} 100x120`)
	w(`{__name__="system_paging_usage_bytes",entity_id="a",state="free"} 300x120`)
	w(`{__name__="nvidia_smi_utilization_gpu_percent",entity_id="a",uuid="GPU-n"} 40x120`)
	w(`{__name__="amd_smi_usage_gfx_activity_percent",entity_id="b",uuid="GPU-m"} 80x120`)
	return b.String()
}

func evalEngine(t *testing.T) *Engine {
	t.Helper()
	st := promqltest.LoadedStorage(t, evalData())
	t.Cleanup(func() { _ = st.Close() })
	runner := &engineRunner{t: t, engine: promqltest.NewTestEngine(t, false, 5*time.Minute, 50_000_000), storage: st, at: evalEnd}
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(cat, runner, nil, ChunkLimits{MaxIDs: 255, MaxConcurrent: 2})
	if err != nil {
		t.Fatal(err)
	}
	e.planner.Now = runner.now
	return e
}

var evalEnd = time.Unix(0, 0).UTC().Add(time.Hour)

// value is the instant value of field for VM id (and sub-target, if given).
func value(t *testing.T, e *Engine, q monitoring.QueryRequest, target map[string]string) (float64, bool) {
	t.Helper()
	res, err := e.Query(context.Background(), q)
	if err != nil {
		t.Fatalf("%s: %v", q.Field, err)
	}
	for _, s := range res.Series {
		match := true
		for k, v := range target {
			if s.Target[k] != v {
				match = false
			}
		}
		if match && s.Value != nil {
			return *s.Value, true
		}
	}
	return 0, false
}

// TestEvaluatedValues runs fields through the Prometheus engine and checks
// what they answer: a value picked out of a set, a share, a rate per
// sub-target, both GPU vendors, and zero fill.
func TestEvaluatedValues(t *testing.T) {
	e := evalEngine(t)
	ab := targets("a", "b")
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-6 }
	for name, tc := range map[string]struct {
		q      monitoring.QueryRequest
		target map[string]string
		want   float64
	}{
		"memory used":          {monitoring.QueryRequest{Field: "memory.used", Targets: ab}, map[string]string{"vm": "b"}, 8000},
		"memory buffers":       {monitoring.QueryRequest{Field: "memory.buffers", Targets: ab}, map[string]string{"vm": "a"}, 500},
		"cpu iowait share":     {monitoring.QueryRequest{Field: "cpu.utilization.iowait", Targets: ab}, map[string]string{"vm": "a"}, 10.0 / 30},
		"cpu busy":             {monitoring.QueryRequest{Field: "cpu.utilization", Targets: ab}, map[string]string{"vm": "b"}, 1 - 10.0/20},
		"disk read per disk":   {monitoring.QueryRequest{Field: "disk.io.read", Targets: ab}, map[string]string{"vm": "a", "disk": "sda"}, 10},
		"disk both directions": {monitoring.QueryRequest{Field: "disk.io", Targets: ab}, map[string]string{"vm": "a", "disk": "sdb"}, 12},
		"disk read vm sum":     {monitoring.QueryRequest{Field: "disk.io.read", Targets: ab, Within: &monitoring.Reduce{Kind: "disk", Fn: monitoring.AggSum}}, map[string]string{"vm": "b"}, 20},
		"disk one disk":        {monitoring.QueryRequest{Field: "disk.io.write", Targets: ab, Sub: map[string]string{"disk": "sdb"}}, map[string]string{"vm": "b", "disk": "sdb"}, 2},
		"nvidia gpu":           {monitoring.QueryRequest{Field: "gpu.utilization", Targets: ab}, map[string]string{"vm": "a", "gpu": "GPU-n"}, 0.4},
		"amd gpu":              {monitoring.QueryRequest{Field: "gpu.utilization", Targets: ab}, map[string]string{"vm": "b", "gpu": "GPU-m"}, 0.8},
		"swap share":           {monitoring.QueryRequest{Field: "paging.utilization", Targets: ab}, map[string]string{"vm": "a"}, 0.25},
		"swap filled":          {monitoring.QueryRequest{Field: "paging.used", Targets: ab, FillZero: true}, map[string]string{"vm": "b"}, 0},
	} {
		got, ok := value(t, e, tc.q, tc.target)
		if !ok || !near(got, tc.want) {
			t.Errorf("%s: %v (found %v), want %v", name, got, ok, tc.want)
		}
	}
	if _, ok := value(t, e, monitoring.QueryRequest{Field: "paging.used", Targets: ab}, map[string]string{"vm": "b"}); ok {
		t.Error("swap without fill: b has a value, want none")
	}
}

func TestResultShapes(t *testing.T) {
	e := evalEngine(t)
	ab := targets("a", "b")

	res, err := e.Query(context.Background(), monitoring.QueryRequest{
		Field: "disk.io.read", Targets: ab, Step: 5 * time.Minute, Start: evalEnd.Add(-30 * time.Minute), End: evalEnd,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Shape != monitoring.ShapeRange || !res.Supported || len(res.Timestamps) < 5 || len(res.Series) != 4 {
		t.Fatalf("range = %+v", res)
	}
	for _, s := range res.Series {
		if len(s.Values) != len(res.Timestamps) || s.Target["vm"] == "" || s.Target["disk"] == "" || len(s.Target) != 2 {
			t.Errorf("range series = %+v, want one value per timestamp and target {vm, disk}", s)
		}
	}

	res, err = e.Query(context.Background(), monitoring.QueryRequest{Field: "memory.used", Targets: ab, TopK: &monitoring.TopK{N: 2, Desc: true}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Shape != monitoring.ShapeTop || len(res.Series) != 2 || res.Series[0].Target["vm"] != "b" {
		t.Errorf("top = %+v, want b first", res)
	}

	res, err = e.Query(context.Background(), monitoring.QueryRequest{Field: "paging.faults", Targets: ab})
	if err != nil || res.Supported || res.Reason == "" {
		t.Errorf("unsupported = %+v, %v; want supported false with the reason", res, err)
	}
}

type fakeLister struct{ got []string }

func (f *fakeLister) Series(_ context.Context, match string) ([]map[string]string, error) {
	f.got = append(f.got, match)
	return []map[string]string{{"device": "sda"}, {"device": "nvme0n1"}, {"device": "sda"}}, nil
}

func TestSubTargets(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	lister := &fakeLister{}
	e, err := NewEngine(cat, nil, lister, ChunkLimits{MaxIDs: 1, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.SubTargets(context.Background(), monitoring.Target{EntityID: "a"}, monitoring.TargetDisk)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "nvme0n1,sda" {
		t.Errorf("disks = %v", got)
	}
	for _, m := range lister.got {
		if _, err := promparser.NewParser(promparser.Options{}).ParseExpr(m); err != nil || !strings.Contains(m, `entity_id="a"`) || !strings.HasPrefix(m, "system_disk") {
			t.Errorf("series match %q, want a disk metric of the VM", m)
		}
	}
	if _, err := e.SubTargets(context.Background(), monitoring.Target{EntityID: "a"}, "core"); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestLoadBindingsChecks(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBindings(cat); err != nil {
		t.Fatal(err)
	}
	extra, err := catalog.New(append(cat.Fields(), monitoring.Field{Name: "cpu.new", Area: "cpu", Unit: "1", Kind: monitoring.KindGauge}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBindings(extra); err == nil || !strings.Contains(err.Error(), "cpu.new is not bound") {
		t.Errorf("unbound field: %v", err)
	}
}

// TestNoStoredLabelText: computed expressions name sub-targets by kind and
// the labels they pick a series by by key, and take the stored labels from
// bindings.yaml targets and pick_labels, so no computed source holds a label
// either gives as a string literal.
func TestNoStoredLabelText(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadBindings(cat)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]string{}
	for kind, l := range b.targets {
		stored[l] = "sub-target kind " + kind + "; name the kind (monitoring.Target...)"
	}
	if len(stored) == 0 {
		t.Fatal("bindings.yaml gives no sub-target labels")
	}
	for key, l := range b.pickLabels {
		stored[l] = "pick label key " + key + "; name the key (byState and the others)"
	}
	if len(b.pickLabels) == 0 {
		t.Fatal("bindings.yaml gives no pick labels")
	}
	files, err := filepath.Glob("computed*.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no computed*.go files")
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if of, found := stored[s]; err == nil && found {
				t.Errorf("%s: string literal %q is the stored label of %s instead", fset.Position(lit.Pos()), s, of)
			}
			return true
		})
	}
}

// TestPickLabelsUsed: every pick_labels key is one a computed field picks a
// series by, so a key left behind after its fields change is noticed.
func TestPickLabelsUsed(t *testing.T) {
	r := testRenderer(t)
	used := map[string]bool{}
	lbl := r.Bindings.lookup()
	pick := lbl.pickLabel
	lbl.pickLabel = func(key string) string {
		used[key] = true
		return pick(key)
	}
	for _, fn := range computed {
		fn(lbl)
	}
	for key := range r.Bindings.pickLabels {
		if !used[key] {
			t.Errorf("bindings.yaml: pick_labels key %s is not picked by any computed field", key)
		}
	}
}

// TestTargetLabelChange: a sub-target label is written once, in targets, so
// changing it there changes single and computed fields alike.
func TestTargetLabelChange(t *testing.T) {
	r := testRenderer(t)
	changed := maps.Clone(r.Bindings.targets)
	changed[monitoring.TargetDisk] = "disk_label_x"
	r2 := Renderer{Catalog: r.Catalog, Bindings: &Bindings{targets: changed, pickLabels: r.Bindings.pickLabels, fields: r.Bindings.fields}}
	if err := r2.Bindings.check(r.Catalog); err != nil {
		t.Fatal(err)
	}
	for field, typ := range map[string]string{"disk.io": bindSingle, "disk.io.read": bindComputed} {
		if got := r.Bindings.fields[field].Type; got != typ {
			t.Fatalf("%s is bound as %s, want %s", field, got, typ)
		}
		q := monitoring.QueryRequest{Field: field, Targets: targets("a", "b"), End: goldenEnd, Sub: map[string]string{monitoring.TargetDisk: "sda"}}
		before, err := r.Render(q)
		if err != nil {
			t.Fatal(err)
		}
		after, err := r2.Render(q)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(before, "device") || strings.Contains(before, "disk_label_x") {
			t.Errorf("%s with the built-in targets: %s", field, before)
		}
		if strings.Contains(after, "device") || !strings.Contains(after, "disk_label_x") {
			t.Errorf("%s with disk: disk_label_x: %s, want only the new label", field, after)
		}
	}
}

// TestComputedKindWithoutLabel: a computed expression that names a sub-target
// kind targets has no label for fails the bindings check.
func TestComputedKindWithoutLabel(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadBindings(cat)
	if err != nil {
		t.Fatal(err)
	}
	fn := hm(pick("system_memory_usage_bytes", byState, "used", "core"))
	if err := b.checkComputed("memory.used", fn); err == nil || !strings.Contains(err.Error(), "core") {
		t.Errorf("unknown kind: %v, want an error naming it", err)
	}
	if err := b.checkComputed("memory.used", computed["memory.used"]); err != nil {
		t.Error(err)
	}
}

// TestPickLabelChange: the label a computed field picks a series by is written
// once, in pick_labels, so changing it there changes the computed fields that
// pick by it.
func TestPickLabelChange(t *testing.T) {
	r := testRenderer(t)
	changed := maps.Clone(r.Bindings.pickLabels)
	changed[byState] = "state_label_x"
	r2 := Renderer{Catalog: r.Catalog, Bindings: &Bindings{targets: r.Bindings.targets, pickLabels: changed, fields: r.Bindings.fields}}
	if err := r2.Bindings.check(r.Catalog); err != nil {
		t.Fatal(err)
	}
	old := regexp.MustCompile(`\bstate=`)
	for field, want := range map[string]string{
		"memory.used":        `state_label_x="used"`,
		"cpu.utilization":    `state_label_x="idle"`,
		"filesystem.free":    `state_label_x="free"`,
		"process.count.idle": `status="idle"`, // picks by status, unchanged
	} {
		q := monitoring.QueryRequest{Field: field, Targets: targets("a", "b"), End: goldenEnd}
		before, err := r.Render(q)
		if err != nil {
			t.Fatal(err)
		}
		after, err := r2.Render(q)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(before, "state_label_x") {
			t.Errorf("%s with the built-in pick_labels: %s", field, before)
		}
		if !strings.Contains(after, want) || old.MatchString(after) {
			t.Errorf("%s with state: state_label_x: %s, want %s and no state=", field, after, want)
		}
		if field == "process.count.idle" && before != after {
			t.Errorf("%s changed with state: %s -> %s", field, before, after)
		}
	}
}

// TestPickKeyWithoutLabel: a computed expression that picks by a key
// pick_labels has no label for fails the bindings check at load time.
func TestPickKeyWithoutLabel(t *testing.T) {
	r := testRenderer(t)
	changed := maps.Clone(r.Bindings.pickLabels)
	delete(changed, byState)
	b := &Bindings{targets: r.Bindings.targets, pickLabels: changed, fields: r.Bindings.fields}
	if err := b.check(r.Catalog); err == nil || !strings.Contains(err.Error(), "pick_labels") || !strings.Contains(err.Error(), byState) {
		t.Errorf("missing pick label: %v, want an error naming %s", err, byState)
	}
	fn := hm(pick("system_memory_usage_bytes", "no_such_key", "used"))
	if err := r.Bindings.checkComputed("memory.used", fn); err == nil || !strings.Contains(err.Error(), "no_such_key") {
		t.Errorf("unknown key: %v, want an error naming it", err)
	}
}
