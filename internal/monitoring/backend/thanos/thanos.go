// Package thanos is the Backend provider for Thanos: collectors write to the
// configured OTLP endpoint and queries go to the Thanos Querier.
package thanos

import (
	"errors"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promapi"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
)

// Defaults for the settings left zero.
const (
	// DefaultTimeout is the Thanos Querier's own --query.timeout default.
	DefaultTimeout = 2 * time.Minute
	// DefaultMaxIDs keeps a chunk in the 255-alternative regex set lookup
	// Prometheus and Thanos match through.
	DefaultMaxIDs = 255
	// DefaultMaxConcurrent stays at half the Thanos Querier's
	// --query.max-concurrent default of 20, which every other user shares.
	DefaultMaxConcurrent = 10
)

// Config is how this deployment's Thanos is reached.
type Config struct {
	// QueryURLs are Thanos Querier HTTP addresses, such as
	// "http://thanos-query:10902", in order of preference; a query moves to
	// the next when one cannot be reached or answers with a 5xx.
	QueryURLs []string
	// Write is where collectors send samples (OTLP over HTTP), in order of
	// preference: Prometheus' OTLP receiver behind a Sidecar, or a Thanos
	// Receive. Both store Prometheus names (system_cpu_time_seconds_total),
	// the names the metric catalog queries; Prometheus does so with its
	// default otlp.translation_strategy (UnderscoreEscapingWithSuffixes).
	Write []monitoring.Endpoint
	// PartialResponse lets a query answer with what the reachable stores hold
	// when another store fails. Off, any failing store fails the query, even
	// a replica whose data another one also holds. It is off for now, a
	// decision to revisit with the deployment's sharding and replication.
	PartialResponse bool
	Timeout         time.Duration
	// ConnectTimeout bounds connecting to one query address; zero takes
	// promapi.DefaultConnectTimeout.
	ConnectTimeout time.Duration
	Limits         promql.ChunkLimits
	// Headers are set on every query request.
	Headers map[string]string
	// TLS is how https query addresses are verified.
	TLS promapi.TLS
	// Gateways are the vmauth configuration files of the gateways in front of
	// the storage, each with the write and query addresses it is reached at.
	// The health check reads them for the components behind each gateway.
	Gateways []node.GatewayFile
	// Extras are components the health check cannot find on its own, by
	// their HTTP address; each is checked and shown.
	Extras []string
}

// Backend implements monitoring.Backend over a Thanos Querier.
type Backend struct {
	*promql.Engine
	write    []monitoring.Endpoint
	client   *promapi.Client
	gateways []node.GatewayFile
	extras   []string
	prober   *node.Prober

	mu sync.Mutex
	// storeHTTP is the HTTP address found for each store API's gRPC
	// address (storeHTTPBase), kept once its metrics told the program the
	// Querier lists it as.
	storeHTTP map[string]string
}

var _ monitoring.Backend = (*Backend)(nil)

// New builds the backend; cat is the metric catalog the storage bindings fill.
func New(cfg Config, cat monitoring.FieldCatalog) (*Backend, error) {
	if len(cfg.QueryURLs) == 0 {
		return nil, errors.New("thanos query URL is empty")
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
	client, err := promapi.NewClient(promapi.Config{
		ConnectTimeout: cfg.ConnectTimeout,
		BaseURLs:       cfg.QueryURLs,
		Timeout:        cfg.Timeout,
		Headers:        cfg.Headers,
		TLS:            cfg.TLS,
		Params: url.Values{
			// The Querier deduplicates by default; it is sent so a querier
			// started otherwise still merges replicas.
			"dedup":            {"true"},
			"partial_response": {strconv.FormatBool(cfg.PartialResponse)},
		},
	})
	if err != nil {
		return nil, err
	}
	engine, err := promql.NewEngine(cat, client, client, cfg.Limits)
	if err != nil {
		return nil, err
	}
	return &Backend{Engine: engine, write: write, client: client, gateways: cfg.Gateways, extras: cfg.Extras, prober: node.NewProber()}, nil
}

// WriteEndpoints implements monitoring.Backend.
func (b *Backend) WriteEndpoints() []monitoring.Endpoint {
	return append([]monitoring.Endpoint(nil), b.write...)
}

// Capabilities implements monitoring.Backend.
func (b *Backend) Capabilities() monitoring.BackendCaps {
	return monitoring.BackendCaps{"promql": true}
}
