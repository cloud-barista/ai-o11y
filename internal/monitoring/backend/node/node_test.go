package node

import (
	"bytes"
	"slices"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

func TestParseVMAuth(t *testing.T) {
	// The shapes of poc/deploy/victoria-single/single/vmauth-1.yml and
	// deploy/victoria/gateway-a.yml: per-user routes, an unauthorized user,
	// one address or several, and logs and traces routes left out.
	g, err := ParseVMAuth([]byte(`
users:
  - username: "%{W}"
    url_map:
      - src_paths: ["/opentelemetry/.*", "/api/v1/write"]
        url_prefix: [http://vmagent-1:8429, http://vmagent-2:8429]
  - bearer_token: "%{Q}"
    url_map:
      - src_paths: ["/metrics/.*"]
        url_prefix: [http://vmselect-a:8481/select/0/prometheus]
      - src_paths: ["/logs/.*"]
        url_prefix: [http://victoria-logs-a:9428]
unauthorized_user:
  url_map:
    - src_paths: ["/v1/metrics"]
      url_prefix: http://vmagent-3:8429/opentelemetry
    - src_paths: ["/v1/traces"]
      url_prefix: [http://vtagent-a:10429/insert/opentelemetry]
`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"http://vmagent-1:8429", "http://vmagent-2:8429", "http://vmagent-3:8429"}; !slices.Equal(g.Write, want) {
		t.Errorf("write = %v, want %v", g.Write, want)
	}
	if want := []string{"http://vmselect-a:8481"}; !slices.Equal(g.Query, want) {
		t.Errorf("query = %v, want %v", g.Query, want)
	}
	if _, err := ParseVMAuth([]byte("users: [")); err == nil {
		t.Error("a broken file parsed")
	}
}

func TestVMApp(t *testing.T) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := parser.TextToMetricFamilies(bytes.NewReader([]byte(
		`vm_app_version{version="victoria-metrics-20261023-161715-tags-v1.155.0-0-g3fec2f7241", short_version="v1.155.0"} 1` + "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got := VMApp(fams); got != "victoria-metrics" {
		t.Errorf("app = %q", got)
	}
}

func TestBase(t *testing.T) {
	for in, want := range map[string]string{
		"http://vm-a:8428/api/v1/write":   "http://vm-a:8428",
		"https://gw.example/metrics":      "https://gw.example:443",
		"vmstorage-1:8400":                "",
		"http://[::1]:8480/insert/0/prom": "http://[::1]:8480",
	} {
		if got := Base(in); got != want {
			t.Errorf("Base(%q) = %q, want %q", in, got, want)
		}
	}
	if got := WithPort("vmstorage-1:8400", 8482); got != "http://vmstorage-1:8482" {
		t.Errorf("WithPort = %q", got)
	}
}
