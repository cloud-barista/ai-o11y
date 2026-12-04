package promql

import (
	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// perVM is the highest series of a metric per VM: one series per VM, kept as
// it is.
func perVM(metric string) build {
	return func(labelOf) parser.Expr { return maxBy(sel(metric), entity) }
}

func init() {
	const procs = "system_processes_count"
	register(map[string]computedFn{
		"system.uptime":           hm(perVM("system_uptime_seconds")),
		"system.load_average.1m":  hm(perVM("system_cpu_load_average_1m")),
		"system.load_average.5m":  hm(perVM("system_cpu_load_average_5m")),
		"system.load_average.15m": hm(perVM("system_cpu_load_average_15m")),

		"process.count.running":  hm(pick(procs, "status", "running")),
		"process.count.sleeping": hm(pick(procs, "status", "sleeping")),
		"process.count.stopped":  hm(pick(procs, "status", "stopped")),
		"process.count.defunct":  hm(pick(procs, "status", "zombies")), // hostmetrics: zombies
		"process.count.blocked":  hm(pick(procs, "status", "blocked")),
		"process.count.idle":     hm(pick(procs, "status", "idle")),
		// hostmetrics reports a percentage (gopsutil MemoryPercent) under unit 1.
		"process.memory.utilization": hm(func(lbl labelOf) parser.Expr {
			return percent(sumBy(sel("process_memory_utilization_ratio"), keep(lbl, monitoring.TargetProcess)...))
		}),
	})
}
