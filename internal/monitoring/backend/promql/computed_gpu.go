package promql

import (
	"strings"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// GPU receivers write <receiver>.<field> with the unit of the field, which
// the storage appends: nvidia-smi utilization.gpu [%] is stored as
// nvidia_smi_utilization_gpu_percent.

var nvidiaUnits = []struct{ prefix, suffix string }{
	{"utilization.", "percent"},
	{"fan.speed", "percent"},
	{"memory.", "mebibytes"},
	{"power.", "watts"},
	{"temperature.", "celsius"},
	{"clocks.", "MHz"},
}

var amdUnits = []struct{ prefix, suffix string }{
	{"usage.", "percent"},
	{"mem_usage.", "mebibytes"},
	{"power.socket_power", "watts"},
	{"energy.", "joules"},
	{"temperature.", "celsius"},
	{"clock.", "MHz"},
}

func stored(receiver, field string, units []struct{ prefix, suffix string }) string {
	name := receiver + "_" + strings.ReplaceAll(field, ".", "_")
	for _, u := range units {
		if strings.HasPrefix(field, u.prefix) {
			return name + "_" + u.suffix
		}
	}
	return name
}

func nvidiaSMI(field string) string { return stored("nvidia_smi", field, nvidiaUnits) }
func amdSMI(field string) string    { return stored("amd_smi", field, amdUnits) }

// perGPU is a receiver's series per GPU.
func perGPU(lbl labelOf, metric string) parser.Expr {
	return maxBy(sel(metric), keep(lbl, monitoring.TargetGPU)...)
}

func init() {
	fields := map[string]computedFn{
		"gpu.utilization": gpus(
			func(l labelOf) parser.Expr { return percent(perGPU(l, nvidiaSMI("utilization.gpu"))) },
			func(l labelOf) parser.Expr { return percent(perGPU(l, amdSMI("usage.gfx_activity"))) }),
		"gpu.utilization.encoder": smi(func(l labelOf) parser.Expr { return percent(perGPU(l, nvidiaSMI("utilization.encoder"))) }),
		"gpu.utilization.decoder": smi(func(l labelOf) parser.Expr { return percent(perGPU(l, nvidiaSMI("utilization.decoder"))) }),
		"gpu.memory.used": gpus(
			func(l labelOf) parser.Expr { return mib(perGPU(l, nvidiaSMI("memory.used"))) },
			func(l labelOf) parser.Expr { return mib(perGPU(l, amdSMI("mem_usage.used_vram"))) }),
		"gpu.memory.limit": gpus(
			func(l labelOf) parser.Expr { return mib(perGPU(l, nvidiaSMI("memory.total"))) },
			func(l labelOf) parser.Expr { return mib(perGPU(l, amdSMI("mem_usage.total_vram"))) }),
		"gpu.memory.utilization": gpus(
			func(l labelOf) parser.Expr {
				return div(perGPU(l, nvidiaSMI("memory.used")), perGPU(l, nvidiaSMI("memory.total")))
			},
			func(l labelOf) parser.Expr {
				return div(perGPU(l, amdSMI("mem_usage.used_vram")), perGPU(l, amdSMI("mem_usage.total_vram")))
			}),
		"gpu.power": gpus(
			func(l labelOf) parser.Expr { return perGPU(l, nvidiaSMI("power.draw")) },
			func(l labelOf) parser.Expr { return perGPU(l, amdSMI("power.socket_power")) }),
		// XID errors the receiver counts from the kernel log, per GPU and XID
		// number since boot, added up over the XID numbers.
		"nvidia.xid.errors": smi(func(l labelOf) parser.Expr {
			return sumBy(sel("nvidia_kmsg_xid_errors_total"), keep(l, monitoring.TargetGPU)...)
		}),
		// SM utilization per MIG instance (NVML GPM); the labels of the parent
		// GPU and of the MIG instance keep the instances apart.
		"nvidia.mig.sm.utilization": smi(func(l labelOf) parser.Expr {
			return percent(maxBy(sel("nvml_gpm_sm_utilization_percent", eq("mig", "true")), keep(l, monitoring.TargetGPU, monitoring.TargetMIG)...))
		}),
	}
	for _, f := range []string{
		"utilization.memory", "temperature.gpu", "temperature.memory", "fan.speed", "clocks.sm", "clocks.mem",
		"pstate", "clocks_event_reasons.active",
		"ecc.errors.corrected.volatile.total", "ecc.errors.uncorrected.volatile.total",
		"ecc.errors.corrected.aggregate.total", "ecc.errors.uncorrected.aggregate.total",
		"retired_pages.double_bit.count", "retired_pages.pending",
		"remapped_rows.correctable", "remapped_rows.uncorrectable", "remapped_rows.pending", "remapped_rows.failure",
	} {
		metric := nvidiaSMI(f)
		fields["nvidia."+f] = smi(func(l labelOf) parser.Expr { return perGPU(l, metric) })
	}
	for _, f := range []string{
		"usage.umc_activity", "usage.mm_activity", "temperature.edge", "temperature.hotspot", "temperature.mem",
		"clock.gfx_0.clk", "clock.mem_0.clk", "mem_usage.used_gtt", "mem_usage.total_gtt",
		"energy.total_energy_consumption", "pcie.replay_count",
		"ecc.total_correctable_count", "ecc.total_uncorrectable_count", "ecc.total_deferred_count",
	} {
		metric := amdSMI(f)
		fields["amd."+f] = amd(func(l labelOf) parser.Expr { return perGPU(l, metric) })
	}
	register(fields)
}
