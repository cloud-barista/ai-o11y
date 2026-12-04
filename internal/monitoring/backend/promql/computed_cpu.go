package promql

import "github.com/prometheus/prometheus/promql/parser"

const cpuTime = "system_cpu_time_seconds_total"

// cpuIn is the CPU time per second in one hostmetrics state, all CPUs of a VM
// together.
func cpuIn(state string) parser.Expr {
	return sumBy(rate(sel(cpuTime, eq("state", state))), entity)
}

// cpuAll is the CPU time per second in every state, all CPUs together.
func cpuAll() parser.Expr { return sumBy(rate(sel(cpuTime)), entity) }

// cpuShare is the share of CPU time in one state.
func cpuShare(state string) build {
	return func(labelOf) parser.Expr { return div(cpuIn(state), cpuAll()) }
}

func init() {
	register(map[string]computedFn{
		// 1 - idle / all: the share of CPU time not idle.
		"cpu.utilization": hm(func(labelOf) parser.Expr {
			return sub(num(1), paren(div(cpuIn("idle"), cpuAll())))
		}),
		"cpu.utilization.user":      hm(cpuShare("user")),
		"cpu.utilization.system":    hm(cpuShare("system")),
		"cpu.utilization.nice":      hm(cpuShare("nice")),
		"cpu.utilization.idle":      hm(cpuShare("idle")),
		"cpu.utilization.iowait":    hm(cpuShare("wait")), // hostmetrics calls iowait "wait"
		"cpu.utilization.interrupt": hm(cpuShare("interrupt")),
		"cpu.utilization.steal":     hm(cpuShare("steal")),
		"cpu.utilization.softirq":   hm(cpuShare("softirq")),
		"cpu.logical.count":         hm(func(labelOf) parser.Expr { return maxBy(sel("system_cpu_logical_count"), entity) }),
		"cpu.physical.count":        hm(func(labelOf) parser.Expr { return maxBy(sel("system_cpu_physical_count"), entity) }),
	})
}
