// Package victoria is the Backend provider for VictoriaMetrics: collectors
// write to the configured OTLP endpoint and queries go to its Prometheus query
// API, directly or through a proxy such as vmauth.
package victoria

import (
	"errors"
	"net/url"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promapi"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
)

// Defaults for the settings left zero.
const (
	// DefaultTimeout is VictoriaMetrics' own -search.maxQueryDuration
	// default; the server stops a query there, so waiting longer gains
	// nothing.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxIDs keeps the chunk size the Thanos backend uses. A chunk's
	// selector must also fit -search.maxQueryLen (16 KB by default) together
	// with the rest of the expression.
	DefaultMaxIDs = 255
	// DefaultMaxConcurrent is half of -search.maxConcurrentRequests on a
	// 4-vCPU server (twice the CPU count, so 8), leaving the other half to
	// every other user.
	DefaultMaxConcurrent = 4
)

// Config is how this deployment's VictoriaMetrics is reached.
type Config struct {
	// QueryURLs are addresses serving the Prometheus query API, such as
	// "http://vmauth:8427", in order of preference; a query moves to the next
	// when one cannot be reached or answers with a 5xx.
	QueryURLs []string
	// Write is where collectors send samples (OTLP over HTTP), in order of
	// preference, such as vmauths in front of the storage. Whatever takes the
	// OTLP writes (vmagent or VictoriaMetrics) needs
	// -opentelemetry.usePrometheusNaming, to store the Prometheus names
	// (system_cpu_time_seconds_total) the metric catalog queries.
	Write   []monitoring.Endpoint
	Timeout time.Duration
	// ConnectTimeout bounds connecting to one query address; zero takes
	// promapi.DefaultConnectTimeout.
	ConnectTimeout time.Duration
	// PartialResponse lets a cluster's vmselect answer with the storage nodes
	// that respond. Off (the default), every query is sent with
	// deny_partial_response=1, so a missing storage node fails the query
	// instead of answering short; the server flag -search.denyPartialResponse
	// is then not needed. Single-node VictoriaMetrics has one store and is
	// never partial; the parameter changes nothing there.
	PartialResponse bool
	Limits          promql.ChunkLimits
	// Headers are set on every query request.
	Headers map[string]string
	// TLS is how https query addresses are verified.
	TLS promapi.TLS
	// InsertMetricsURLs are the /metrics addresses of a cluster's vminserts,
	// such as "http://vminsert-1:8480/metrics", read by the health check for
	// which vmstorage nodes each vminsert reaches. The query addresses
	// cannot tell: a vmauth in front passes only the query paths. Empty
	// leaves the storage nodes out of the health check.
	InsertMetricsURLs []string
	// Gateways are the vmauth configuration files of the gateways in front of
	// the storage, each with the write and query addresses it is reached at.
	// The health check reads them for the components behind each gateway.
	Gateways []node.GatewayFile
	// Extras are components the health check cannot find on its own, by
	// their HTTP address; each is checked and shown.
	Extras []string
}

// Backend implements monitoring.Backend over the VictoriaMetrics query API.
// Deduplication of replicated samples is a server setting
// (-dedup.minScrapeInterval), so no query parameter asks for it.
type Backend struct {
	*promql.Engine
	write    []monitoring.Endpoint
	client   *promapi.Client
	inserts  []string
	gateways []node.GatewayFile
	extras   []string
	prober   *node.Prober
}

var _ monitoring.Backend = (*Backend)(nil)

// New builds the backend; cat is the metric catalog the storage bindings fill, which
// MetricsQL accepts.
func New(cfg Config, cat monitoring.FieldCatalog) (*Backend, error) {
	if len(cfg.QueryURLs) == 0 {
		return nil, errors.New("victoria query URL is empty")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.Limits.MaxIDs == 0 {
		cfg.Limits.MaxIDs = DefaultMaxIDs
	}
	if cfg.Limits.MaxConcurrent == 0 {
		cfg.Limits.MaxConcurrent = DefaultMaxConcurrent
	}
	write := make([]monitoring.Endpoint, len(cfg.Write))
	for i, e := range cfg.Write {
		if e.Protocol == "" {
			e.Protocol = "otlp_http"
		}
		write[i] = e
	}
	var params url.Values
	if !cfg.PartialResponse {
		params = url.Values{"deny_partial_response": {"1"}}
	}
	client, err := promapi.NewClient(promapi.Config{
		ConnectTimeout: cfg.ConnectTimeout,
		BaseURLs:       cfg.QueryURLs,
		Timeout:        cfg.Timeout,
		Headers:        cfg.Headers,
		TLS:            cfg.TLS,
		Params:         params,
	})
	if err != nil {
		return nil, err
	}
	engine, err := promql.NewEngine(cat, client, client, cfg.Limits)
	if err != nil {
		return nil, err
	}
	return &Backend{
		Engine: engine, write: write, client: client,
		inserts: cfg.InsertMetricsURLs, gateways: cfg.Gateways, extras: cfg.Extras, prober: node.NewProber(),
	}, nil
}

// WriteEndpoints implements monitoring.Backend.
func (b *Backend) WriteEndpoints() []monitoring.Endpoint {
	return append([]monitoring.Endpoint(nil), b.write...)
}

// Capabilities implements monitoring.Backend.
func (b *Backend) Capabilities() monitoring.BackendCaps {
	return monitoring.BackendCaps{"promql": true}
}
