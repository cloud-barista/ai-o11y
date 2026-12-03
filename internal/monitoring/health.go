package monitoring

import "time"

// Status is the state a health check found a component or a link in.
type Status string

const (
	StatusUp   Status = "up"
	StatusDown Status = "down"
	// StatusUnknown is a component nothing could be learned about, such as
	// one behind a query address that could not be reached.
	StatusUnknown Status = "unknown"
	// StatusStandby is a link a collector keeps in reserve: a write address
	// it sends to only while the ones before it fail. Links only.
	StatusStandby Status = "standby"
)

// Component kinds of the topology: the columns of the picture, in the order
// data flows through them.
const (
	// ComponentVM is a VM's collector.
	ComponentVM = "vm"
	// ComponentWrite is a write address collectors send to: a gateway, or a
	// storage node written to directly.
	ComponentWrite = "write"
	// ComponentRelay passes writes on to the storage nodes, such as a vmagent
	// or a vminsert.
	ComponentRelay = "relay"
	// ComponentStore is a storage node that keeps the samples, such as a
	// vmstorage, a single-node VictoriaMetrics, a Prometheus or a Thanos
	// Receive.
	ComponentStore = "store"
	// ComponentRead reads the storage nodes for the query addresses, such as
	// a vmselect, a Thanos Sidecar or a Store Gateway.
	ComponentRead = "read"
	// ComponentQuery is a query address ai-o11y queries.
	ComponentQuery = "query"
	// ComponentOther is a component outside the write and read path, such as
	// a Thanos Compactor.
	ComponentOther = "other"
)

// Component is one part of the monitoring path and the state it was found in.
type Component struct {
	// ID is unique across kinds: the kind, a colon and the component's own
	// name, such as "query:http://thanos-query-1:10902".
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Status Status `json:"status"`
	// Reason says why a component is not up.
	Reason string `json:"reason,omitempty"`
	// Detail is what the storage tells of the component, such as a Thanos
	// store's type.
	Detail map[string]string `json:"detail,omitempty"`
	// Type is the program the component runs, such as "vmagent" or
	// "prometheus"; empty when it could not be told.
	Type string `json:"type,omitempty"`
	// Configured is a component named in ai-o11y's configuration or a file it
	// reads (a gateway's), rather than one a storage reported: it is dropped
	// as soon as the configuration stops naming it, while a reported one
	// that stops being reported stays, down, for a while.
	Configured bool `json:"-"`
	// DataNode is a component that keeps samples: one data should keep
	// arriving at, so too little arriving makes it down.
	DataNode bool `json:"-"`
	// Ingested is the component's counter of samples received when it was
	// checked; nil when it has none or could not be read.
	Ingested *float64 `json:"-"`
	// Checked is a component whose status the storage check settled. One
	// that is not (a write address with nothing to ask) takes its status
	// from what the collectors report of sending to it.
	Checked bool `json:"-"`
}

// Link is a connection between two components, by their IDs, in the
// direction data flows.
type Link struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Status Status `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// ComponentID is the ID of the component of kind named name.
func ComponentID(kind, name string) string { return kind + ":" + name }

// BackendHealth is what a storage reports of its own components: its query
// and write addresses and, where it tells, the storage nodes behind them.
type BackendHealth struct {
	Components []Component
	Links      []Link
}

// Delivery is what the storage holds of one VM's collector sending.
type Delivery struct {
	EntityID string
	// LastSeen is the time of the newest sample of each collector, by
	// collector key (CollectorHostmetrics, ...), for the collectors the
	// storage holds a sample of.
	LastSeen map[string]time.Time
	// Writes are the collector's own counts per write address over the
	// storage's window; empty when the collector reports none.
	Writes []WriteDelivery
	// QueueSize is the number of batches waiting in the collector's send
	// queue, the largest across its write addresses; nil when it reports
	// none.
	QueueSize *float64
}

// WriteDelivery is a collector's sending to one write address.
type WriteDelivery struct {
	// Address is the write address' host and port, as the collector names it.
	Address string
	// Sent and Failed are data points sent and refused over the window.
	Sent   float64
	Failed float64
	// RecentSent and RecentFailed are the same over the recent window, so a
	// stop shows soon; Recent says the storage had them.
	RecentSent   float64
	RecentFailed float64
	Recent       bool
}
