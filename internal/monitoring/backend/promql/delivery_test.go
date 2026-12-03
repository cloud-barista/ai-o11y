package promql

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/promql/promqltest"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/catalog"
)

// deliveryData is an hour of samples every 30s: VM a sends throughout, with
// an NVIDIA GPU and its collector's own metrics (points sent to one write
// address, failing at another, three batches queued); VM b stopped sending
// half way.
func deliveryData() string {
	var b strings.Builder
	b.WriteString("load 30s\n")
	w := func(f string, args ...any) { fmt.Fprintf(&b, "  "+f+"\n", args...) }
	w(`{__name__="system_cpu_time_seconds_total",entity_id="a",state="idle",cpu="0"} 0+10x120`)
	w(`{__name__="nvidia_smi_utilization_gpu_percent",entity_id="a",uuid="GPU-n"} 40x120`)
	w(`{__name__="otelcol_exporter_sent_metric_points_total",entity_id="a",exporter="otlp_http/0",server_address="receive-1",server_port="19291"} 0+100x120`)
	w(`{__name__="otelcol_exporter_send_failed_metric_points_total",entity_id="a",exporter="otlp_http/1",server_address="receive-2",server_port="19291"} 0+10x120`)
	w(`{__name__="otelcol_exporter_queue_size",entity_id="a",exporter="otlp_http/0"} 3x120`)
	w(`{__name__="system_cpu_time_seconds_total",entity_id="b",state="idle",cpu="0"} 0+10x60`)
	return b.String()
}

func TestDeliveries(t *testing.T) {
	st := promqltest.LoadedStorage(t, deliveryData())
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

	ds, err := e.Deliveries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 1 || ds[0].EntityID != "a" {
		t.Fatalf("deliveries = %+v, want only a (b's samples are older than the lookback)", ds)
	}
	a := ds[0]
	for _, c := range []string{monitoring.CollectorHostmetrics, monitoring.CollectorNvidiaSMI} {
		if !a.LastSeen[c].Equal(evalEnd) {
			t.Errorf("last seen %s = %v, want %v", c, a.LastSeen[c], evalEnd)
		}
	}
	if _, ok := a.LastSeen[monitoring.CollectorAMDSMI]; ok {
		t.Error("a has an AMD sample, want none")
	}
	if a.QueueSize == nil || *a.QueueSize != 3 {
		t.Errorf("queue size = %v, want 3", a.QueueSize)
	}
	want := []monitoring.WriteDelivery{{Address: "receive-1:19291", Sent: 500}, {Address: "receive-2:19291", Failed: 50}}
	if len(a.Writes) != len(want) {
		t.Fatalf("writes = %+v, want %+v", a.Writes, want)
	}
	for i, w := range want {
		g := a.Writes[i]
		if g.Address != w.Address || math.Abs(g.Sent-w.Sent) > 1 || math.Abs(g.Failed-w.Failed) > 1 {
			t.Errorf("write %d = %+v, want %+v", i, g, w)
		}
	}
	for _, w := range a.Writes {
		if !w.Recent {
			t.Errorf("write %s has no recent counts", w.Address)
		}
	}
	if runner.calls.Load() != int64(len(presence)+5) {
		t.Errorf("queries = %d, want %d: one per collector and five for the collector's own metrics", runner.calls.Load(), len(presence)+5)
	}
}

func TestPresenceMetricsAreStored(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadBindings(cat)
	if err != nil {
		t.Fatal(err)
	}
	for c, metric := range presence {
		found := false
		for _, m := range b.StoredMetrics(cat, c) {
			found = found || m == metric()
		}
		if !found {
			t.Errorf("presence metric %s of %s is not one the collector's fields read", metric(), c)
		}
	}
}
