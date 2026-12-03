package victoria

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node/nodetest"
)

func app(name string) string {
	return `vm_app_version{version="` + name + `-20261023-161803-tags-v1.155.0-0-g3fec2f7241"} 1` + "\n"
}

// gateway serves the query address and a vmauth's own /metrics on one
// address, as a vmauth does.
func gateway(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[0,"1"]}}`))
		case "/health":
			_, _ = w.Write([]byte("OK"))
		case "/metrics":
			_, _ = w.Write([]byte(app("vmauth")))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type result struct {
	comps map[string]monitoring.Component
	links map[string]monitoring.Link
}

func check(t *testing.T, cfg Config, fake nodetest.Net) result {
	t.Helper()
	b, err := New(cfg, renderer(t))
	if err != nil {
		t.Fatal(err)
	}
	b.prober.HTTP.Transport = fake
	h, err := b.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := result{comps: map[string]monitoring.Component{}, links: map[string]monitoring.Link{}}
	for _, c := range h.Components {
		r.comps[c.ID] = c
	}
	for _, l := range h.Links {
		r.links[l.From+" -> "+l.To] = l
	}
	return r
}

func (r result) want(t *testing.T, id string, status monitoring.Status, typ string) monitoring.Component {
	t.Helper()
	c, ok := r.comps[id]
	if !ok {
		t.Errorf("%s not found (have %v)", id, keys(r.comps))
		return c
	}
	if c.Status != status || c.Type != typ {
		t.Errorf("%s = %q %q, want %q %q (%s)", id, c.Status, c.Type, status, typ, c.Reason)
	}
	return c
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func writeFile(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "vmauth.yml")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestHealthSingle is poc/deploy/victoria-single: a vmauth routing writes to
// two vmagents and queries to two single nodes, each vmagent writing to both
// nodes; vm-b is stopped and vmagent-2 hides its remote write URLs.
func TestHealthSingle(t *testing.T) {
	gw := gateway(t)
	file := writeFile(t, `
users:
  - username: w
    url_map:
      - src_paths: ["/opentelemetry/.*", "/api/v1/write"]
        url_prefix: [http://vmagent-1:8429, http://vmagent-2:8429]
  - username: r
    url_map:
      - src_paths: ["/api/v1/query", "/api/v1/query_range"]
        url_prefix: [http://vm-a:8428, http://vm-b:8428]
`)
	write := gw.URL + "/opentelemetry/v1/metrics"
	r := check(t, Config{
		QueryURLs: []string{gw.URL}, Write: []monitoring.Endpoint{{URL: write}}, Timeout: time.Second,
		Gateways: []node.GatewayFile{{Bases: []string{gw.URL}, File: file}},
	}, nodetest.Net{
		strings.TrimPrefix(gw.URL, "http://"): gw.Config.Handler,
		"vmagent-1:8429": nodetest.Component("/health", app("vmagent")+
			"vmagent_rows_inserted_total{type=\"opentelemetry\"} 100\n"+
			"vm_persistentqueue_bytes_pending{path=\"/q/1\",name=\"1:http://vm-a:8428/api/v1/write\"} 0\n"+
			"vm_persistentqueue_bytes_pending{path=\"/q/2\",name=\"2:http://vm-b:8428/api/v1/write\"} 0\n"),
		"vmagent-2:8429": nodetest.Component("/health", app("vmagent")+
			"vmagent_remotewrite_requests_total{url=\"1:secret-url\",status_code=\"2XX\"} 3\n"),
		"vm-a:8428": nodetest.Component("/health", app("victoria-metrics")+
			"vm_rows_inserted_total{type=\"promremotewrite\"} 40\nvm_rows_inserted_total{type=\"opentelemetry\"} 2\n"),
	})

	r.want(t, "query:"+gw.URL, monitoring.StatusUp, "")
	w := r.want(t, "write:"+write, monitoring.StatusUp, "vmauth")
	if !w.Checked || !w.Configured {
		t.Errorf("write address = %+v, want checked and configured", w)
	}
	a1 := r.want(t, "relay:http://vmagent-1:8429", monitoring.StatusUp, "vmagent")
	if a1.Ingested == nil || *a1.Ingested != 100 || !a1.Configured {
		t.Errorf("vmagent-1 = %+v", a1)
	}
	if a2 := r.want(t, "relay:http://vmagent-2:8429", monitoring.StatusUp, "vmagent"); !strings.Contains(a2.Detail["remote_write"], "showURL") {
		t.Errorf("vmagent-2 detail = %v, want the hidden URLs noted", a2.Detail)
	}
	va := r.want(t, "store:http://vm-a:8428", monitoring.StatusUp, "victoria-metrics")
	if !va.DataNode || va.Ingested == nil || *va.Ingested != 42 {
		t.Errorf("vm-a = %+v, want a data node with 42 rows", va)
	}
	r.want(t, "read:http://vm-b:8428", monitoring.StatusDown, "")
	for _, l := range []string{
		"write:" + write + " -> relay:http://vmagent-1:8429",
		"relay:http://vmagent-1:8429 -> store:http://vm-a:8428",
		"relay:http://vmagent-1:8429 -> read:http://vm-b:8428",
		"store:http://vm-a:8428 -> query:" + gw.URL,
		"read:http://vm-b:8428 -> query:" + gw.URL,
	} {
		if _, ok := r.links[l]; !ok {
			t.Errorf("link %s missing (have %v)", l, keys(r.links))
		}
	}
	if l := r.links["relay:http://vmagent-1:8429 -> read:http://vm-b:8428"]; l.Status != monitoring.StatusDown {
		t.Errorf("link to the stopped node = %q, want down", l.Status)
	}
}

// TestHealthCluster is a cluster behind a vmauth: the vminsert reaches
// vmstorage-1 and not vmstorage-2, the vmselect reads both, by their RPC
// addresses; the vmstorages are checked at their HTTP port.
func TestHealthCluster(t *testing.T) {
	gw := gateway(t)
	file := writeFile(t, `
users:
  - username: w
    url_map:
      - src_paths: ["/opentelemetry/.*"]
        url_prefix: [http://vminsert-1:8480/insert/0]
  - username: r
    url_map:
      - src_paths: ["/api/v1/query"]
        url_prefix: [http://vmselect-1:8481/select/0/prometheus]
`)
	r := check(t, Config{
		QueryURLs: []string{gw.URL}, Write: []monitoring.Endpoint{{URL: gw.URL + "/opentelemetry/v1/metrics"}}, Timeout: time.Second,
		Gateways: []node.GatewayFile{{Bases: []string{gw.URL}, File: file}},
	}, nodetest.Net{
		strings.TrimPrefix(gw.URL, "http://"): gw.Config.Handler,
		"vminsert-1:8480": nodetest.Component("/health", app("vminsert")+`vm_rows_inserted_total{type="opentelemetry"} 9
vm_rpc_vmstorage_is_reachable{name="vminsert",addr="vmstorage-1:8400",rpc_call="writeRows"} 1
vm_rpc_vmstorage_is_reachable{name="vminsert",addr="vmstorage-2:8400",rpc_call="writeRows"} 0
`),
		"vmselect-1:8481": nodetest.Component("/health", app("vmselect")+`vm_requests_total{action="search",type="rpcClient",name="vmselect",addr="vmstorage-1:8401"} 1
vm_requests_total{action="search",type="rpcClient",name="vmselect",addr="vmstorage-2:8401"} 1
`),
		"vmstorage-1:8482": nodetest.Component("/health", app("vmstorage")+"vm_vminsert_metrics_read_total 77\n"),
	})
	r.want(t, "relay:http://vminsert-1:8480", monitoring.StatusUp, "vminsert")
	r.want(t, "read:http://vmselect-1:8481", monitoring.StatusUp, "vmselect")
	s1 := r.want(t, "store:http://vmstorage-1:8482", monitoring.StatusUp, "vmstorage")
	if s1.Ingested == nil || *s1.Ingested != 77 {
		t.Errorf("vmstorage-1 ingested = %v", s1.Ingested)
	}
	r.want(t, "store:http://vmstorage-2:8482", monitoring.StatusDown, "")
	if l := r.links["relay:http://vminsert-1:8480 -> store:http://vmstorage-2:8482"]; l.Status != monitoring.StatusDown || l.Reason != "vminsert does not reach it" {
		t.Errorf("unreached link = %+v", l)
	}
	if _, ok := r.links["store:http://vmstorage-1:8482 -> read:http://vmselect-1:8481"]; !ok {
		t.Errorf("vmselect link missing (have %v)", keys(r.links))
	}
}

func TestHealthBrokenGatewayFile(t *testing.T) {
	gw := gateway(t)
	r := check(t, Config{
		QueryURLs: []string{gw.URL}, Timeout: time.Second,
		Gateways: []node.GatewayFile{{Bases: []string{gw.URL}, File: filepath.Join(t.TempDir(), "missing.yml")}},
	}, nodetest.Net{})
	if q := r.comps["query:"+gw.URL]; !strings.Contains(q.Detail["gateway_config"], "cannot read") {
		t.Errorf("query address detail = %v, want the unreadable file noted", q.Detail)
	}
}
