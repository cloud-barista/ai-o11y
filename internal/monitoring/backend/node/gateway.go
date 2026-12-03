package node

import (
	"context"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// Found is a component a check reached and the metrics it answered.
type Found struct {
	ID   string
	Fams Families
}

// Checker discovers each base address once per check.
type Checker struct {
	Prober *Prober
	Detect Detector
	Graph  *Graph
	seen   map[string]Found
}

// NewChecker returns a checker over an empty graph.
func NewChecker(p *Prober, detect Detector) *Checker {
	return &Checker{Prober: p, Detect: detect, Graph: NewGraph(), seen: map[string]Found{}}
}

// At checks the component at base once and returns it as held in the graph,
// with its metrics (nil when it gave none). kind is the column for a program
// the detector does not tell. The ID is the column and base.
func (c *Checker) At(ctx context.Context, base, kind string, configured bool) (*monitoring.Component, Families) {
	if f, ok := c.seen[base]; ok {
		held := c.Graph.Get(f.ID)
		held.Configured = held.Configured || configured
		return held, f.Fams
	}
	comp, fams := c.Prober.Discover(ctx, base, kind, c.Detect)
	comp.Configured = configured
	comp.ID = monitoring.ComponentID(comp.Kind, base)
	held := c.Graph.Add(comp)
	c.seen[base] = Found{ID: held.ID, Fams: fams}
	return held, fams
}

// Gateway adds what the vmauth configuration at file routes to: each write
// route's component linked from every write address in writeIDs, each query
// route's component linked to every query address in queryIDs. It returns
// the components it added. A file that cannot be read is noted on the
// gateway's addresses and adds nothing.
func (c *Checker) Gateway(ctx context.Context, file string, writeIDs, queryIDs []string) []*monitoring.Component {
	gw, err := ReadVMAuth(file)
	if err != nil {
		for _, id := range append(append([]string(nil), writeIDs...), queryIDs...) {
			if comp := c.Graph.Get(id); comp != nil {
				if comp.Detail == nil {
					comp.Detail = map[string]string{}
				}
				comp.Detail["gateway_config"] = "cannot read " + file + ": " + err.Error()
			}
		}
		return nil
	}
	var out []*monitoring.Component
	for _, base := range gw.Write {
		comp, _ := c.At(ctx, base, monitoring.ComponentRelay, true)
		for _, w := range writeIDs {
			c.Graph.Link(monitoring.Link{From: w, To: comp.ID, Reason: "gateway route"})
		}
		out = append(out, comp)
	}
	for _, base := range gw.Query {
		comp, _ := c.At(ctx, base, monitoring.ComponentRead, true)
		for _, q := range queryIDs {
			c.Graph.Link(monitoring.Link{From: comp.ID, To: q, Reason: "gateway route"})
		}
		out = append(out, comp)
	}
	return out
}

// Metrics is the metrics component id answered this check, nil when none.
func (c *Checker) Metrics(id string) Families {
	for _, f := range c.seen {
		if f.ID == id {
			return f.Fams
		}
	}
	return nil
}

// GatewayFile pairs a vmauth configuration file with the addresses that
// gateway is reached at: ai-o11y's write and query addresses, by base.
type GatewayFile struct {
	Bases []string
	File  string
}

// Writes adds the write addresses collectors send to, one component per
// address, and returns their IDs by base. An address is checked at its base
// when a known program serves metrics there; one that does not (a Thanos
// Receive's write port) is left unchecked, its status to come from what the
// collectors report of sending to it.
func (c *Checker) Writes(ctx context.Context, eps []monitoring.Endpoint) map[string][]string {
	ids := map[string][]string{}
	for _, e := range eps {
		base := Base(e.URL)
		comp := monitoring.Component{
			ID: monitoring.ComponentID(monitoring.ComponentWrite, e.URL), Kind: monitoring.ComponentWrite,
			Name: e.URL, Configured: true,
		}
		if base != "" {
			probed, fams := c.Prober.Discover(ctx, base, monitoring.ComponentWrite, c.Detect)
			if probed.Type != "" {
				comp.Type, comp.DataNode, comp.Ingested = probed.Type, probed.DataNode, probed.Ingested
				comp.Status, comp.Reason, comp.Checked = probed.Status, probed.Reason, true
			}
			c.seen[base+"#write:"+e.URL] = Found{ID: comp.ID, Fams: fams}
		}
		held := c.Graph.Add(comp)
		ids[base] = append(ids[base], held.ID)
	}
	return ids
}

// Gateways expands every gateway file whose bases are among ai-o11y's write
// or query addresses.
func (c *Checker) Gateways(ctx context.Context, files []GatewayFile, writes, queries map[string][]string) {
	for _, gf := range files {
		var w, q []string
		for _, b := range gf.Bases {
			w = append(w, writes[b]...)
			q = append(q, queries[b]...)
		}
		c.Gateway(ctx, gf.File, w, q)
	}
}
