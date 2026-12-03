package promql

import (
	"context"
	"maps"
	"math"
	"net"
	"slices"
	"time"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// presence names, per collector, the stored metric whose newest sample says
// when the collector last sent: one it sends on every collection.
var presence = map[string]func() string{
	// The CPU scraper sends CPU time every scrape (see reporting).
	monitoring.CollectorHostmetrics: func() string { return cpuTime },
	monitoring.CollectorNvidiaSMI:   func() string { return nvidiaSMI("utilization.gpu") },
	monitoring.CollectorAMDSMI:      func() string { return amdSMI("usage.gfx_activity") },
}

// The collector's own metrics, as the storage keeps them: the collector
// pushes its telemetry into its own metrics pipeline (collector.SelfReceiver),
// so they carry the VM's entity id. Sent and failed count data points per
// write address (server_address, server_port); the queue size is per
// exporter. The collector creates the failed counter on the first failure.
const (
	selfSent   = "otelcol_exporter_sent_metric_points_total"
	selfFailed = "otelcol_exporter_send_failed_metric_points_total"
	selfQueue  = "otelcol_exporter_queue_size"
)

// Labels the collector's sent and failed counts name a write address by.
const (
	labelServerAddress = "server_address"
	labelServerPort    = "server_port"
)

// DeliveryWindow is how far back the collector's sent and failed counts are
// added up: five collection intervals.
const DeliveryWindow = 150 * time.Second

// RecentWindow is the short window the same counts are also added up over,
// so a write address the collector stopped sending to shows within it:
// two and a half collection intervals, which always hold two readings.
const RecentWindow = 75 * time.Second

// increase is how much a counter grew over window.
func increase(v *parser.VectorSelector, window time.Duration) parser.Expr {
	return &parser.Call{
		Func: parser.Functions["increase"],
		Args: parser.Expressions{&parser.MatrixSelector{VectorSelector: v, Range: window}},
	}
}

// lastSample is the time of the newest sample of metric per VM.
func lastSample(metric string) parser.Expr {
	return maxBy(&parser.Call{Func: parser.Functions["timestamp"], Args: parser.Expressions{sel(metric)}}, entity)
}

// deliveryQueries are the queries Deliveries runs. Each is one query over
// every VM, so a health check costs the same few queries however many VMs
// there are.
func deliveryQueries() (last map[string]parser.Expr, sent, failed, recentSent, recentFailed, queue parser.Expr) {
	last = map[string]parser.Expr{}
	for c, metric := range presence {
		last[c] = lastSample(metric())
	}
	sent = sumBy(increase(sel(selfSent), DeliveryWindow), entity, labelServerAddress, labelServerPort)
	failed = sumBy(increase(sel(selfFailed), DeliveryWindow), entity, labelServerAddress, labelServerPort)
	recentSent = sumBy(increase(sel(selfSent), RecentWindow), entity, labelServerAddress, labelServerPort)
	recentFailed = sumBy(increase(sel(selfFailed), RecentWindow), entity, labelServerAddress, labelServerPort)
	queue = maxBy(sel(selfQueue), entity)
	return last, sent, failed, recentSent, recentFailed, queue
}

// Deliveries reports, per VM the storage holds a sample of, when each of its
// collectors last sent and what the collector counted of its own sending.
func (e *Engine) Deliveries(ctx context.Context) ([]monitoring.Delivery, error) {
	last, sent, failed, recentSent, recentFailed, queue := deliveryQueries()
	byID := map[string]*monitoring.Delivery{}
	get := func(id string) *monitoring.Delivery {
		d, ok := byID[id]
		if !ok {
			d = &monitoring.Delivery{EntityID: id, LastSeen: map[string]time.Time{}}
			byID[id] = d
		}
		return d
	}
	run := func(expr parser.Expr) ([]monitoring.Series, error) {
		ans, err := e.planner.Runner.Instant(ctx, expr.String(), time.Time{})
		if err != nil {
			return nil, err
		}
		return ans.Series, nil
	}

	for _, c := range slices.Sorted(maps.Keys(last)) {
		series, err := run(last[c])
		if err != nil {
			return nil, err
		}
		for _, s := range series {
			if v, ok := sampleValue(s); ok && s.Labels[entity] != "" {
				sec, frac := math.Modf(v)
				get(s.Labels[entity]).LastSeen[c] = time.Unix(int64(sec), int64(frac*1e9)).UTC()
			}
		}
	}

	writes := map[string]map[string]*monitoring.WriteDelivery{}
	// add puts series into the counts set picks.
	add := func(series []monitoring.Series, set func(w *monitoring.WriteDelivery, v float64)) {
		for _, s := range series {
			id := s.Labels[entity]
			v, ok := sampleValue(s)
			// An exporter that names no server (one inside the collector)
			// is not a write address.
			if !ok || id == "" || s.Labels[labelServerAddress] == "" {
				continue
			}
			addr := net.JoinHostPort(s.Labels[labelServerAddress], s.Labels[labelServerPort])
			if writes[id] == nil {
				writes[id] = map[string]*monitoring.WriteDelivery{}
			}
			w := writes[id][addr]
			if w == nil {
				w = &monitoring.WriteDelivery{Address: addr}
				writes[id][addr] = w
			}
			set(w, v)
		}
	}
	for _, q := range []struct {
		expr parser.Expr
		set  func(w *monitoring.WriteDelivery, v float64)
	}{
		{sent, func(w *monitoring.WriteDelivery, v float64) { w.Sent += v }},
		{failed, func(w *monitoring.WriteDelivery, v float64) { w.Failed += v }},
		{recentSent, func(w *monitoring.WriteDelivery, v float64) { w.RecentSent += v; w.Recent = true }},
		{recentFailed, func(w *monitoring.WriteDelivery, v float64) { w.RecentFailed += v; w.Recent = true }},
	} {
		series, err := run(q.expr)
		if err != nil {
			return nil, err
		}
		add(series, q.set)
	}
	for id, ws := range writes {
		d := get(id)
		for _, addr := range slices.Sorted(maps.Keys(ws)) {
			d.Writes = append(d.Writes, *ws[addr])
		}
	}

	series, err := run(queue)
	if err != nil {
		return nil, err
	}
	for _, s := range series {
		if v, ok := sampleValue(s); ok && s.Labels[entity] != "" {
			get(s.Labels[entity]).QueueSize = &v
		}
	}

	out := make([]monitoring.Delivery, 0, len(byID))
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		out = append(out, *byID[id])
	}
	return out, nil
}

// sampleValue is an instant series' value, when it has a number.
func sampleValue(s monitoring.Series) (float64, bool) {
	if len(s.Points) == 0 || math.IsNaN(s.Points[0].V) || math.IsInf(s.Points[0].V, 0) {
		return 0, false
	}
	return s.Points[0].V, true
}

// ProbeExpr is the query a health check sends to one query address to see
// that it answers: a constant, which reads no series.
func ProbeExpr() string { return num(1).String() }
