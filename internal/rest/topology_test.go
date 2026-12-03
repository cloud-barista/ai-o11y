package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/config"
	"github.com/cloud-barista/ai-o11y/internal/model"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/health"
)

// checked is a health store as one check of fleet() left it: k1 sends, k2
// does not.
func checked(t *testing.T) *health.MemStore {
	t.Helper()
	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	w := "write:http://receive-1:19291/v1/metrics"
	s := &health.MemStore{}
	err := s.Apply(context.Background(), []health.Row{
		{ID: "vm:k1", Kind: monitoring.ComponentVM, Name: "k1", Status: monitoring.StatusUp, Since: at, CheckedAt: at,
			Detail: map[string]string{"last_seen.hostmetrics": "2026-12-02T00:00:00Z"}},
		{ID: "vm:k2", Kind: monitoring.ComponentVM, Name: "k2", Status: monitoring.StatusDown, Reason: "no sample in the storage", Since: at, CheckedAt: at},
		{ID: w, Kind: monitoring.ComponentWrite, Name: "http://receive-1:19291/v1/metrics", Status: monitoring.StatusUp, Since: at, CheckedAt: at},
		{ID: "query:http://query:10902", Kind: monitoring.ComponentQuery, Name: "http://query:10902", Status: monitoring.StatusUp, Since: at, CheckedAt: at},
		{ID: "store:http://vm-a:8428", Kind: monitoring.ComponentStore, Type: "victoria-metrics", Name: "http://vm-a:8428", Status: monitoring.StatusUp, Since: at, CheckedAt: at},
		{ID: "relay:http://vmagent-1:8429", Kind: monitoring.ComponentRelay, Type: "vmagent", Name: "http://vmagent-1:8429", Status: monitoring.StatusUp, Since: at, CheckedAt: at},
		{ID: health.LinkID("vm:k1", w), Kind: health.KindLink, From: "vm:k1", To: w, Status: monitoring.StatusUp, Since: at, CheckedAt: at},
	}, nil, []health.Event{{At: at, ID: "vm:k2", Kind: monitoring.ComponentVM, Name: "k2", From: monitoring.StatusUp, To: monitoring.StatusDown, Reason: "no sample in the storage"}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHealthRoutes(t *testing.T) {
	s := newTestServer(t, Deps{Targets: fleet(), Health: checked(t)})

	code, body := call(t, s, http.MethodGet, "/health", "")
	if code != http.StatusOK {
		t.Fatalf("health: %d %s", code, body)
	}
	var sum model.HealthResp
	if err := json.Unmarshal([]byte(body), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Status != "down" || len(sum.Problems) != 1 || sum.Problems[0].ID != "vm:k2" || sum.Problems[0].Name != "web-2" {
		t.Errorf("summary = %+v, want down with web-2's collector as the problem", sum)
	}
	if sum.Counts["vm"]["up"] != 1 || sum.Counts["vm"]["down"] != 1 {
		t.Errorf("counts = %v", sum.Counts)
	}

	if code, _ := call(t, s, http.MethodGet, "/targets/k1/health", ""); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Errorf("target health route still answers: %d", code)
	}

	code, body = call(t, s, http.MethodGet, "/topology", "")
	if code != http.StatusOK {
		t.Fatalf("topology: %d %s", code, body)
	}
	var topo model.TopologyResp
	if err := json.Unmarshal([]byte(body), &topo); err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, len(topo.Nodes))
	for i, n := range topo.Nodes {
		kinds[i] = n.Kind
	}
	if strings.Join(kinds, ",") != "vm,vm,write,relay,store,query" || len(topo.Links) != 1 || len(topo.Events) != 1 {
		t.Errorf("topology nodes %v links %d, want VMs first, in data-flow order, and one link", kinds, len(topo.Links))
	}
}

func TestTopologyLinkFollowsDownEnd(t *testing.T) {
	store := checked(t)
	at := time.Date(2026, 12, 2, 0, 0, 5, 0, time.UTC)
	w := "write:http://receive-1:19291/v1/metrics"
	// The node check finds the write address down before the VM check runs
	// again: the saved link still says up.
	if err := store.Apply(context.Background(), []health.Row{
		{ID: w, Kind: monitoring.ComponentWrite, Name: "http://receive-1:19291/v1/metrics", Status: monitoring.StatusDown, Since: at, CheckedAt: at},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, Deps{Targets: fleet(), Health: store})
	code, body := call(t, s, http.MethodGet, "/topology", "")
	if code != http.StatusOK {
		t.Fatalf("topology: %d %s", code, body)
	}
	var topo model.TopologyResp
	if err := json.Unmarshal([]byte(body), &topo); err != nil {
		t.Fatal(err)
	}
	if len(topo.Links) != 1 || topo.Links[0].Status != "down" || topo.Links[0].Reason != "an end is down" {
		t.Errorf("links = %+v, want the link down with its end", topo.Links)
	}
}

func TestHealthRoutesUnavailable(t *testing.T) {
	s := newTestServer(t, Deps{Targets: fleet()})
	if code, _ := call(t, s, http.MethodGet, "/topology", ""); code != http.StatusServiceUnavailable {
		t.Errorf("without a health store: %d, want 503", code)
	}
	s = newTestServer(t, Deps{Targets: fleet(), Health: &health.MemStore{}})
	if code, body := call(t, s, http.MethodGet, "/health", ""); code != http.StatusServiceUnavailable || !strings.Contains(body, "No health check") {
		t.Errorf("before the first check: %d %s, want 503", code, body)
	}
}

func TestTopologyPageIsOpen(t *testing.T) {
	s := NewServer(&config.Config{Server: config.ServerConfig{Port: 8094}, Auth: config.AuthConfig{Token: "secret"}}, Deps{Health: checked(t)})
	rec := httptest.NewRecorder()
	s.echo.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, BasePath+"/ui/topology", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>AI-O11y Topology</title>") {
		t.Errorf("page: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.echo.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, BasePath+"/topology", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("topology API without the token: %d, want 401", rec.Code)
	}
}
