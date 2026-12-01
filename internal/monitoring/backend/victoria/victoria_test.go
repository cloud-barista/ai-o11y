package victoria

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/catalog"
)

func renderer(t *testing.T) monitoring.FieldCatalog {
	t.Helper()
	c, err := catalog.Load()
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	return c
}

// TestQuerySendsNoThanosParams: VictoriaMetrics has no dedup or
// partial_response parameter; partial responses are denied by default.
func TestQuerySendsNoThanosParams(t *testing.T) {
	var (
		mu    sync.Mutex
		forms []url.Values
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		forms = append(forms, r.PostForm)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()

	b, err := New(Config{QueryURLs: []string{srv.URL}, Limits: promql.ChunkLimits{MaxIDs: 2}}, renderer(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	q := monitoring.QueryRequest{Field: "cpu.utilization", Targets: monitoring.TargetSet{
		{EntityID: "k1", Kind: "vm"}, {EntityID: "k2", Kind: "vm"}, {EntityID: "k3", Kind: "vm"},
	}}
	if _, err := b.Query(context.Background(), q); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(forms) != 2 {
		t.Fatalf("requests = %d, want 2 chunks of at most 2 ids", len(forms))
	}
	for _, f := range forms {
		if f.Has("dedup") || f.Has("partial_response") || f.Get("timeout") != "30" || f.Get("deny_partial_response") != "1" {
			t.Errorf("params = %v, want the default timeout and deny_partial_response=1", f)
		}
	}
}

func TestDefaults(t *testing.T) {
	b, err := New(Config{QueryURLs: []string{"http://vmauth:8427"}, Write: []monitoring.Endpoint{{URL: "http://vmauth-1:8427/opentelemetry/v1/metrics"}, {URL: "http://vmauth-2:8427/opentelemetry/v1/metrics"}}}, renderer(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := b.Limits(); got.MaxIDs != DefaultMaxIDs || got.MaxConcurrent != DefaultMaxConcurrent {
		t.Errorf("limits = %+v", got)
	}
	if got := b.WriteEndpoints(); len(got) != 2 || got[0].Protocol != "otlp_http" || got[1].URL != "http://vmauth-2:8427/opentelemetry/v1/metrics" {
		t.Errorf("write endpoint = %+v", got)
	}
	if _, err := New(Config{}, renderer(t)); err == nil {
		t.Error("New without a query URL succeeded")
	}
}

// TestPartialResponseAllowed: with PartialResponse on, nothing denies it.
func TestPartialResponseAllowed(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = r.PostForm
		_, _ = w.Write([]byte(`{"status":"success","isPartial":true,"data":{"resultType":"vector","result":[]}}`))
	}))
	defer srv.Close()
	b, err := New(Config{QueryURLs: []string{srv.URL}, PartialResponse: true}, renderer(t))
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Query(context.Background(), monitoring.QueryRequest{Field: "cpu.utilization", Targets: monitoring.TargetSet{{EntityID: "k1", Kind: "vm"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Has("deny_partial_response") {
		t.Errorf("params = %v, want no deny_partial_response", got)
	}
	if !res.Partial {
		t.Error("isPartial answer not reported as partial")
	}
}
