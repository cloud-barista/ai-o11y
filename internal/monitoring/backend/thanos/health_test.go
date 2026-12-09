package thanos

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node/nodetest"
)

const receiveMetrics = "thanos_receive_replications_total{result=\"success\"} 3\n" +
	"prometheus_tsdb_head_samples_appended_total{tenant=\"default-tenant\",type=\"float\"} 500\n"

// TestHealth is poc/deploy/thanos-receive and -sidecar in one: a Querier
// listing two receives (one it failed to reach), a sidecar whose Prometheus
// is gone, and a write address on a Prometheus; a second Querier does not
// answer.
func TestHealth(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != storesPath {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{
			"receive":[
				{"name":"receive-1:10901","lastCheck":"2026-12-02T00:00:00Z","lastError":null,"labelSets":[{"receive_replica":"1"}]},
				{"name":"receive-2:10901","lastCheck":"2026-12-02T00:00:00Z","lastError":"rpc error: code = DeadlineExceeded","labelSets":[]}],
			"sidecar":[{"name":"sidecar-1:10901","lastCheck":"2026-12-02T00:00:00Z","lastError":null,"labelSets":[{"replica":"1"}]}]}}`))
	}))
	defer up.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer down.Close()
	prom := httptest.NewServer(nodetest.Component("/-/ready", "prometheus_tsdb_head_samples_appended_total{type=\"float\"} 1200\n"))
	defer prom.Close()

	write := prom.URL + "/api/v1/otlp/v1/metrics"
	receiveWrite := "http://receive-1:19291/api/v1/otlp"
	b, err := New(Config{
		QueryURLs: []string{up.URL, down.URL}, Timeout: time.Second,
		Write:  []monitoring.Endpoint{{URL: write}, {URL: receiveWrite}},
		Extras: []string{"http://compact:10902"},
	}, renderer(t))
	if err != nil {
		t.Fatal(err)
	}
	b.prober.HTTP.Transport = nodetest.Net{
		strings.TrimPrefix(prom.URL, "http://"): prom.Config.Handler,
		"receive-1:10902":                       nodetest.Component("/-/ready", receiveMetrics),
		"sidecar-1:10902":                       nodetest.Unhealthy("thanos_sidecar_prometheus_up 0\n"),
		"compact:10902":                         nodetest.Component("/-/healthy", "thanos_compact_iterations_total 3\n"),
	}
	h, err := b.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	comps := map[string]monitoring.Component{}
	for _, c := range h.Components {
		comps[c.ID] = c
	}
	for id, want := range map[string]struct {
		status monitoring.Status
		typ    string
	}{
		"query:" + up.URL:              {monitoring.StatusUp, ""},
		"query:" + down.URL:            {monitoring.StatusDown, ""},
		"store:http://receive-1:10902": {monitoring.StatusUp, "receive"},
		"store:http://receive-2:10902": {monitoring.StatusDown, "receive"},
		"read:http://sidecar-1:10902":  {monitoring.StatusDown, "sidecar"},
		"write:" + write:               {monitoring.StatusUp, "prometheus"},
		"write:" + receiveWrite:        {"", ""},
		"other:http://compact:10902":   {monitoring.StatusUp, "compact"},
	} {
		c, ok := comps[id]
		if !ok || c.Status != want.status || c.Type != want.typ {
			t.Errorf("%s = %q %q (found %v), want %q %q", id, c.Status, c.Type, ok, want.status, want.typ)
		}
	}
	if r1 := comps["store:http://receive-1:10902"]; !r1.DataNode || r1.Ingested == nil || *r1.Ingested != 500 || r1.Detail["labels"] != "receive_replica=1" {
		t.Errorf("receive-1 = %+v", r1)
	}
	if p := comps["write:"+write]; !p.DataNode || p.Ingested == nil || *p.Ingested != 1200 {
		t.Errorf("Prometheus write address = %+v, want a data node with its samples", p)
	}
	if w := comps["write:"+receiveWrite]; w.Checked {
		t.Errorf("Receive write port = %+v, want unchecked (its state comes from the sends)", w)
	}
	links := map[string]monitoring.Link{}
	for _, l := range h.Links {
		links[l.From] = l
		if l.To != "query:"+up.URL {
			t.Errorf("link %+v does not end at the Querier that listed it", l)
		}
	}
	if l := links["store:http://receive-2:10902"]; l.Status != monitoring.StatusDown || !strings.Contains(l.Reason, "DeadlineExceeded") {
		t.Errorf("failed store link = %+v", l)
	}
}

// TestHealthStoreGatewayPort is poc/deploy/thanos-sidecar/distributed: a
// Sidecar (gRPC 10901, HTTP 10902) and a Store Gateway (gRPC 10905, HTTP
// 10906) on one host. Each is checked at its own HTTP port, and a Store
// Gateway that stops shows down rather than as the Sidecar beside it.
func TestHealthStoreGatewayPort(t *testing.T) {
	querier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{
			"sidecar":[{"name":"vm1:10901","lastCheck":"2026-12-09T00:00:00Z","lastError":null,"labelSets":[{"replica":"vm1"}]}],
			"store":[{"name":"vm1:10905","lastCheck":"2026-12-09T00:00:00Z","lastError":null,"labelSets":[{"replica":"vm1"}]},
				{"name":"vm2:10905","lastCheck":"2026-12-09T00:00:00Z","lastError":"connection refused","labelSets":[]}]}}`))
	}))
	defer querier.Close()
	b, err := New(Config{QueryURLs: []string{querier.URL}, Timeout: time.Second}, renderer(t))
	if err != nil {
		t.Fatal(err)
	}
	sidecar := nodetest.Component("/-/ready", "thanos_sidecar_prometheus_up 1\n")
	store := nodetest.Component("/-/ready", "thanos_bucket_store_series_blocks_queried_count 0\n")
	net := nodetest.Net{"vm1:10902": sidecar, "vm1:10906": store, "vm2:10902": sidecar}
	b.prober.HTTP.Transport = net

	check := func(want map[string]monitoring.Status) {
		t.Helper()
		h, err := b.Health(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		comps := map[string]monitoring.Component{}
		for _, c := range h.Components {
			comps[c.ID] = c
		}
		for id, status := range want {
			if c, ok := comps[id]; !ok || c.Status != status {
				t.Errorf("%s = %q (found %v), want %q", id, c.Status, ok, status)
			}
		}
		if s := comps["read:http://vm1:10902"]; s.Type != "sidecar" || s.Detail["store_api"] != "vm1:10901" {
			t.Errorf("Sidecar = %+v, want its own node", s)
		}
	}
	check(map[string]monitoring.Status{
		"read:http://vm1:10902": monitoring.StatusUp,
		"read:http://vm1:10906": monitoring.StatusUp,
		// Never answered, beside a Sidecar: its own port, down.
		"read:http://vm2:10906": monitoring.StatusDown,
	})
	delete(net, "vm1:10906")
	check(map[string]monitoring.Status{
		"read:http://vm1:10902": monitoring.StatusUp,
		"read:http://vm1:10906": monitoring.StatusDown,
	})
}

func TestStoreHTTPBases(t *testing.T) {
	for grpc, want := range map[string][]string{
		"vm1:10901":   {"http://vm1:10902"},
		"vm1:10905":   {"http://vm1:10906", "http://vm1:10902"},
		"vm1:10903":   {"http://vm1:10904", "http://vm1:10902"},
		"no-port":     {"http://no-port:10902"},
		"[::1]:10905": {"http://[::1]:10906", "http://[::1]:10902"},
	} {
		if got := storeHTTPBases(grpc); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("storeHTTPBases(%q) = %v, want %v", grpc, got, want)
		}
	}
}
