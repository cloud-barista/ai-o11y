package victoria

import (
	"context"
	"net/url"
	"strings"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
)

// The VictoriaMetrics programs, by the name their vm_app_version gives. The
// counters of received samples are those that change when a node's flow is
// cut (measured on v1.155.0): rows a single node or vminsert accepted, rows
// a vmstorage read from the vminserts, rows a vmagent accepted.
var types = map[string]node.Type{
	"vmauth":           {Name: "vmauth", Kind: monitoring.ComponentWrite, HealthPath: "/health"},
	"vmagent":          {Name: "vmagent", Kind: monitoring.ComponentRelay, HealthPath: "/health", Ingest: "vmagent_rows_inserted_total"},
	"vminsert":         {Name: "vminsert", Kind: monitoring.ComponentRelay, HealthPath: "/health", Ingest: "vm_rows_inserted_total"},
	"vmselect":         {Name: "vmselect", Kind: monitoring.ComponentRead, HealthPath: "/health"},
	"vmstorage":        {Name: "vmstorage", Kind: monitoring.ComponentStore, HealthPath: "/health", Ingest: "vm_vminsert_metrics_read_total", DataNode: true},
	"victoria-metrics": {Name: "victoria-metrics", Kind: monitoring.ComponentStore, HealthPath: "/health", Ingest: "vm_rows_inserted_total", DataNode: true},
}

// vmstorageHTTPPort is the port a vmstorage serves HTTP on by default;
// vminsert and vmselect name a vmstorage by its RPC address (8400, 8401).
const vmstorageHTTPPort = 8482

// reachable is the vminsert gauge that is 1 while it reaches a vmstorage
// node (addr) for an RPC call (rpc_call), 0 while it does not (VictoriaMetrics
// cluster app/vminsert/netstorage/netstorage.go).
const reachable = "vm_rpc_vmstorage_is_reachable"

// detect tells a VictoriaMetrics program from its metrics.
func detect(fams node.Families) (node.Type, bool) {
	t, ok := types[node.VMApp(fams)]
	return t, ok
}

// Health finds the storage's components and checks each directly:
//   - the query addresses, by a constant query;
//   - the write addresses, at their base when a VictoriaMetrics program
//     serves there;
//   - what each configured vmauth gateway routes to (Gateways in Config),
//     and the vminserts named in InsertMetricsURLs;
//   - behind those, the storage nodes a vmagent writes to (its remote write
//     URLs, shown only with -remoteWrite.showURL), a vminsert writes to and
//     a vmselect reads from (their per-node RPC metrics).
//
// VictoriaMetrics has no API listing its nodes, so a component no gateway
// file, setting or other component names is not found.
func (b *Backend) Health(ctx context.Context) (monitoring.BackendHealth, error) {
	c := node.NewChecker(b.prober, detect)
	queries := map[string][]string{}
	probe := "/api/v1/query?" + url.Values{"query": {promql.ProbeExpr()}}.Encode()
	for _, base := range b.client.BaseURLs() {
		comp := monitoring.Component{
			ID: monitoring.ComponentID(monitoring.ComponentQuery, base), Kind: monitoring.ComponentQuery,
			Name: base, Status: monitoring.StatusUp, Configured: true, Checked: true,
		}
		var data any
		if err := b.client.GetData(ctx, base, probe, &data); err != nil {
			comp.Status, comp.Reason = monitoring.StatusDown, err.Error()
		}
		c.Graph.Add(comp)
		queries[node.Base(base)] = append(queries[node.Base(base)], comp.ID)
	}
	writes := c.Writes(ctx, b.write)
	c.Gateways(ctx, b.gateways, writes, queries)
	for _, u := range b.extras {
		c.At(ctx, node.Base(u), monitoring.ComponentOther, true)
	}
	for _, u := range b.inserts {
		c.At(ctx, node.Base(u), monitoring.ComponentRelay, true)
	}

	// Follow what the components found so far write to and read from. Each
	// step adds storage nodes only, which name nothing further.
	for _, comp := range c.Graph.Health().Components {
		fams := c.Metrics(comp.ID)
		if fams == nil {
			continue
		}
		switch comp.Type {
		case "vmagent":
			urls, hidden := remoteWriteURLs(fams)
			for _, u := range urls {
				target, _ := c.At(ctx, node.Base(u), monitoring.ComponentStore, false)
				c.Graph.Link(monitoring.Link{From: comp.ID, To: target.ID, Reason: "remote write"})
			}
			if hidden {
				held := c.Graph.Get(comp.ID)
				if held.Detail == nil {
					held.Detail = map[string]string{}
				}
				held.Detail["remote_write"] = "hidden: start vmagent with -remoteWrite.showURL to show where it writes"
			}
		case "vminsert":
			for addr, ok := range reachableNodes(fams) {
				target, _ := c.At(ctx, node.WithPort(addr, vmstorageHTTPPort), monitoring.ComponentStore, false)
				l := monitoring.Link{From: comp.ID, To: target.ID, Status: monitoring.StatusUp, Reason: "vminsert reaches it"}
				if !ok {
					l.Status, l.Reason = monitoring.StatusDown, "vminsert does not reach it"
				}
				c.Graph.Link(l)
			}
		case "vmselect":
			for _, addr := range node.LabelValues(fams, "vm_requests_total", "addr") {
				target, _ := c.At(ctx, node.WithPort(addr, vmstorageHTTPPort), monitoring.ComponentStore, false)
				c.Graph.Link(monitoring.Link{From: target.ID, To: comp.ID, Reason: "vmselect reads it"})
			}
		}
	}
	return c.Graph.Health(), nil
}

// remoteWriteURLs are the URLs a vmagent writes to, from the labels of its
// remote write metrics ("1:http://vm-a:8428/api/v1/write"). hidden is true
// when vmagent hides them ("1:secret-url"), as it does unless started with
// -remoteWrite.showURL.
func remoteWriteURLs(fams node.Families) (urls []string, hidden bool) {
	seen := map[string]bool{}
	for name := range fams {
		var label string
		switch {
		case strings.HasPrefix(name, "vmagent_remotewrite_"):
			label = "url"
		case strings.HasPrefix(name, "vm_persistentqueue_"):
			label = "name"
		default:
			continue
		}
		for _, v := range node.LabelValues(fams, name, label) {
			_, u, ok := strings.Cut(v, ":")
			if !ok {
				continue
			}
			if u == "secret-url" {
				hidden = true
				continue
			}
			if node.Base(u) != "" && !seen[u] {
				seen[u] = true
				urls = append(urls, u)
			}
		}
	}
	return urls, hidden
}

// reachableNodes reads, from a vminsert's metrics, whether it reaches each
// vmstorage node: true only when every RPC call to it is reachable.
func reachableNodes(fams node.Families) map[string]bool {
	nodes := map[string]bool{}
	f, ok := fams[reachable]
	if !ok {
		return nodes
	}
	for _, m := range f.GetMetric() {
		addr := node.Label(m, "addr")
		v, ok := node.Value(m)
		if addr == "" || !ok {
			continue
		}
		up := v == 1
		if prev, seen := nodes[addr]; seen {
			up = up && prev
		}
		nodes[addr] = up
	}
	return nodes
}
