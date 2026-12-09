package thanos

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node"
)

// storesPath is the Querier API that lists the store APIs it reaches, by
// component type (receive, sidecar, store, rule, query), with the result of
// its last check of each (Thanos pkg/api/query/v1.go, /stores).
const storesPath = "/api/v1/stores"

// thanosHTTPPort is the port a Thanos component serves HTTP (health,
// metrics) on by default; the Querier names a store by its gRPC address.
const thanosHTTPPort = 10902

// headSamples is the counter of samples a Prometheus TSDB took in, which a
// Prometheus and a Thanos Receive both expose.
const headSamples = "prometheus_tsdb_head_samples_appended_total"

// The programs of a Prometheus-based storage. /-/ready rather than
// /-/healthy: a Sidecar stays healthy while its Prometheus is gone and only
// stops being ready (measured on v0.42.5).
var (
	typePrometheus = node.Type{Name: "prometheus", Kind: monitoring.ComponentStore, HealthPath: "/-/ready", Ingest: headSamples, DataNode: true}
	typeReceive    = node.Type{Name: "receive", Kind: monitoring.ComponentStore, HealthPath: "/-/ready", Ingest: headSamples, DataNode: true}
	typeSidecar    = node.Type{Name: "sidecar", Kind: monitoring.ComponentRead, HealthPath: "/-/ready"}
	typeStore      = node.Type{Name: "store", Kind: monitoring.ComponentRead, HealthPath: "/-/ready"}
	typeQuery      = node.Type{Name: "query", Kind: monitoring.ComponentQuery, HealthPath: "/-/ready"}
	typeCompact    = node.Type{Name: "compact", Kind: monitoring.ComponentOther, HealthPath: "/-/healthy"}
	typeVMAuth     = node.Type{Name: "vmauth", Kind: monitoring.ComponentWrite, HealthPath: "/health"}
)

// byStoreType is the program the Querier's store type names.
var byStoreType = map[string]node.Type{
	"receive": typeReceive, "sidecar": typeSidecar, "store": typeStore, "query": typeQuery,
}

// detect tells a program from its metrics: a Thanos component by the
// families only it exposes, a Prometheus by its TSDB without them.
func detect(fams node.Families) (node.Type, bool) {
	switch {
	case node.HasPrefix(fams, "thanos_receive_"):
		return typeReceive, true
	case node.HasPrefix(fams, "thanos_sidecar_"):
		return typeSidecar, true
	case node.HasPrefix(fams, "thanos_bucket_store_"):
		return typeStore, true
	case node.HasPrefix(fams, "thanos_compact_"):
		return typeCompact, true
	case node.HasPrefix(fams, "thanos_query_"), node.HasPrefix(fams, "thanos_store_nodes_"):
		return typeQuery, true
	case node.HasPrefix(fams, "thanos_"):
		return node.Type{}, false
	case fams[headSamples] != nil:
		return typePrometheus, true
	case node.VMApp(fams) == "vmauth":
		return typeVMAuth, true
	}
	return node.Type{}, false
}

// storeStatus is one store API as the Querier lists it
// (pkg/query/endpointset.go EndpointStatus).
type storeStatus struct {
	Name      string              `json:"name"`
	LastCheck time.Time           `json:"lastCheck"`
	LastError *string             `json:"lastError"`
	LabelSets []map[string]string `json:"labelSets"`
}

// Health finds the storage's components and checks each directly:
//   - the query addresses, and the store APIs every Querier lists
//     (/api/v1/stores), each checked at its HTTP port;
//   - the write addresses, at their base when a Prometheus serves there (a
//     Receive's write port serves no metrics);
//   - what each configured vmauth gateway routes to (Gateways in Config).
//
// A Querier drops a store it has failed to reach for --store.unhealthy-timeout
// (5m by default); the health check keeps the stores it has seen and reports
// one that disappeared as down.
func (b *Backend) Health(ctx context.Context) (monitoring.BackendHealth, error) {
	c := node.NewChecker(b.prober, detect)
	queries := map[string][]string{}
	listings := map[string]map[string][]storeStatus{}
	for _, base := range b.client.BaseURLs() {
		qid := monitoring.ComponentID(monitoring.ComponentQuery, base)
		comp := monitoring.Component{
			ID: qid, Kind: monitoring.ComponentQuery, Name: base,
			Status: monitoring.StatusUp, Configured: true, Checked: true,
		}
		var byType map[string][]storeStatus
		if err := b.client.GetData(ctx, base, storesPath, &byType); err != nil {
			comp.Status, comp.Reason = monitoring.StatusDown, err.Error()
		} else {
			listings[qid] = byType
		}
		c.Graph.Add(comp)
		queries[node.Base(base)] = append(queries[node.Base(base)], qid)
	}
	writes := c.Writes(ctx, b.write)
	c.Gateways(ctx, b.gateways, writes, queries)
	for _, u := range b.extras {
		c.At(ctx, node.Base(u), monitoring.ComponentOther, true)
	}

	// A Querier found behind a gateway lists its stores itself; asked
	// directly, its listing ties each store to it rather than to the gateway.
	direct := false
	for _, comp := range c.Graph.Health().Components {
		if comp.Type != typeQuery.Name || comp.Configured && listings[comp.ID] != nil {
			continue
		}
		raw, err := b.prober.Get(ctx, node.Base(comp.Name)+storesPath)
		if err != nil {
			continue
		}
		var env struct {
			Status string                   `json:"status"`
			Data   map[string][]storeStatus `json:"data"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Status == "success" {
			listings[comp.ID] = env.Data
			direct = true
		}
	}

	for _, qid := range slices.Sorted(maps.Keys(listings)) {
		if direct && strings.HasPrefix(qid, monitoring.ComponentQuery+":") && c.Graph.Get(qid).Type == "" {
			continue
		}
		byType := listings[qid]
		for _, typ := range slices.Sorted(maps.Keys(byType)) {
			for _, s := range byType[typ] {
				t, known := byStoreType[typ]
				kind := monitoring.ComponentRead
				if known {
					kind = t.Kind
				}
				comp, _ := c.At(ctx, b.storeHTTPBase(ctx, s.Name, t, known), kind, false)
				if comp.Type == "" && known {
					comp.Type, comp.DataNode = t.Name, t.DataNode
				}
				if comp.Detail == nil {
					comp.Detail = map[string]string{}
				}
				comp.Detail["store_api"] = s.Name
				if ls := labelSets(s.LabelSets); ls != "" {
					comp.Detail["labels"] = ls
				}
				link := monitoring.Link{From: comp.ID, To: qid, Status: monitoring.StatusUp, Reason: "listed by the Querier"}
				if s.LastError != nil {
					link.Status, link.Reason = monitoring.StatusDown, *s.LastError
				}
				c.Graph.Link(link)
			}
		}
	}
	return c.Graph.Health(), nil
}

// storeHTTPBases are the HTTP addresses a store API at the gRPC address grpc
// may serve its health and metrics on, in the order tried: the port after
// its gRPC port, as Thanos's defaults (10901, 10902) and the distributed
// layouts of poc/deploy (Store Gateway 10905, 10906) pair them, then
// thanosHTTPPort.
func storeHTTPBases(grpc string) []string {
	def := node.WithPort(grpc, thanosHTTPPort)
	_, p, err := net.SplitHostPort(grpc)
	if err != nil {
		return []string{def}
	}
	port, err := strconv.Atoi(p)
	if err != nil || port+1 == thanosHTTPPort {
		return []string{def}
	}
	return []string{node.WithPort(grpc, port+1), def}
}

// storeHTTPBase is the HTTP address to check the store API at grpc at, which
// the Querier lists as the program want (known when it is one of
// byStoreType). With more than one candidate (storeHTTPBases) it is the
// first whose metrics tell want, kept for the next checks; else the first
// not taken by another program, so a Store Gateway that is down shows down
// rather than as the Sidecar on the same host.
func (b *Backend) storeHTTPBase(ctx context.Context, grpc string, want node.Type, known bool) string {
	bases := storeHTTPBases(grpc)
	if len(bases) == 1 || !known {
		return bases[len(bases)-1]
	}
	b.mu.Lock()
	base, ok := b.storeHTTP[grpc]
	b.mu.Unlock()
	if ok {
		return base
	}
	free := ""
	for _, base := range bases {
		fams, err := b.prober.Families(ctx, base)
		if err == nil {
			if t, ok := detect(fams); ok {
				if t.Name != want.Name {
					continue
				}
				b.mu.Lock()
				if b.storeHTTP == nil {
					b.storeHTTP = map[string]string{}
				}
				b.storeHTTP[grpc] = base
				b.mu.Unlock()
				return base
			}
		}
		if free == "" {
			free = base
		}
	}
	if free == "" {
		return bases[len(bases)-1]
	}
	return free
}

// labelSets writes a store's external label sets as "k=v,k=v" joined by "; ".
func labelSets(sets []map[string]string) string {
	out := make([]string, 0, len(sets))
	for _, set := range sets {
		pairs := make([]string, 0, len(set))
		for _, k := range slices.Sorted(maps.Keys(set)) {
			pairs = append(pairs, k+"="+set[k])
		}
		out = append(out, strings.Join(pairs, ","))
	}
	return strings.Join(out, "; ")
}
