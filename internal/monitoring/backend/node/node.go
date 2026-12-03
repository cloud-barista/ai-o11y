// Package node checks the programs a metrics storage is made of, for the
// backends' health checks: it asks a component's health and metrics
// addresses, tells which program it runs from what its metrics expose, and
// reads a vmauth gateway's configuration for the components behind it. What
// each program is (its column, health path and counter of received samples)
// is each backend's own table; this package holds only what they share.
package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// Type is one program a storage is made of.
type Type struct {
	// Name is the program, such as "vmagent".
	Name string
	// Kind is the topology column (monitoring.ComponentRelay, ...).
	Kind string
	// HealthPath is the path that answers 2xx while the program serves.
	HealthPath string
	// Ingest is the counter family of samples it received, summed over its
	// series; empty when it has none.
	Ingest string
	// DataNode is a program that keeps samples (see monitoring.Component).
	DataNode bool
}

// Families are the metric families of one /metrics answer, by name.
type Families map[string]*dto.MetricFamily

// Detector tells a component's program from its metrics.
type Detector func(Families) (Type, bool)

// DefaultTimeout bounds one request to a component.
const DefaultTimeout = 3 * time.Second

// maxBody bounds what one answer is read up to.
const maxBody = 8 << 20

// Prober asks components directly. It sends no credentials: the components
// behind a gateway are reached inside the storage's own network, and the
// query credentials are for the query addresses only.
type Prober struct {
	HTTP *http.Client

	mu sync.Mutex
	// known is the program last told at each base, so a component keeps its
	// column, and its ID, while it cannot be asked.
	known map[string]Type
}

// NewProber returns a prober with DefaultTimeout.
func NewProber() *Prober { return &Prober{HTTP: &http.Client{Timeout: DefaultTimeout}} }

func (p *Prober) remember(base string, t Type) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known == nil {
		p.known = map[string]Type{}
	}
	p.known[base] = t
}

func (p *Prober) recall(base string) (Type, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.known[base]
	return t, ok
}

// Get fetches u and returns the body of a 2xx answer.
func (p *Prober) Get(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &StatusError{URL: u, Code: resp.StatusCode}
	}
	return raw, nil
}

// StatusError is an answer that is not 2xx: the component serves, but not
// what was asked.
type StatusError struct {
	URL  string
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("%s answered %d", e.URL, e.Code) }

// Families fetches and parses base's /metrics.
func (p *Prober) Families(ctx context.Context, base string) (Families, error) {
	raw, err := p.Get(ctx, base+"/metrics")
	if err != nil {
		return nil, err
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := parser.TextToMetricFamilies(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%s/metrics: %w", base, err)
	}
	return fams, nil
}

// Discover checks the component at base and returns it with the metrics it
// answered (nil when it did not): its program from detect, up when that
// program's health path answers and down otherwise, and the samples it
// received so far. A component whose program is not told is up while its
// /metrics answers. kind is the column when the program does not set one.
func (p *Prober) Discover(ctx context.Context, base, kind string, detect Detector) (monitoring.Component, Families) {
	c := monitoring.Component{Kind: kind, Name: base, Checked: true}
	fams, err := p.Families(ctx, base)
	var se *StatusError
	switch {
	case errors.As(err, &se):
		// It answers, but has no metrics there (such as an OpenTelemetry
		// Collector's OTLP port): alive, program unknown.
		c.Status = monitoring.StatusUp
		return c, nil
	case err != nil:
		c.Status, c.Reason = monitoring.StatusDown, err.Error()
		if t, ok := p.recall(base); ok {
			c.Type, c.DataNode, c.Kind = t.Name, t.DataNode, or(t.Kind, kind)
		}
		return c, nil
	}
	c.Status = monitoring.StatusUp
	t, ok := detect(fams)
	if !ok {
		return c, fams
	}
	p.remember(base, t)
	c.Type, c.DataNode = t.Name, t.DataNode
	if t.Kind != "" {
		c.Kind = t.Kind
	}
	if t.HealthPath != "" {
		if _, err := p.Get(ctx, base+t.HealthPath); err != nil {
			c.Status, c.Reason = monitoring.StatusDown, err.Error()
		}
	}
	if t.Ingest != "" {
		if v, ok := Sum(fams, t.Ingest, nil); ok {
			c.Ingested = &v
		}
	}
	return c, fams
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// Sum adds up the values of family name's series whose labels match all of
// match; false when the family is absent.
func Sum(fams Families, name string, match map[string]string) (float64, bool) {
	f, ok := fams[name]
	if !ok {
		return 0, false
	}
	var sum float64
	for _, m := range f.GetMetric() {
		if !Matches(m, match) {
			continue
		}
		if v, ok := Value(m); ok {
			sum += v
		}
	}
	return sum, true
}

// Value is a counter's, gauge's or untyped series' value. VictoriaMetrics
// programs write no # TYPE lines, so their series parse as untyped.
func Value(m *dto.Metric) (float64, bool) {
	switch {
	case m.GetCounter() != nil:
		return m.GetCounter().GetValue(), true
	case m.GetGauge() != nil:
		return m.GetGauge().GetValue(), true
	case m.GetUntyped() != nil:
		return m.GetUntyped().GetValue(), true
	}
	return 0, false
}

// Matches reports whether m has every label of match.
func Matches(m *dto.Metric, match map[string]string) bool {
	for k, v := range match {
		if Label(m, k) != v {
			return false
		}
	}
	return true
}

// Label is the value of m's label name, empty when absent.
func Label(m *dto.Metric, name string) string {
	for _, l := range m.GetLabel() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}

// LabelValues are the distinct values of label name across family's series.
func LabelValues(fams Families, family, name string) []string {
	f, ok := fams[family]
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range f.GetMetric() {
		if v := Label(m, name); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// HasPrefix reports whether any family name starts with prefix.
func HasPrefix(fams Families, prefix string) bool {
	for name := range fams {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// appVersion matches the build of a VictoriaMetrics program, such as
// "vmagent-20261023-161803-tags-v1.155.0-0-g3fec2f7241".
var appVersion = regexp.MustCompile(`^(.+?)-\d{8}-\d{6}-`)

// VMApp is the VictoriaMetrics program that serves fams, such as "vmagent"
// or "victoria-metrics", from its vm_app_version metric; empty for others.
func VMApp(fams Families) string {
	for _, v := range LabelValues(fams, "vm_app_version", "version") {
		if m := appVersion.FindStringSubmatch(v); m != nil {
			return m[1]
		}
	}
	return ""
}

// Base is the scheme, host and port of a URL, the port from the scheme when
// absent, such as "http://vmagent-1:8429"; empty when raw is not a URL.
func Base(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return ""
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}

// WithPort is base with its port replaced, or host ("vmstorage-1:8400") made
// into an http base with port.
func WithPort(hostOrBase string, port int) string {
	scheme, hostport := "http", hostOrBase
	if u, err := url.Parse(hostOrBase); err == nil && u.Host != "" {
		scheme, hostport = u.Scheme, u.Host
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port))
}
