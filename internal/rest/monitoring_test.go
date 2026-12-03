package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/config"
	"github.com/cloud-barista/ai-o11y/internal/model"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promapi"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/catalog"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/collector"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/mapping"
)

type memStore struct{ targets map[string]monitoring.Target }

func (m *memStore) Save(_ context.Context, t monitoring.Target) error {
	m.targets[t.EntityID] = t
	return nil
}

func (m *memStore) SetLabels(_ context.Context, key string, set map[string]string, remove []string) error {
	t, ok := m.targets[key]
	if !ok {
		return monitoring.ErrTargetNotFound
	}
	if t.Extra == nil {
		t.Extra = map[string]string{}
	}
	for k, v := range set {
		t.Extra["label."+k] = v
	}
	for _, k := range remove {
		delete(t.Extra, "label."+k)
	}
	m.targets[key] = t
	return nil
}

func (m *memStore) Delete(_ context.Context, key string) error {
	delete(m.targets, key)
	return nil
}

func (m *memStore) Select(_ context.Context, sel monitoring.Selector) ([]monitoring.Target, error) {
	var out []monitoring.Target
	for _, t := range m.targets {
		if sel.Matches(t) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b monitoring.Target) int { return strings.Compare(a.EntityID, b.EntityID) })
	return out, nil
}

func (m *memStore) Lookup(_ context.Context, key string) (monitoring.Target, error) {
	t, ok := m.targets[key]
	if !ok {
		return t, fmt.Errorf("target %q: %w", key, monitoring.ErrTargetNotFound)
	}
	return t, nil
}

type fakeSource struct{}

func (fakeSource) KeyField() string { return "NodeInfo.Uid" }
func (fakeSource) List(context.Context, monitoring.Scope) ([]monitoring.Target, error) {
	return nil, nil
}
func (fakeSource) Exists(context.Context, monitoring.Target) (bool, error) { return true, nil }
func (fakeSource) Fetch(_ context.Context, ref map[string]string) (monitoring.Target, error) {
	if ref["nodeId"] != "node01" {
		return monitoring.Target{}, monitoring.ErrTargetNotFound
	}
	return monitoring.Target{EntityID: "uid-fetched", Kind: "vm", Name: "web-1", OS: "linux",
		Extra: map[string]string{"nsId": ref["nsId"], "infraId": ref["infraId"], "nodeId": ref["nodeId"]}}, nil
}

type fakeSyncer struct{ err error }

func (f fakeSyncer) Sync(context.Context) (mapping.SyncResult, error) {
	return mapping.SyncResult{Updated: []string{"k1"}, Kept: map[string]string{}}, f.err
}

// fakeBackend answers with the real Prometheus-family bindings for what is
// supported and who provides it, and with canned results for queries.
type fakeBackend struct {
	bindings *promql.Bindings
	got      monitoring.QueryRequest
	err      error
	result   monitoring.Result
	subs     []string
}

func newFakeBackend(t *testing.T) *fakeBackend {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := promql.LoadBindings(cat)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeBackend{bindings: b}
}

func (f *fakeBackend) WriteEndpoints() []monitoring.Endpoint {
	return []monitoring.Endpoint{{URL: "http://prometheus:9090/api/v1/otlp/v1/metrics", Protocol: "otlp_http"}}
}
func (f *fakeBackend) Query(_ context.Context, q monitoring.QueryRequest) (monitoring.Result, error) {
	f.got = q
	return f.result, f.err
}
func (f *fakeBackend) Support(field string) (bool, string) { return f.bindings.Support(field) }
func (f *fakeBackend) Providers(field string) []string     { return f.bindings.Providers(field) }
func (f *fakeBackend) SubTargets(context.Context, monitoring.Target, string) ([]string, error) {
	return f.subs, f.err
}
func (f *fakeBackend) Capabilities() monitoring.BackendCaps { return nil }
func (f *fakeBackend) Health(context.Context) (monitoring.BackendHealth, error) {
	return monitoring.BackendHealth{}, nil
}
func (f *fakeBackend) Deliveries(context.Context) ([]monitoring.Delivery, error) { return nil, nil }

func newTestServer(t *testing.T, deps Deps) *Server {
	t.Helper()
	cat, err := catalog.Load()
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	deps.Catalog = cat
	deps.Collectors = []monitoring.CollectorKind{collector.Hostmetrics{}, collector.NvidiaGPU{}, collector.AMDGPU{}}
	return NewServer(&config.Config{Server: config.ServerConfig{Port: 8094}}, deps)
}

func call(t *testing.T, s *Server, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, BasePath+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.echo.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func fleet() *memStore {
	return &memStore{targets: map[string]monitoring.Target{
		"k1": {EntityID: "k1", Kind: "vm", Name: "web-1", OS: "linux", Extra: map[string]string{"nsId": "ns01", "infraId": "i1", "nodeId": "n1"}},
		"k2": {EntityID: "k2", Kind: "vm", Name: "web-2", OS: "linux", Extra: map[string]string{"nsId": "ns02", "infraId": "i2", "nodeId": "n2"}},
	}}
}

func TestPostTarget(t *testing.T) {
	store := &memStore{targets: map[string]monitoring.Target{}}
	s := newTestServer(t, Deps{Targets: store, Source: fakeSource{}})

	code, body := call(t, s, http.MethodPost, "/targets",
		`{"kind":"node","nsId":"ns01","infraId":"infra01","nodeId":"vm1","uid":"uid-given","name":"web-9","os":"linux","gpuCount":2,"gpuModel":"A100"}`)
	if code != http.StatusOK {
		t.Fatalf("register with description = %d %s", code, body)
	}
	got := store.targets["uid-given"]
	if got.Name != "web-9" || got.GPUCount != 2 || got.Extra["nsId"] != "ns01" || got.Extra["nodeId"] != "vm1" {
		t.Errorf("stored %+v", got)
	}

	if code, body = call(t, s, http.MethodPost, "/targets", `{"kind":"node","nsId":"ns01","infraId":"infra01","nodeId":"node01"}`); code != http.StatusOK {
		t.Fatalf("register by platform names = %d %s", code, body)
	}
	if _, ok := store.targets["uid-fetched"]; !ok {
		t.Error("target read from the platform was not stored")
	}

	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"node not in platform": {`{"kind":"node","nsId":"ns01","infraId":"infra01","nodeId":"gone"}`, http.StatusNotFound},
		"kubernetes":           {`{"kind":"k8s","nsId":"ns01"}`, http.StatusUnprocessableEntity},
		"missing nodeId":       {`{"kind":"node","nsId":"ns01","infraId":"infra01"}`, http.StatusBadRequest},
		"bad os":               {`{"kind":"node","nsId":"a","infraId":"b","nodeId":"c","uid":"u","os":"mac"}`, http.StatusBadRequest},
		"bad json":             {`{`, http.StatusBadRequest},
		"no kind":              {`{"nsId":"a","infraId":"b","nodeId":"c","uid":"u"}`, http.StatusBadRequest},
	} {
		if code, body := call(t, s, http.MethodPost, "/targets", tc.body); code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, tc.want)
		}
	}

	noSource := newTestServer(t, Deps{Targets: store})
	if code, _ := call(t, noSource, http.MethodPost, "/targets", `{"kind":"node","nsId":"a","infraId":"b","nodeId":"c"}`); code != http.StatusServiceUnavailable {
		t.Errorf("register by names without a platform = %d, want 503", code)
	}
}

func TestTargetReads(t *testing.T) {
	s := newTestServer(t, Deps{Targets: fleet(), Backend: &fakeBackend{}})

	code, body := call(t, s, http.MethodGet, "/targets?nsId=ns01", "")
	var list model.TargetListResp
	if code != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list.Targets) != 1 || list.Targets[0].ID != "k1" {
		t.Errorf("list by nsId = %d %s", code, body)
	}
	if code, body = call(t, s, http.MethodGet, "/targets", ""); code != http.StatusOK || !strings.Contains(body, `"k2"`) {
		t.Errorf("list all = %d %s", code, body)
	}
	if code, _ = call(t, s, http.MethodGet, "/targets/k2", ""); code != http.StatusOK {
		t.Errorf("get = %d", code)
	}
	if code, _ = call(t, s, http.MethodGet, "/targets/nope", ""); code != http.StatusNotFound {
		t.Errorf("get unknown = %d", code)
	}
	code, body = call(t, s, http.MethodGet, "/targets/k1/collectorConfig", "")
	if code != http.StatusOK || !strings.Contains(body, "entity_id") || !strings.Contains(body, "http://prometheus:9090/api/v1/otlp/v1/metrics") {
		t.Errorf("collector config = %d %s", code, body)
	}
	if code, _ = call(t, s, http.MethodDelete, "/targets/k1", ""); code != http.StatusOK {
		t.Errorf("delete = %d", code)
	}
	if code, _ = call(t, s, http.MethodDelete, "/targets/k1", ""); code != http.StatusNotFound {
		t.Errorf("delete again = %d", code)
	}

	none := newTestServer(t, Deps{})
	for _, path := range []string{"/targets", "/targets/k1", "/targets/k1/collectorConfig"} {
		if code, _ := call(t, none, http.MethodGet, path, ""); code != http.StatusServiceUnavailable {
			t.Errorf("GET %s without a store = %d, want 503", path, code)
		}
	}
}

func TestSync(t *testing.T) {
	ok := newTestServer(t, Deps{Targets: fleet(), Syncer: fakeSyncer{}})
	if code, body := call(t, ok, http.MethodPost, "/targets/sync", ""); code != http.StatusOK ||
		body != `{"updated":["k1"],"deleted":[],"kept":{}}`+"\n" {
		t.Errorf("sync = %d %s", code, body)
	}
	for err, want := range map[error]int{
		mapping.ErrSyncRunning:                        http.StatusConflict,
		fmt.Errorf("%w: boom", mapping.ErrListFailed): http.StatusBadGateway,
		errors.New("db down"):                         http.StatusInternalServerError,
	} {
		s := newTestServer(t, Deps{Targets: fleet(), Syncer: fakeSyncer{err: err}})
		if code, _ := call(t, s, http.MethodPost, "/targets/sync", ""); code != want {
			t.Errorf("sync with %v = %d, want %d", err, code, want)
		}
	}
	if code, _ := call(t, newTestServer(t, Deps{Targets: fleet()}), http.MethodPost, "/targets/sync", ""); code != http.StatusServiceUnavailable {
		t.Errorf("sync without a platform = %d, want 503", code)
	}
}

func TestMetrics(t *testing.T) {
	code, body := call(t, newTestServer(t, Deps{Backend: newFakeBackend(t)}), http.MethodGet, "/metrics", "")
	var list model.MetricListResp
	if code != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil {
		t.Fatalf("metrics = %d", code)
	}
	byName := map[string]model.MetricInfo{}
	for _, m := range list.Metrics {
		byName[m.Name] = m
	}
	if m := byName["memory.used"]; !m.Supported || m.Unit != "By" || m.Target != "vm" || m.Source == "" {
		t.Errorf("memory.used = %+v, want a supported field per VM with its source", m)
	}
	if m := byName["paging.operations"]; m.Supported || m.Reason == "" {
		t.Errorf("paging operations = %+v, want unsupported with a reason", m)
	}
	if m := byName["process.count"]; !m.ZeroFill {
		t.Errorf("process count = %+v, want zeroFill", m)
	}
	if m := byName["disk.io.read"]; m.Target != "disk" {
		t.Errorf("disk.io.read target = %q, want disk", m.Target)
	}
	if len(list.Views) == 0 {
		t.Error("no views listed")
	}
}

func TestTargetMetrics(t *testing.T) {
	store := fleet()
	windows := store.targets["k2"]
	windows.OS = "windows"
	store.targets["k2"] = windows
	unknown := monitoring.Target{EntityID: "k3", Kind: "vm"}
	store.targets["k3"] = unknown
	s := newTestServer(t, Deps{Targets: store, Backend: newFakeBackend(t)})

	status := func(id string) map[string]model.TargetMetricInfo {
		t.Helper()
		code, body := call(t, s, http.MethodGet, "/targets/"+id+"/metrics", "")
		var resp model.TargetMetricListResp
		if code != http.StatusOK || json.Unmarshal([]byte(body), &resp) != nil {
			t.Fatalf("target metrics %s = %d %s", id, code, body)
		}
		out := map[string]model.TargetMetricInfo{}
		for _, m := range resp.Metrics {
			out[m.Name] = m
		}
		return out
	}
	linux := status("k1")
	if !linux["cpu.utilization"].Supported || !linux["system.load_average.1m"].Supported {
		t.Errorf("linux vm: %+v / %+v", linux["cpu.utilization"], linux["system.load_average.1m"])
	}
	if m := linux["paging.operations"]; m.Supported || m.Reason == "" {
		t.Errorf("paging operations on linux = %+v, want unsupported with the reason", m)
	}
	win := status("k2")
	if m := win["system.load_average.1m"]; m.Supported || m.Reason != "Needs linux" {
		t.Errorf("load average on windows = %+v", m)
	}
	if !win["cpu.utilization"].Supported {
		t.Error("cpu utilization on windows is unsupported")
	}
	if m := status("k3")["process.count"]; m.Supported || !strings.Contains(m.Reason, "unknown") {
		t.Errorf("process count with unknown OS = %+v", m)
	}
	gpuUnknown := monitoring.Target{EntityID: "k4", Kind: "vm", OS: "linux", GPUCount: 1}
	store.targets["k4"] = gpuUnknown
	if m := status("k4")["gpu.utilization"]; m.Supported || !strings.Contains(m.Reason, "NVIDIA") {
		t.Errorf("gpu with no model = %+v, want unsupported naming the vendor", m)
	}
	gpu := gpuUnknown
	gpu.EntityID, gpu.GPUModel = "k5", "NVIDIA T4"
	store.targets["k5"] = gpu
	if m := status("k5")["gpu.utilization"]; !m.Supported {
		t.Errorf("nvidia gpu = %+v", m)
	}
	// CB-Tumblebug names the model of Azure Standard_NV4ads_V710_v5 but not
	// the count: the model alone makes the AMD collector run.
	amd := monitoring.Target{EntityID: "k6", Kind: "vm", OS: "linux", GPUModel: "AMD RADEON PRO V710"}
	store.targets["k6"] = amd
	amdStatus := status("k6")
	if m := amdStatus["amd.temperature.edge"]; !m.Supported {
		t.Errorf("amd gpu with no count, amd-smi field = %+v, want supported", m)
	}
	if m := amdStatus["gpu.utilization"]; !m.Supported {
		t.Errorf("amd gpu with no count, common gpu field = %+v, want supported", m)
	}
	if m := amdStatus["nvidia.temperature.gpu"]; m.Supported || m.Reason != "The collector for the target's GPU does not provide it" {
		t.Errorf("amd gpu with no count, nvidia-only field = %+v", m)
	}
	if m := status("k1")["gpu.utilization"]; m.Supported || m.Reason != "No collector running on this target provides it" {
		t.Errorf("gpu field on a vm without a gpu = %+v", m)
	}
	if code, _ := call(t, s, http.MethodGet, "/targets/nope/metrics", ""); code != http.StatusNotFound {
		t.Errorf("unknown target = %d", code)
	}
}

func TestGetMetric(t *testing.T) {
	backend := newFakeBackend(t)
	v := 0.5
	backend.result = monitoring.Result{Field: "cpu.utilization", Unit: "1", Shape: monitoring.ShapeRange, Supported: true,
		Timestamps: []int64{1762387200}, Series: []monitoring.ResultSeries{{Target: map[string]string{"vm": "k1"}, Values: []*float64{&v}}}}
	s := newTestServer(t, Deps{Targets: fleet(), Backend: backend})

	code, body := call(t, s, http.MethodGet, "/metrics/cpu.utilization?view=top&n=3&select.nsId=ns01&from=2026-11-06T00:00:00Z&to=2026-11-06T01:00:00Z&step=1m", "")
	if code != http.StatusOK {
		t.Fatalf("query = %d %s", code, body)
	}
	q := backend.got
	if len(q.Targets) != 1 || q.Targets[0].EntityID != "k1" || q.Step != time.Minute || q.TopK == nil || q.TopK.N != 3 || !q.TopK.Desc {
		t.Errorf("request sent = %+v", q)
	}
	want := `{"metric":"cpu.utilization","unit":"1","shape":"range","supported":true,"partial":false,"timestamps":[1762387200],"series":[{"target":{"vm":"k1"},"values":[0.5]}]}` + "\n"
	if body != want {
		t.Errorf("body =\n%s\nwant\n%s", body, want)
	}

	if code, _ = call(t, s, http.MethodGet, "/metrics/disk.io.read?targetId=k1&targetId=k2&view=vm-sum", ""); code != http.StatusOK ||
		len(backend.got.Targets) != 2 || backend.got.Within == nil || backend.got.Within.Kind != "disk" || backend.got.Within.Fn != monitoring.AggSum {
		t.Errorf("vm-sum view = %d, sent %+v", code, backend.got)
	}
	if code, _ = call(t, s, http.MethodGet, "/metrics/disk.io.read?targetId=k1&disk=sda", ""); code != http.StatusOK || backend.got.Sub["disk"] != "sda" {
		t.Errorf("sub-target pick = %d, sent %+v", code, backend.got)
	}
	if code, _ = call(t, s, http.MethodGet, "/metrics/paging.used?targetId=k1", ""); code != http.StatusOK || !backend.got.FillZero {
		t.Errorf("zero-fill field = %d, sent %+v, want FillZero", code, backend.got)
	}
	code, body = call(t, s, http.MethodGet, "/metrics/paging.operations?targetId=k1", "")
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `"supported":false`) || !strings.Contains(body, "reason") {
		t.Errorf("unsupported field = %d %s, want 422 with the reason", code, body)
	}
	for name, tc := range map[string]struct {
		path string
		want int
	}{
		"unknown metric":   {"/metrics/nope?targetId=k1", http.StatusNotFound},
		"unknown target":   {"/metrics/cpu.utilization?targetId=zz", http.StatusNotFound},
		"no targets named": {"/metrics/cpu.utilization", http.StatusBadRequest},
		"unknown view":     {"/metrics/cpu.utilization?targetId=k1&view=median", http.StatusBadRequest},
		"sub view on a vm": {"/metrics/cpu.utilization?targetId=k1&view=vm-sum", http.StatusBadRequest},
		"wrong sub kind":   {"/metrics/cpu.utilization?targetId=k1&disk=sda", http.StatusBadRequest},
		"bad step":         {"/metrics/cpu.utilization?targetId=k1&step=x", http.StatusBadRequest},
		"graph no range":   {"/metrics/cpu.utilization?targetId=k1&step=1m", http.StatusBadRequest},
		"bad n":            {"/metrics/cpu.utilization?targetId=k1&view=top&n=0", http.StatusBadRequest},
		"bad time":         {"/metrics/cpu.utilization?targetId=k1&to=yesterday", http.StatusBadRequest},
	} {
		if code, body := call(t, s, http.MethodGet, tc.path, ""); code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, tc.want)
		}
	}

	backend.err = &promapi.APIError{StatusCode: 422, Type: "execution", Message: "store down"}
	if code, _ := call(t, s, http.MethodGet, "/metrics/cpu.utilization?targetId=k1", ""); code != http.StatusBadGateway {
		t.Errorf("backend failure = %d, want 502", code)
	}
	backend.err = fmt.Errorf("%w: window needs both a function and a positive range", promql.ErrInvalidQuery)
	code, body = call(t, s, http.MethodGet, "/metrics/cpu.utilization?targetId=k1", "")
	if code != http.StatusBadRequest || strings.Contains(body, "window needs") {
		t.Errorf("unbuildable query = %d %s, want 400 without the internal reason", code, body)
	}
	backend.err = &promapi.APIError{StatusCode: 400, Type: "bad_data", Message: "exceeded maximum resolution of 11,000 points"}
	if code, _ := call(t, s, http.MethodGet, "/metrics/cpu.utilization?targetId=k1", ""); code != http.StatusBadRequest {
		t.Errorf("backend refusing the query = %d, want 400", code)
	}
	backend.err = errors.New("decode failed")
	if code, _ := call(t, s, http.MethodGet, "/metrics/cpu.utilization?targetId=k1", ""); code != http.StatusBadGateway {
		t.Errorf("other backend failure = %d, want 502", code)
	}
}

func TestSubTargets(t *testing.T) {
	backend := newFakeBackend(t)
	backend.subs = []string{"nvme0n1", "sda"}
	s := newTestServer(t, Deps{Targets: fleet(), Backend: backend})
	code, body := call(t, s, http.MethodGet, "/targets/k1/subtargets?kind=disk", "")
	if code != http.StatusOK || body != `{"targetId":"k1","kind":"disk","values":["nvme0n1","sda"]}`+"\n" {
		t.Errorf("sub-targets = %d %s", code, body)
	}
	if code, _ := call(t, s, http.MethodGet, "/targets/k1/subtargets", ""); code != http.StatusBadRequest {
		t.Errorf("no kind = %d, want 400", code)
	}
	backend.err = fmt.Errorf("%w: no sub-target kind", promql.ErrInvalidQuery)
	if code, _ := call(t, s, http.MethodGet, "/targets/k1/subtargets?kind=core", ""); code != http.StatusBadRequest {
		t.Errorf("unknown kind = %d, want 400", code)
	}
}
