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
