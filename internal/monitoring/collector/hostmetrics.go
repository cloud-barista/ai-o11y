// Package collector holds the CollectorKind providers of the agent path and
// the renderer that merges their fragments into one collector configuration.
package collector

import (
	"context"
	"errors"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// DefaultInterval matches the collection interval of the current host
// monitoring.
const DefaultInterval = 30 * time.Second

// ErrHealthUnsupported is returned by Health until collectors report their
// own state back to ai-o11y.
var ErrHealthUnsupported = errors.New("collector health is not reported yet")

// HostmetricsReceiver is the receiver id the hostmetrics kind renders. The
// collector release in use renamed "hostmetrics" to "host_metrics".
const HostmetricsReceiver = "host_metrics"

// TopProcessProcessor is the processor id of ai-o11y's top process processor
// (otelcol/processor/topprocessprocessor). It keeps the per-process metrics of
// the TopProcesses processes using the most CPU and of the TopProcesses using
// the most memory, and copies process.executable.name and process.pid onto
// their data points so every backend labels the series with them.
const TopProcessProcessor = "top_process"

// TopProcesses is how many processes each of CPU and memory keeps.
const TopProcesses = 10

// processScraperMutes are the process scraper's errors for processes it
// cannot read, such as one that exits during the scrape or, without root,
// another user's. They are expected on every scrape and would fill the log.
var processScraperMutes = []string{
	"mute_process_name_error",
	"mute_process_exe_error",
	"mute_process_io_error",
	"mute_process_user_error",
	"mute_process_cgroup_error",
}

// Scrapers are the hostmetrics scrapers rendered for every VM, each with the
// metrics it emits only when asked (off by default in the receiver) that the
// metric catalog reads. The list is the collector's own; the storage bindings'
// test checks every stored metric they read is emitted by one of these.
var Scrapers = map[string][]string{
	"cpu":        {"system.cpu.physical.count"},
	"disk":       nil,
	"filesystem": nil,
	"load":       nil,
	"memory":     {"system.linux.memory.available", "system.memory.limit", "system.memory.linux.shared", "system.memory.utilization"},
	"network":    nil,
	"paging":     nil,
	"process":    {"process.cpu.utilization", "process.memory.utilization"},
	"processes":  nil,
	"system":     nil,
}

// Hostmetrics renders the hostmetrics receiver for a VM: the Scrapers, with
// their optional metrics turned on.
type Hostmetrics struct {
	Interval time.Duration
}

var _ monitoring.CollectorKind = Hostmetrics{}

// Path implements monitoring.CollectorKind.
func (Hostmetrics) Path() monitoring.Path { return monitoring.PathAgent }

// Name implements monitoring.CollectorKind.
func (Hostmetrics) Name() string { return monitoring.CollectorHostmetrics }

// AppliesTo implements monitoring.CollectorKind: every VM runs hostmetrics.
func (Hostmetrics) AppliesTo(t monitoring.Target) bool { return t.Kind == "vm" }

// Render implements monitoring.CollectorKind: the Scrapers, with their
// optional metrics turned on. The process scraper's per-process read errors
// are muted and the top process processor (TopProcessProcessor) is rendered,
// so only the busiest processes are sent.
func (h Hostmetrics) Render(monitoring.Target) (monitoring.ConfigFragment, error) {
	interval := h.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	scrapers := map[string]map[string]any{}
	for name, enable := range Scrapers {
		cfg := map[string]any{}
		if len(enable) > 0 {
			metrics := map[string]any{}
			for _, m := range enable {
				metrics[m] = map[string]any{"enabled": true}
			}
			cfg["metrics"] = metrics
		}
		scrapers[name] = cfg
	}

	var processors map[string]any
	if process, ok := scrapers["process"]; ok {
		for _, mute := range processScraperMutes {
			process[mute] = true
		}
		processors = map[string]any{TopProcessProcessor: map[string]any{
			"top_n": TopProcesses,
			"by":    []string{"cpu", "memory"},
		}}
	}

	scraperCfg := make(map[string]any, len(scrapers))
	for name, cfg := range scrapers {
		scraperCfg[name] = cfg
	}
	return monitoring.ConfigFragment{
		Receivers: map[string]any{
			HostmetricsReceiver: map[string]any{
				"collection_interval": interval.String(),
				"scrapers":            scraperCfg,
			},
		},
		Processors: processors,
	}, nil
}

// Health implements monitoring.CollectorKind.
func (Hostmetrics) Health(context.Context, monitoring.Target) (monitoring.CollectorHealth, error) {
	return monitoring.CollectorHealth{}, ErrHealthUnsupported
}
