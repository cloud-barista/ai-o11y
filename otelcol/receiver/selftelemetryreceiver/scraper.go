package selftelemetryreceiver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

// maxBody bounds what one answer is read up to.
const maxBody = 4 << 20

type selfScraper struct {
	endpoint string
	keep     map[string]bool
	client   *http.Client
	now      func() time.Time
	start    pcommon.Timestamp
}

func newScraper(c *Config, client *http.Client, now func() time.Time) *selfScraper {
	keep := map[string]bool{}
	for _, m := range c.Metrics {
		// A counter may be served with or without _total; either name keeps it.
		keep[strings.TrimSuffix(m, "_total")] = true
	}
	return &selfScraper{endpoint: c.Endpoint, keep: keep, client: client, now: now, start: pcommon.NewTimestampFromTime(now())}
}

func (s *selfScraper) scrape(ctx context.Context) (pmetric.Metrics, error) {
	md := pmetric.NewMetrics()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint, nil)
	if err != nil {
		return md, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return md, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return md, err
	}
	if resp.StatusCode != http.StatusOK {
		return md, fmt.Errorf("%s answered %d", s.endpoint, resp.StatusCode)
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := parser.TextToMetricFamilies(bytes.NewReader(raw))
	if err != nil {
		return md, fmt.Errorf("%s: %w", s.endpoint, err)
	}
	ts := pcommon.NewTimestampFromTime(s.now())
	sm := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
	sm.Scope().SetName("github.com/cloud-barista/ai-o11y/otelcol/receiver/selftelemetryreceiver")
	names := make([]string, 0, len(fams))
	for name := range fams {
		if len(s.keep) == 0 || s.keep[strings.TrimSuffix(name, "_total")] {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		f := fams[name]
		m := sm.Metrics().AppendEmpty()
		m.SetDescription(f.GetHelp())
		switch f.GetType() {
		case dto.MetricType_COUNTER:
			m.SetName(strings.TrimSuffix(name, "_total"))
			sum := m.SetEmptySum()
			sum.SetIsMonotonic(true)
			sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			for _, p := range f.GetMetric() {
				dp := sum.DataPoints().AppendEmpty()
				dp.SetStartTimestamp(s.start)
				dp.SetTimestamp(ts)
				dp.SetDoubleValue(p.GetCounter().GetValue())
				attributes(dp.Attributes(), p)
			}
		case dto.MetricType_GAUGE, dto.MetricType_UNTYPED:
			m.SetName(name)
			gauge := m.SetEmptyGauge()
			for _, p := range f.GetMetric() {
				dp := gauge.DataPoints().AppendEmpty()
				dp.SetTimestamp(ts)
				if p.GetGauge() != nil {
					dp.SetDoubleValue(p.GetGauge().GetValue())
				} else {
					dp.SetDoubleValue(p.GetUntyped().GetValue())
				}
				attributes(dp.Attributes(), p)
			}
		default:
			// Histograms and summaries are not kept: none of the families
			// ai-o11y reads is one.
			sm.Metrics().RemoveIf(func(x pmetric.Metric) bool { return x == m })
		}
	}
	return md, nil
}

// attributes copies a series' labels, leaving out empty ones.
func attributes(to pcommon.Map, m *dto.Metric) {
	for _, l := range m.GetLabel() {
		if l.GetValue() != "" {
			to.PutStr(l.GetName(), l.GetValue())
		}
	}
}
