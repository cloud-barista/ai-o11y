package node

import (
	"maps"
	"slices"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// Graph gathers the components and links a backend finds, each component
// once by ID.
type Graph struct {
	comps map[string]*monitoring.Component
	links map[[2]string]monitoring.Link
}

// NewGraph returns an empty graph.
func NewGraph() *Graph {
	return &Graph{comps: map[string]*monitoring.Component{}, links: map[[2]string]monitoring.Link{}}
}

// Add puts c in the graph under its ID and returns the one held. When the ID
// is already there, the one held is kept, configured if either is.
func (g *Graph) Add(c monitoring.Component) *monitoring.Component {
	if c.ID == "" {
		c.ID = monitoring.ComponentID(c.Kind, c.Name)
	}
	if held, ok := g.comps[c.ID]; ok {
		held.Configured = held.Configured || c.Configured
		return held
	}
	g.comps[c.ID] = &c
	return &c
}

// Get is the component with id, nil when absent.
func (g *Graph) Get(id string) *monitoring.Component { return g.comps[id] }

// Link connects from to to, in the direction data flows. When the graph is
// read, a link is no better than its ends: one given no status, or a better
// one than an end's (a vminsert still reporting a stopped vmstorage
// reachable), takes the worse end's.
func (g *Graph) Link(l monitoring.Link) {
	if _, ok := g.links[[2]string{l.From, l.To}]; ok && l.Status == "" {
		return
	}
	g.links[[2]string{l.From, l.To}] = l
}

// Health is the graph's components and links, in ID order.
func (g *Graph) Health() monitoring.BackendHealth {
	var h monitoring.BackendHealth
	for _, id := range slices.Sorted(maps.Keys(g.comps)) {
		h.Components = append(h.Components, *g.comps[id])
	}
	keys := slices.SortedFunc(maps.Keys(g.links), func(a, b [2]string) int {
		if a[0] != b[0] {
			if a[0] < b[0] {
				return -1
			}
			return 1
		}
		switch {
		case a[1] < b[1]:
			return -1
		case a[1] > b[1]:
			return 1
		}
		return 0
	})
	for _, k := range keys {
		l := g.links[k]
		ends := worse(g.status(l.From), g.status(l.To))
		switch {
		case l.Status == "":
			l.Status = ends
		case worse(l.Status, ends) != l.Status:
			l.Status, l.Reason = ends, "an end is "+string(ends)
		}
		h.Links = append(h.Links, l)
	}
	return h
}

func (g *Graph) status(id string) monitoring.Status {
	if c, ok := g.comps[id]; ok && c.Status != "" {
		return c.Status
	}
	return monitoring.StatusUnknown
}

// worse is the worse of two statuses: down, then unknown, then up.
func worse(a, b monitoring.Status) monitoring.Status {
	rank := map[monitoring.Status]int{monitoring.StatusUp: 0, monitoring.StatusUnknown: 1, monitoring.StatusDown: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}
