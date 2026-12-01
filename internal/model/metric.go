package model

// MetricInfo is one field of the metric catalog. Names are ai-o11y's own;
// source says which collector metric a value comes from.
type MetricInfo struct {
	Name string `json:"name" example:"memory.used"`
	Area string `json:"area" example:"memory"`
	// Unit is the OpenTelemetry unit notation, such as By or 1 (a share).
	Unit string `json:"unit" example:"By"`
	Kind string `json:"kind" enums:"gauge,rate,info" example:"gauge"`
	// Target is what one value belongs to: vm, or a sub-target of it (disk,
	// mount, interface, gpu, mig, process).
	Target      string   `json:"target" example:"vm"`
	ZeroFill    bool     `json:"zeroFill" example:"false"`
	Requires    []string `json:"requires,omitempty"`
	Description string   `json:"description" example:"Memory in the used state."`
	Source      string   `json:"source" example:"hostmetrics system.memory.usage state=used"`
	// Supported is false when the configured storage cannot answer the field;
	// Reason says why.
	Supported bool   `json:"supported" example:"true"`
	Reason    string `json:"reason,omitempty" example:""`
}

// MetricListResp is the catalog listing body, with the views every field can
// be asked for.
type MetricListResp struct {
	Metrics []MetricInfo `json:"metrics"`
	Views   []ViewInfo   `json:"views"`
}

// ViewInfo is a fixed way to ask for a field (GET /metrics/{field}?view=).
type ViewInfo struct {
	Name        string `json:"name" example:"vm-sum"`
	Description string `json:"description" example:"Sub-targets added up per VM, such as every disk of a VM"`
	// SubTargetsOnly views apply only to a field with a sub-target.
	SubTargetsOnly bool `json:"subTargetsOnly" example:"true"`
}

// TargetMetricInfo is a catalog field as it stands for one target.
type TargetMetricInfo struct {
	Name   string `json:"name" example:"memory.used"`
	Area   string `json:"area" example:"memory"`
	Unit   string `json:"unit" example:"By"`
	Target string `json:"target" example:"vm"`
	// Supported is whether the target has the field; Reason says why not.
	Supported bool   `json:"supported" example:"true"`
	Reason    string `json:"reason,omitempty" example:""`
}

// TargetMetricListResp lists the catalog for one target.
type TargetMetricListResp struct {
	TargetID string             `json:"targetId" example:"d44ikdomt0tac4ejrmmg"`
	Metrics  []TargetMetricInfo `json:"metrics"`
}

// SubTargetListResp lists a target's sub-targets of one kind, such as its
// disks, as the storage holds them.
type SubTargetListResp struct {
	TargetID string   `json:"targetId" example:"d44ikdomt0tac4ejrmmg"`
	Kind     string   `json:"kind" example:"disk"`
	Values   []string `json:"values"`
}
