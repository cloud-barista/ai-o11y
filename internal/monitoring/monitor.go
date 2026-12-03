// Package monitoring holds the four seams of the monitoring control plane: where
// targets come from, how a collector is configured for them, which metrics are
// collected, and which backend stores and answers queries. Samples never pass
// through ai-o11y; it only lists targets, renders collector configuration and
// queries the backend.
package monitoring

import (
	"context"
	"fmt"

	"time"
)

// LabelEntityID is the one label ai-o11y puts on every series of a target. Its
// value is the target's key in the management platform, used as is; ai-o11y
// issues no identifiers of its own. Which platform field the key holds is the
// adapter's TargetSource.KeyField.
const LabelEntityID = "entity_id"

// Target is one thing to monitor in the common model every management platform
// adapter fills: fixed common fields, plus the platform's own attributes in
// Extra. Apart from
// EntityID, none of it is put on series; it is what the mapping layer selects
// targets by.
type Target struct {
	// EntityID is the target's key in the management platform, such as a
	// Tumblebug node's Uid. It does not change over the target's life; a
	// re-created target is a different target.
	EntityID string
	// Kind is the kind of target, such as "vm" or "host".
	Kind string
	// Name is the platform's display name for the target.
	Name     string
	Provider string // cloud provider, such as "aws"
	Region   string
	// OS is the operating system family, such as "linux" or "windows"; empty
	// when the platform does not say.
	OS string
	// GPUCount and GPUModel describe the GPUs the platform reports for the
	// target; zero means none.
	GPUCount int
	GPUModel string
	// Extra holds the platform's own attributes, such as a Tumblebug
	// namespace.
	Extra map[string]string
}

// Validate reports a target an adapter must not return.
func (t Target) Validate() error {
	if t.EntityID == "" {
		return fmt.Errorf("target %q has no key", t.Name)
	}
	if t.Kind == "" {
		return fmt.Errorf("target %q has no kind", t.EntityID)
	}
	return nil
}

// Scope narrows a TargetSource listing, for example to one namespace.
type Scope map[string]string

// TargetSource is the adapter to the management platform a deployment runs
// with, such as Tumblebug. A deployment has one; it lists every target the
// platform has registered. Infrastructure platforms (OpenStack, vCenter, a
// CSP) are not target sources: they are reached through a collection path.
type TargetSource interface {
	// KeyField names the platform field Target.EntityID holds, such as
	// "NodeInfo.Uid", so what entity_id refers to can be looked up in one
	// place.
	KeyField() string
	List(ctx context.Context, scope Scope) ([]Target, error)
	// Exists reports whether the platform still has t. It returns false only
	// when the platform answers that t is gone; any other failure is an
	// error, so a caller never drops a target it could not check.
	Exists(ctx context.Context, t Target) (bool, error)
	// Fetch returns the one target ref names in the platform's own terms,
	// such as CB-Tumblebug's nsId, infraId and nodeId. It is how a target is
	// described when only its platform names are known.
	Fetch(ctx context.Context, ref map[string]string) (Target, error)
}

// Path is how samples are collected.
type Path string

const (
	// PathAgent runs a collector inside the node.
	PathAgent Path = "agent"
	// PathAPIPoll polls a management API (vSphere, a CSP) from outside the node.
	PathAPIPoll Path = "api_poll"
)

// ConfigFragment is one piece of collector configuration; fragments for a node
// are merged into one collector config file.
type ConfigFragment struct {
	Receivers  map[string]any
	Processors map[string]any
	Pipelines  map[string]any
}

// CollectorKind turns a target into collector configuration. What a collector
// collects is its own fixed list, not the metric catalog's: the catalog says
// what is answered, the collector what is sent.
type CollectorKind interface {
	// Name is the collector key the storage bindings name a field's source
	// by, such as "hostmetrics".
	Name() string
	Path() Path
	AppliesTo(t Target) bool
	Render(t Target) (ConfigFragment, error)
}

// MetricKind says how a field relates to time, which decides how a query
// aggregates it over a window and whether the storage takes a counter's rate.
type MetricKind string

const (
	// KindGauge is a value at an instant; a window aggregates it with the
	// *_over_time functions.
	KindGauge MetricKind = "gauge"
	// KindRate is a per-second rate of a counter, already an average over the
	// range its rate is taken over.
	KindRate MetricKind = "rate"
	// KindInfo carries its value in labels, with a constant sample value.
	KindInfo MetricKind = "info"
)

// Target kinds a field is split by within one VM. TargetVM means one value
// per VM. The others are sub-targets of a VM, named by these keys in requests
// and answers; each storage maps a key to the label its series carry.
const (
	TargetVM        = "vm"
	TargetDisk      = "disk"
	TargetMount     = "mount"
	TargetInterface = "interface"
	TargetGPU       = "gpu"
	TargetMIG       = "mig"
	TargetProcess   = "process"
)

// Field is one entry of the metric catalog: a value the API answers, the same
// whichever storage holds it. Its name is ai-o11y's own (memory.used); where
// it comes from is in Description and Source, and how a storage fills it is
// that storage's own binding.
type Field struct {
	// Name is the field's name, such as memory.used or disk.io.read.
	Name string `json:"name"`
	// Area groups fields for listing: cpu, memory, paging, disk, filesystem,
	// network, system, process, gpu.
	Area string `json:"area"`
	// Unit is the OpenTelemetry unit notation, such as By, 1 or {cpu}.
	Unit string     `json:"unit"`
	Kind MetricKind `json:"kind"`
	// Target is what one value belongs to: a VM, or a sub-target of it such as
	// a disk. Empty means TargetVM.
	Target string `json:"target"`
	// ZeroFill says a query may take a missing value as 0: the collector leaves
	// the series out when it is zero.
	ZeroFill bool `json:"zeroFill"`
	// Requires lists what a target needs to have the field, such as
	// "os:linux".
	Requires []string `json:"requires,omitempty"`
	// Description says what the value means.
	Description string `json:"description"`
	// Source says which collector metric the value comes from, for people.
	Source string `json:"source"`
}

// TargetKind returns the field's target kind, TargetVM when it is empty.
func (f Field) TargetKind() string {
	if f.Target == "" {
		return TargetVM
	}
	return f.Target
}

// FieldCatalog resolves catalog fields by name.
type FieldCatalog interface {
	Lookup(name string) (Field, error)
	Fields() []Field
}

// ErrUnknownField is returned, wrapped, for a field the catalog does not have.
var ErrUnknownField = fmt.Errorf("unknown field")

// Endpoint is where collectors write.
type Endpoint struct {
	URL      string
	Protocol string
	Headers  map[string]string
	// BasicAuth, when set, is the account collectors write with.
	BasicAuth *BasicAuth
	// BearerTokenEnv, when set, is the environment variable on the
	// collector's host that holds the token collectors write with as
	// "Authorization: Bearer", so the token is in no configuration ai-o11y
	// renders or serves. It cannot be set together with BasicAuth.
	BearerTokenEnv string
	// TLS, when set, is how collectors verify an https endpoint.
	TLS *EndpointTLS
}

// EndpointTLS is how collectors verify an https endpoint's certificate.
type EndpointTLS struct {
	// CAPEM is the PEM of the CAs to verify against instead of the
	// collector host's, such as a private CA. It is public, so it is rendered
	// into the configuration rather than installed on each host.
	CAPEM string
	// InsecureSkipVerify accepts any certificate. It is for trying out a
	// setup only.
	InsecureSkipVerify bool
}

// BasicAuth is a basic auth account a collector writes with. ai-o11y knows
// only the username: the password is read on the collector's host from the
// environment variable PasswordEnv, so it is in no configuration ai-o11y
// renders or serves.
type BasicAuth struct {
	Username    string
	PasswordEnv string
}

// BackendCaps lists what a backend supports, such as "promql".
type BackendCaps map[string]bool

// TargetSet is the set of targets a query covers.
type TargetSet []Target

// AggFn names an aggregation.
type AggFn string

// Aggregations a query can ask for. Last only applies to a time window.
const (
	AggAvg   AggFn = "avg"
	AggMin   AggFn = "min"
	AggMax   AggFn = "max"
	AggSum   AggFn = "sum"
	AggCount AggFn = "count"
	AggLast  AggFn = "last"
)

// Reduce collapses sub-targets inside one VM, such as the disks of a VM.
// Kind is the sub-target kind to collapse, such as TargetDisk.
type Reduce struct {
	Kind string
	Fn   AggFn
}

// Agg aggregates over a time range.
type Agg struct {
	Fn    AggFn
	Range time.Duration
}

// TopK keeps the N highest (or lowest) series after per-target aggregation.
// For a graph (Step > 0) the series are ranked over the whole graph range,
// Start to End, with the Window function. PerKind, when set, keeps the top N
// within each value of that target kind.
type TopK struct {
	N       int
	Desc    bool
	PerKind string
}

// QueryRequest is the storage-neutral query the API builds for a view; each
// storage turns it into its own query. Steps apply in field order: the
// sub-target filter, the window over time per series, Within inside each VM,
// Across over the targets, then TopK.
type QueryRequest struct {
	Field   string
	Targets TargetSet
	// Sub keeps the series of the named sub-targets, such as {"disk": "sda"};
	// keys are target kinds.
	Sub map[string]string
	// Within collapses a sub-target kind inside each VM; nil keeps one series
	// per sub-target.
	Within *Reduce
	// Window aggregates each series over time; the zero value takes the
	// current value.
	Window Agg
	// Step is the graph's point interval; 0 means an instant query.
	Step time.Duration
	// Start and End are the graph's range when Step > 0. End alone is the
	// evaluation time of an instant query; a zero End means now.
	Start, End time.Time
	// Across combines the targets, keeping the GroupBy target kinds; empty
	// Across keeps one result per target and allows no GroupBy.
	Across  AggFn
	GroupBy []string
	TopK    *TopK
	// FillZero takes a missing value as 0 for a field with ZeroFill, for the
	// targets that are otherwise reporting.
	FillZero bool
}

// Point is one sample.
type Point struct {
	T time.Time
	V float64
}

// Series is one labelled result series as a storage returns it.
type Series struct {
	Labels map[string]string
	Points []Point
}

// Shape is the form of a result.
type Shape string

// Shapes of a result.
const (
	// ShapeRange is a graph: one value per series at each of Timestamps.
	ShapeRange Shape = "range"
	// ShapeInstant is one value per series.
	ShapeInstant Shape = "instant"
	// ShapeTop is one value per series, ranked.
	ShapeTop Shape = "top"
)

// Result is the common result model: the same whichever storage answered, used
// inside ai-o11y and served by the API as it is.
type Result struct {
	Field string `json:"metric" example:"disk.io.read"`
	Unit  string `json:"unit,omitempty" example:"By/s"`
	Shape Shape  `json:"shape,omitempty" enums:"range,instant,top" example:"range"`
	// Supported is false when the field cannot be answered; Reason says why
	// and the result has no series.
	Supported bool   `json:"supported" example:"true"`
	Reason    string `json:"reason,omitempty" example:""`
	// Partial is true when the storage answered with only some of its stores.
	Partial bool `json:"partial" example:"false"`
	// Timestamps are the points of a range result, in Unix seconds; every
	// series has one value per timestamp.
	Timestamps []int64        `json:"timestamps,omitempty"`
	Series     []ResultSeries `json:"series,omitempty"`
}

// ResultSeries is one series of a Result. Target says what it belongs to, by
// target kind: {"vm": "<entity id>", "disk": "sda"}.
type ResultSeries struct {
	Target map[string]string `json:"target"`
	// Values are a range result's values, null where the series has no point.
	Values []*float64 `json:"values,omitempty"`
	// Value is an instant or top result's value; null when it is not a number.
	Value *float64 `json:"value,omitempty"`
}

// Backend stores samples and answers queries.
type Backend interface {
	// WriteEndpoints are where collectors send samples, in order of
	// preference; how a collector uses several is a collector rendering
	// option (collector.WriteMode).
	WriteEndpoints() []Endpoint
	// Query answers q. A field the storage cannot fill answers with
	// Supported false, not an error.
	Query(ctx context.Context, q QueryRequest) (Result, error)
	// Support says whether the storage fills field, and why not.
	Support(field string) (ok bool, reason string)
	// Providers lists the collectors whose series fill field.
	Providers(field string) []string
	// SubTargets lists the values of a sub-target kind the storage holds for
	// a VM, such as its disks.
	SubTargets(ctx context.Context, t Target, kind string) ([]string, error)
	// Health reports the storage's own components and how they are linked,
	// as far as the storage tells.
	Health(ctx context.Context) (BackendHealth, error)
	// Deliveries reports, per VM, what the storage holds of its collector's
	// sending: the last sample of each collector and the collector's own
	// counts of points sent and failed per write address.
	Deliveries(ctx context.Context) ([]Delivery, error)
	Capabilities() BackendCaps
}

// SubKinds returns the sub-target kinds a value of a field with target kind
// carries, outermost first: none for a VM, ["gpu", "mig"] for a MIG instance,
// [kind] otherwise.
func SubKinds(kind string) []string {
	switch kind {
	case "", TargetVM:
		return nil
	case TargetMIG:
		return []string{TargetGPU, TargetMIG}
	default:
		return []string{kind}
	}
}

// Collectors a field's series can come from: the key a CollectorKind is named
// by and storage bindings name a source by.
const (
	// CollectorHostmetrics is the OpenTelemetry hostmetrics receiver.
	CollectorHostmetrics = "hostmetrics"
	// CollectorNvidiaSMI is the nvidia_gpu receiver built into the collector,
	// reading nvidia-smi (and, through it, NVML and the kernel log).
	CollectorNvidiaSMI = "nvidia_smi"
	// CollectorAMDSMI is the amd_gpu receiver built into the collector,
	// reading amd-smi.
	CollectorAMDSMI = "amd_smi"
)
