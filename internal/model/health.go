package model

import "time"

// ComponentStatus is one part of the monitoring path as the last health check
// found it.
type ComponentStatus struct {
	// ID is the kind, a colon and the component's own name.
	ID string `json:"id" example:"query:http://thanos-query-1:10902"`
	// Kind is the column of the picture, in the order data flows: vm (a VM's
	// collector), write (a write address), relay (passes writes on, such as
	// a vmagent or vminsert), store (keeps samples: vmstorage, single-node
	// VictoriaMetrics, Prometheus, Thanos Receive), read (reads the storage
	// nodes: vmselect, Thanos Sidecar or Store Gateway), query (a query
	// address) or other (such as a Thanos Compactor).
	Kind string `json:"kind" example:"query" enums:"vm,write,relay,store,read,query,other"`
	// Type is the program the component runs, such as vmagent or prometheus;
	// empty when it could not be told.
	Type string `json:"type,omitempty" example:"vmstorage"`
	// Name is the component's display name: a VM's target name, an address.
	Name   string `json:"name" example:"http://thanos-query-1:10902"`
	Status string `json:"status" example:"up" enums:"up,down,unknown"`
	// Reason says why the component is not up.
	Reason string `json:"reason,omitempty" example:"no sample for 2m30s"`
	// Since is when the component's status last changed.
	Since     time.Time `json:"since"`
	CheckedAt time.Time `json:"checkedAt"`
	// Detail is what the check learned of the component, such as a VM's
	// last sample per collector (last_seen.<collector>), a node's current
	// rate of received samples (ingest_rate) or whether a node that came
	// back was sent what it missed (last_recovery).
	Detail map[string]string `json:"detail,omitempty"`
	// Rates are the component's recent rates of received samples per
	// second, oldest first: a storage component's own counter, or for a
	// write address with none, what the collectors sent to it.
	Rates []RatePoint `json:"rates,omitempty"`
}

// RatePoint is a rate of received samples per second at a time. Gap marks
// a check that could not read the component: there is no value for it.
type RatePoint struct {
	T   time.Time `json:"t"`
	V   float64   `json:"v" example:"18.2"`
	Gap bool      `json:"gap,omitempty"`
}

// HealthEvent is a change of a component's or link's status, or the verdict
// on a storage node that came back.
type HealthEvent struct {
	At     time.Time `json:"at"`
	ID     string    `json:"id"`
	Kind   string    `json:"kind"`
	Name   string    `json:"name"`
	From   string    `json:"from" example:"up"`
	To     string    `json:"to" example:"down"`
	Reason string    `json:"reason,omitempty" example:"no samples arriving"`
}

// LinkStatus is a connection between two components, in the direction data
// flows, as the last health check found it.
type LinkStatus struct {
	From   string    `json:"from" example:"vm:node-uid-1"`
	To     string    `json:"to" example:"write:http://thanos-receive:19291/api/v1/otlp/v1/metrics"`
	// Status standby is a write address a collector keeps in reserve: in
	// failover order after the one it sends to, used while that one fails.
	Status string    `json:"status" example:"up" enums:"up,down,unknown,standby"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since"`
}

// HealthResp is the summary of the last health check.
type HealthResp struct {
	// Status is down when any component is down, unknown when none is down
	// but some is unknown, up otherwise.
	Status    string    `json:"status" example:"up" enums:"up,down,unknown"`
	CheckedAt time.Time `json:"checkedAt"`
	// Counts are the components per kind and status.
	Counts map[string]map[string]int `json:"counts"`
	// Problems are the components that are down or unknown.
	Problems []ComponentStatus `json:"problems"`
}

// TopologyResp is the monitoring path as a graph: its components in columns
// (see ComponentStatus.Kind) and the links between them, each with its
// status, and the latest status changes.
type TopologyResp struct {
	CheckedAt time.Time         `json:"checkedAt"`
	Nodes     []ComponentStatus `json:"nodes"`
	Links     []LinkStatus      `json:"links"`
	// Events are the latest status changes, newest first.
	Events []HealthEvent `json:"events"`
}
