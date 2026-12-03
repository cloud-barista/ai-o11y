package selftelemetryreceiver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pmetric"
)

// telemetry is what a v0.164 collector's Prometheus telemetry endpoint shows.
const telemetry = `# HELP otelcol_exporter_sent_metric_points Number of metric points successfully sent to destination.
# TYPE otelcol_exporter_sent_metric_points counter
otelcol_exporter_sent_metric_points{exporter="otlp_http/0",server_address="vmauth-1",server_port="8427"} 1035
# HELP otelcol_exporter_queue_size Current size of the retry queue (in batches).
# TYPE otelcol_exporter_queue_size gauge
otelcol_exporter_queue_size{exporter="otlp_http/1"} 2
# HELP otelcol_receiver_accepted_metric_points_total Number of metric points successfully pushed into the pipeline.
# TYPE otelcol_receiver_accepted_metric_points_total counter
otelcol_receiver_accepted_metric_points_total{receiver="host_metrics",transport=""} 1035
`

func TestScrape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(telemetry))
	}))
	defer srv.Close()
	cfg := createDefaultConfig()
	cfg.Endpoint = srv.URL
	cfg.Metrics = []string{"otelcol_exporter_sent_metric_points", "otelcol_exporter_queue_size", "otelcol_receiver_accepted_metric_points"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	s := newScraper(cfg, srv.Client(), func() time.Time { return time.Unix(100, 0) })
	md, err := s.scrape(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]pmetric.Metric{}
	ms := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := range ms.Len() {
		got[ms.At(i).Name()] = ms.At(i)
	}
	sent, ok := got["otelcol_exporter_sent_metric_points"]
	if !ok || sent.Type() != pmetric.MetricTypeSum || !sent.Sum().IsMonotonic() {
		t.Fatalf("sent = %v, want a monotonic sum under the OTLP name (have %v)", sent.Type(), got)
	}
	dp := sent.Sum().DataPoints().At(0)
	if dp.DoubleValue() != 1035 {
		t.Errorf("sent = %v", dp.DoubleValue())
	}
	if v, _ := dp.Attributes().Get("server_address"); v.Str() != "vmauth-1" {
		t.Errorf("server_address = %q", v.Str())
	}
	if q := got["otelcol_exporter_queue_size"]; q.Type() != pmetric.MetricTypeGauge || q.Gauge().DataPoints().At(0).DoubleValue() != 2 {
		t.Errorf("queue = %v", q.Type())
	}
	acc := got["otelcol_receiver_accepted_metric_points"].Sum().DataPoints().At(0).Attributes()
	if _, ok := acc.Get("transport"); ok {
		t.Error("the empty transport label was kept")
	}

	cfg.Metrics = []string{"otelcol_exporter_queue_size"}
	md, err = newScraper(cfg, srv.Client(), time.Now).scrape(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().Len(); n != 1 {
		t.Errorf("kept %d families, want only the one asked for", n)
	}
}

func TestConfigValidate(t *testing.T) {
	cfg := createDefaultConfig()
	cfg.Endpoint = "127.0.0.1:8888"
	if cfg.Validate() == nil {
		t.Error("an endpoint without a scheme validated")
	}
}
