# Metric catalog

ai-o11y answers in terms of the fields of its metric catalog, not in the names
each collector writes. `GET /aio11y/metrics` lists the catalog and the views;
`GET /aio11y/targets/{targetId}/metrics` lists it for one target;
`GET /aio11y/metrics/{field}` answers one field.

## Two layers

The difference between storages is absorbed in two layers only.

| Layer | Where | What |
|---|---|---|
| 1. Common | `internal/monitoring/catalog/fields/*.yaml`, `monitoring.QueryRequest`, `monitoring.Result` | What the API answers, the same for every storage: field names, units, kinds, targets; the storage-neutral request; the common result model |
| 2. Storage | `internal/monitoring/backend/promql` (Thanos and VictoriaMetrics) | How a field is filled in this storage: `bindings.yaml` (a stored metric, a computed field, or unsupported with the reason), `computed_<area>.go`, zero fill (`fill.go`), the query built as a PromQL syntax tree (`query.go`), run in chunks of targets (`planner.go`) and turned into the common result (`result.go`) |

YAML holds definitions only; anything computed is Go. Go builds PromQL as
syntax trees with the Prometheus parser's node types, never as text (a test
fails on a PromQL-looking string in the package). A storage computes what its
query language can; only what it cannot would be computed in Go, inside that
storage's implementation.

## Fields

- **Names are ai-o11y's own** (`memory.used`, `disk.io.read`), area first.
  Values with a fixed set of choices (memory states, CPU modes, directions,
  process states) are part of the name, not labels. Each field's `source` and
  `description` say where it comes from and what it means.
- **Targets.** A value belongs to a VM, or to a sub-target of it: `disk`,
  `mount`, `interface`, `gpu`, `mig` (a MIG instance of a GPU) or `process`
  (a process name). Answers name what a series belongs to by those keys:
  `{"vm": "<entity id>", "disk": "sda"}`. Each storage maps a key to the label
  its series carry (`bindings.yaml`: `disk: device`). No other label is
  answered.
- **Units** are OpenTelemetry notation, checked against
  `fields.schema.json` at start and in `go test`; editors that read JSON
  Schema show the allowed values while you type. A share is unit `"1"`.
- **Unsupported.** A field this storage cannot answer stays in the catalog with
  `supported: false` and the reason; asked alone it answers 422 with that
  reason.
- **Zero fill.** Some collectors leave a series out when its value is zero,
  such as hostmetrics for a process state with no processes or paging on a host
  without swap. A field with `zeroFill` is answered as 0 for VMs that are
  otherwise reporting (they send CPU time).

## Views

`GET /metrics/{field}?view=` takes one of a fixed set of views, defined in
`internal/rest/views.go`; a screen picks a view, it does not build a query.

| View | What |
|---|---|
| `default` | One series per target, and per sub-target |
| `top`, `bottom` | The `n` (default 5) highest or lowest series |
| `vm-sum`, `vm-max` | Sub-targets added up, or the highest, per VM (fields with sub-targets only) |
| `fleet-avg`, `fleet-sum`, `fleet-max`, `fleet-min` | One value over every target asked for |

Targets are `targetId` (repeatable) or every target whose attributes match
`select.<attribute>` (such as `select.provider=aws`, `select.nsId=ns01`). With
`from`, `to` and `step` the answer is a graph; a sub-target is picked by its
kind (`disk=sda`). `GET /targets/{targetId}/subtargets?kind=disk` lists the
sub-targets the storage holds for a VM.

## Answers

```json
{
  "metric": "disk.io.read", "unit": "By/s", "shape": "range",
  "supported": true, "partial": false,
  "timestamps": [1733040000, 1733040060],
  "series": [
    { "target": { "vm": "vm-1", "disk": "sda" }, "values": [120, null] }
  ]
}
```

`shape` is `range` (a graph: one value per timestamp, `null` where a series
has no point), `instant` (`value` per series) or `top` (`value`, ranked).
`partial` is true when the storage answered with only some of its stores
(Thanos warnings, VictoriaMetrics `isPartial`).

## Collectors

Process fields come from the hostmetrics process scraper, which describes each process on its resource (`process.pid`, `process.executable.name`, ...). The collector sends them only for the busiest processes: its top process processor (`otelcol/processor/topprocessprocessor`) keeps, per collection, the 10 processes that used the most CPU time since the previous collection and the 10 with the most resident memory, and drops the rest. It copies `process.executable.name` and `process.pid` onto every data point it keeps, because Prometheus does not turn resource attributes into series labels (VictoriaMetrics does, and keeps one label per name); they are stored as `process_executable_name` and `process_pid`. The name is what the fields are split by; the pid keeps two processes of the same name apart, which would otherwise write the same series. The fields add up the processes of one name, so `process.cpu.utilization` and `process.memory.utilization` of `postgres` cover every `postgres` process among those sent. A process that is not among the busiest in a collection has no sample for it. hostmetrics divides `process.cpu.utilization` by the host's logical CPUs, as the semantic conventions do, and reports `process.memory.utilization` as a percentage under unit 1, which the field divides by 100; they are stored as `process_cpu_utilization_ratio` and `process_memory_utilization_ratio`.

GPU fields come from ai-o11y's NVIDIA GPU receiver (`otelcol/receiver/nvidiagpureceiver`), which reads `nvidia-smi` and writes each query field as `nvidia_smi.<field>` with nvidia-smi's unit, stored as `nvidia_smi_<field>_<unit>` (`nvidia_smi_utilization_gpu_percent`), and its AMD GPU receiver (`otelcol/receiver/amdgpureceiver`), which reads `amd-smi metric --json` and writes each value as `amd_smi.<path in the JSON>` with its unit, stored as `amd_smi_<path>_<unit>` (`amd_smi_usage_gfx_activity_percent`). Both put the GPU's `index`, `uuid` and `name` on every point. Within a VM, GPU fields are per GPU (target `gpu`, the GPU's UUID).

The NVIDIA GPU receiver also counts the XID errors the NVIDIA driver logs to the kernel log (`NVRM: Xid (PCI:0000:3b:00): 79, ...`), reading `/dev/kmsg`, as `nvidia_kmsg.xid.errors`, a monotonic sum stored as `nvidia_kmsg_xid_errors_total`: a cumulative count since boot with the XID number in `xid` and the GPU's `uuid`, found by matching the line's PCI address to `nvidia-smi`'s `pci.bus_id`. A line whose address `nvidia-smi` did not name keeps the address as written in `pci.bus_id` (stored as `pci_bus_id`) instead. The count goes as far back as the kernel's log buffer holds, and a collector that restarts counts the same lines again. `nvidia.xid.errors` adds up the XID numbers per GPU; a GPU with no XID has no series rather than 0.

With `gpm` on, which ai-o11y renders for every NVIDIA VM, the NVIDIA GPU receiver also runs its helper `aio11y-gpm` (`otelcol/cmd/aio11y-gpm`) each collection to read NVML GPM, which only Hopper and later GPUs have, and writes each GPM value as `nvml.<field>` in percent (`nvml.gpm.sm.utilization`, ...), stored as `nvml_<field>_percent` (`nvml_gpm_sm_utilization_percent`): one point per GPU with the GPU's `index`, `uuid` and `name`, and one per MIG instance that adds `mig` `"true"`, `gpu_instance_id` and, when NVML gives it, `mig.uuid` (stored as `mig_uuid`). Where the helper is not installed or the GPU has no GPM, these are left out and the rest is collected. `nvidia.mig.sm.utilization` is `nvml_gpm_sm_utilization_percent` of the MIG instance points divided by 100, split within a target by the GPU's `uuid` and `gpu_instance_id`; the `vm-sum` and `vm-max` views collapse the GPU instances. It has not been checked on a GPU that has GPM yet.

The AMD GPU receiver writes these, leaving out a value amd-smi gives as `N/A` or in another unit (amd-smi's `MB` is MiB):

| Metric | Unit | Stored as |
|---|---|---|
| `amd_smi.usage.gfx_activity`, `amd_smi.usage.umc_activity`, `amd_smi.usage.mm_activity` | % | `amd_smi_usage_<field>_percent` |
| `amd_smi.mem_usage.{total,used,free}_vram`, `amd_smi.mem_usage.{total,used,free}_visible_vram`, `amd_smi.mem_usage.{total,used,free}_gtt` | MiBy | `amd_smi_mem_usage_<field>_mebibytes` |
| `amd_smi.power.socket_power` | W | `amd_smi_power_socket_power_watts` |
| `amd_smi.power.gfx_voltage`, `amd_smi.power.soc_voltage`, `amd_smi.power.mem_voltage` | mV | `amd_smi_power_<field>_mV` |
| `amd_smi.energy.total_energy_consumption` | J | `amd_smi_energy_total_energy_consumption_joules` |
| `amd_smi.temperature.edge`, `amd_smi.temperature.hotspot`, `amd_smi.temperature.mem` | Cel | `amd_smi_temperature_<field>_celsius` |
| `amd_smi.clock.<domain>.clk`, one per clock domain (`gfx_0`, `mem_0`, `vclk_0`, ...) | MHz | `amd_smi_clock_<domain>_clk_MHz` |
| `amd_smi.pcie.width`, `amd_smi.pcie.replay_count` |  | `amd_smi_pcie_<field>` |
| `amd_smi.ecc.total_correctable_count`, `amd_smi.ecc.total_uncorrectable_count`, `amd_smi.ecc.total_deferred_count` |  | `amd_smi_ecc_<field>` |

The common GPU fields (`gpu.*`) are read from both receivers: each receiver's
expression is evaluated with its window and the two are joined with PromQL `or`
before VMs are combined, so they answer the GPUs of both vendors together, also
on a VM with one of each. amd-smi reports no encoder or decoder share of its
own, so `gpu.utilization.encoder` and `.decoder` answer NVIDIA GPUs only.

What each VM's collector sends is the collector's own fixed list
(`internal/monitoring/collector/hostmetrics.go`, `Scrapers`); a test checks
every stored metric the bindings read is sent.

## Field list

| Field | Unit | Kind | Target | Source | Prometheus family |
|---|---|---|---|---|---|
| `cpu.utilization` | 1 | rate | vm | hostmetrics system.cpu.time: 1 - idle / all states | computed |
| `cpu.utilization.user` | 1 | rate | vm | hostmetrics system.cpu.time: state=user / all states | computed |
| `cpu.utilization.system` | 1 | rate | vm | hostmetrics system.cpu.time: state=system / all states | computed |
| `cpu.utilization.nice` | 1 | rate | vm | hostmetrics system.cpu.time: state=nice / all states | computed |
| `cpu.utilization.idle` | 1 | rate | vm | hostmetrics system.cpu.time: state=idle / all states | computed |
| `cpu.utilization.iowait` | 1 | rate | vm | hostmetrics system.cpu.time: state=wait / all states | computed |
| `cpu.utilization.interrupt` | 1 | rate | vm | hostmetrics system.cpu.time: state=interrupt / all states | computed |
| `cpu.utilization.steal` | 1 | rate | vm | hostmetrics system.cpu.time: state=steal / all states | computed |
| `cpu.utilization.softirq` | 1 | rate | vm | hostmetrics system.cpu.time: state=softirq / all states | computed |
| `cpu.logical.count` | {cpu} | gauge | vm | hostmetrics system.cpu.logical.count | computed |
| `cpu.physical.count` | {cpu} | gauge | vm | hostmetrics system.cpu.physical.count | computed |
| `disk.io` | By/s | rate | disk | hostmetrics system.disk.io, all directions | stored `system_disk_io_bytes_total` |
| `disk.io.read` | By/s | rate | disk | hostmetrics system.disk.io direction=read | computed |
| `disk.io.write` | By/s | rate | disk | hostmetrics system.disk.io direction=write | computed |
| `disk.operations` | {operation}/s | rate | disk | hostmetrics system.disk.operations, all directions | stored `system_disk_operations_total` |
| `disk.operations.read` | {operation}/s | rate | disk | hostmetrics system.disk.operations direction=read | computed |
| `disk.operations.write` | {operation}/s | rate | disk | hostmetrics system.disk.operations direction=write | computed |
| `disk.operation_time` | s/s | rate | disk | hostmetrics system.disk.operation_time, all directions | stored `system_disk_operation_time_seconds_total` |
| `disk.operation_time.read` | s/s | rate | disk | hostmetrics system.disk.operation_time direction=read | computed |
| `disk.operation_time.write` | s/s | rate | disk | hostmetrics system.disk.operation_time direction=write | computed |
| `disk.merged` | {operation}/s | rate | disk | hostmetrics system.disk.merged, all directions | stored `system_disk_merged_total` |
| `disk.merged.read` | {operation}/s | rate | disk | hostmetrics system.disk.merged direction=read | computed |
| `disk.merged.write` | {operation}/s | rate | disk | hostmetrics system.disk.merged direction=write | computed |
| `disk.io_time` | s/s | rate | disk | hostmetrics system.disk.io_time | stored `system_disk_io_time_seconds_total` |
| `disk.pending_operations` | {operation} | gauge | disk | hostmetrics system.disk.pending_operations | stored `system_disk_pending_operations` |
| `filesystem.used` | By | gauge | mount | hostmetrics system.filesystem.usage state=used | computed |
| `filesystem.free` | By | gauge | mount | hostmetrics system.filesystem.usage state=free | computed |
| `filesystem.reserved` | By | gauge | mount | hostmetrics system.filesystem.usage state=reserved | computed |
| `filesystem.limit` | By | gauge | mount | hostmetrics system.filesystem.usage, all states | stored `system_filesystem_usage_bytes` |
| `filesystem.utilization` | 1 | gauge | mount | hostmetrics system.filesystem.usage: state=used / all states | computed |
| `filesystem.utilization.free` | 1 | gauge | mount | hostmetrics system.filesystem.usage: state=free / all states | computed |
| `filesystem.utilization.reserved` | 1 | gauge | mount | hostmetrics system.filesystem.usage: state=reserved / all states | computed |
| `filesystem.inodes.used` | {inode} | gauge (Linux) | mount | hostmetrics system.filesystem.inodes.usage state=used | computed |
| `filesystem.inodes.free` | {inode} | gauge (Linux) | mount | hostmetrics system.filesystem.inodes.usage state=free | computed |
| `gpu.utilization` | 1 | gauge | gpu | nvidia-smi utilization.gpu, amd-smi usage.gfx_activity, percent / 100 | computed |
| `gpu.utilization.encoder` | 1 | gauge | gpu | nvidia-smi utilization.encoder, percent / 100 | computed |
| `gpu.utilization.decoder` | 1 | gauge | gpu | nvidia-smi utilization.decoder, percent / 100 | computed |
| `gpu.memory.used` | By | gauge | gpu | nvidia-smi memory.used, amd-smi mem_usage.used_vram, MiB to bytes | computed |
| `gpu.memory.limit` | By | gauge | gpu | nvidia-smi memory.total, amd-smi mem_usage.total_vram, MiB to bytes | computed |
| `gpu.memory.utilization` | 1 | gauge | gpu | nvidia-smi memory.used / memory.total, amd-smi mem_usage.used_vram / total_vram | computed |
| `gpu.power` | W | gauge | gpu | nvidia-smi power.draw, amd-smi power.socket_power | computed |
| `nvidia.utilization.memory` | % | gauge | gpu | nvidia-smi utilization.memory | computed |
| `nvidia.temperature.gpu` | Cel | gauge | gpu | nvidia-smi temperature.gpu | computed |
| `nvidia.temperature.memory` | Cel | gauge | gpu | nvidia-smi temperature.memory | computed |
| `nvidia.fan.speed` | % | gauge | gpu | nvidia-smi fan.speed | computed |
| `nvidia.clocks.sm` | MHz | gauge | gpu | nvidia-smi clocks.sm | computed |
| `nvidia.clocks.mem` | MHz | gauge | gpu | nvidia-smi clocks.mem | computed |
| `nvidia.pstate` |   | gauge | gpu | nvidia-smi pstate | computed |
| `nvidia.clocks_event_reasons.active` |   | gauge | gpu | nvidia-smi clocks_event_reasons.active | computed |
| `nvidia.ecc.errors.corrected.volatile.total` | {error} | gauge | gpu | nvidia-smi ecc.errors.corrected.volatile.total | computed |
| `nvidia.ecc.errors.uncorrected.volatile.total` | {error} | gauge | gpu | nvidia-smi ecc.errors.uncorrected.volatile.total | computed |
| `nvidia.ecc.errors.corrected.aggregate.total` | {error} | gauge | gpu | nvidia-smi ecc.errors.corrected.aggregate.total | computed |
| `nvidia.ecc.errors.uncorrected.aggregate.total` | {error} | gauge | gpu | nvidia-smi ecc.errors.uncorrected.aggregate.total | computed |
| `nvidia.retired_pages.double_bit.count` | {page} | gauge | gpu | nvidia-smi retired_pages.double_bit.count | computed |
| `nvidia.retired_pages.pending` |   | gauge | gpu | nvidia-smi retired_pages.pending | computed |
| `nvidia.remapped_rows.correctable` | {row} | gauge | gpu | nvidia-smi remapped_rows.correctable | computed |
| `nvidia.remapped_rows.uncorrectable` | {row} | gauge | gpu | nvidia-smi remapped_rows.uncorrectable | computed |
| `nvidia.remapped_rows.pending` |   | gauge | gpu | nvidia-smi remapped_rows.pending | computed |
| `nvidia.remapped_rows.failure` |   | gauge | gpu | nvidia-smi remapped_rows.failure | computed |
| `amd.usage.umc_activity` | % | gauge | gpu | amd-smi usage.umc_activity | computed |
| `amd.usage.mm_activity` | % | gauge | gpu | amd-smi usage.mm_activity | computed |
| `amd.temperature.edge` | Cel | gauge | gpu | amd-smi temperature.edge | computed |
| `amd.temperature.hotspot` | Cel | gauge | gpu | amd-smi temperature.hotspot | computed |
| `amd.temperature.mem` | Cel | gauge | gpu | amd-smi temperature.mem | computed |
| `amd.clock.gfx_0.clk` | MHz | gauge | gpu | amd-smi clock.gfx_0.clk | computed |
| `amd.clock.mem_0.clk` | MHz | gauge | gpu | amd-smi clock.mem_0.clk | computed |
| `amd.mem_usage.used_gtt` | MiBy | gauge | gpu | amd-smi mem_usage.used_gtt | computed |
| `amd.mem_usage.total_gtt` | MiBy | gauge | gpu | amd-smi mem_usage.total_gtt | computed |
| `amd.energy.total_energy_consumption` | J | gauge | gpu | amd-smi energy.total_energy_consumption | computed |
| `amd.pcie.replay_count` |   | gauge | gpu | amd-smi pcie.replay_count | computed |
| `amd.ecc.total_correctable_count` | {error} | gauge | gpu | amd-smi ecc.total_correctable_count | computed |
| `amd.ecc.total_uncorrectable_count` | {error} | gauge | gpu | amd-smi ecc.total_uncorrectable_count | computed |
| `amd.ecc.total_deferred_count` | {error} | gauge | gpu | amd-smi ecc.total_deferred_count | computed |
| `nvidia.xid.errors` | {error} | gauge | gpu | nvidia_gpu receiver nvidia_kmsg.xid_errors (from /dev/kmsg) | computed |
| `nvidia.mig.sm.utilization` | 1 | gauge | mig | nvidia_gpu receiver nvml.gpm_sm_utilization, mig instances, percent / 100 | computed |
| `memory.used` | By | gauge | vm | hostmetrics system.memory.usage state=used | computed |
| `memory.free` | By | gauge | vm | hostmetrics system.memory.usage state=free | computed |
| `memory.buffers` | By | gauge | vm | hostmetrics system.memory.usage state=buffered | computed |
| `memory.cached` | By | gauge | vm | hostmetrics system.memory.usage state=cached | computed |
| `memory.inactive` | By | gauge | vm | hostmetrics system.memory.usage state=inactive | computed |
| `memory.slab_reclaimable` | By | gauge | vm | hostmetrics system.memory.usage state=slab_reclaimable | computed |
| `memory.slab_unreclaimable` | By | gauge | vm | hostmetrics system.memory.usage state=slab_unreclaimable | computed |
| `memory.limit` | By | gauge | vm | hostmetrics system.memory.limit | stored `system_memory_limit_bytes` |
| `memory.utilization` | 1 | gauge | vm | hostmetrics system.memory.utilization state=used | computed |
| `memory.utilization.free` | 1 | gauge | vm | hostmetrics system.memory.utilization state=free | computed |
| `memory.utilization.buffers` | 1 | gauge | vm | hostmetrics system.memory.utilization state=buffered | computed |
| `memory.utilization.cached` | 1 | gauge | vm | hostmetrics system.memory.utilization state=cached | computed |
| `memory.utilization.inactive` | 1 | gauge | vm | hostmetrics system.memory.utilization state=inactive | computed |
| `memory.utilization.slab_reclaimable` | 1 | gauge | vm | hostmetrics system.memory.utilization state=slab_reclaimable | computed |
| `memory.utilization.slab_unreclaimable` | 1 | gauge | vm | hostmetrics system.memory.utilization state=slab_unreclaimable | computed |
| `memory.linux.available` | By | gauge (Linux) | vm | hostmetrics system.linux.memory.available | stored `system_linux_memory_available_bytes` |
| `memory.linux.shared` | By | gauge (Linux) | vm | hostmetrics system.memory.linux.shared | stored `system_memory_linux_shared_bytes` |
| `network.io` | By/s | rate | interface | hostmetrics system.network.io, all directions | stored `system_network_io_bytes_total` |
| `network.io.transmit` | By/s | rate | interface | hostmetrics system.network.io direction=transmit | computed |
| `network.io.receive` | By/s | rate | interface | hostmetrics system.network.io direction=receive | computed |
| `network.packets` | {packet}/s | rate | interface | hostmetrics system.network.packets, all directions | stored `system_network_packets_total` |
| `network.packets.transmit` | {packet}/s | rate | interface | hostmetrics system.network.packets direction=transmit | computed |
| `network.packets.receive` | {packet}/s | rate | interface | hostmetrics system.network.packets direction=receive | computed |
| `network.errors` | {error}/s | rate | interface | hostmetrics system.network.errors, all directions | stored `system_network_errors_total` |
| `network.errors.transmit` | {error}/s | rate | interface | hostmetrics system.network.errors direction=transmit | computed |
| `network.errors.receive` | {error}/s | rate | interface | hostmetrics system.network.errors direction=receive | computed |
| `network.dropped` | {packet}/s | rate | interface | hostmetrics system.network.dropped, all directions | stored `system_network_dropped_total` |
| `network.dropped.transmit` | {packet}/s | rate | interface | hostmetrics system.network.dropped direction=transmit | computed |
| `network.dropped.receive` | {packet}/s | rate | interface | hostmetrics system.network.dropped direction=receive | computed |
| `paging.used` | By | gauge (zero fill) | vm | hostmetrics system.paging.usage state=used | computed |
| `paging.free` | By | gauge (zero fill) | vm | hostmetrics system.paging.usage state=free | computed |
| `paging.cached` | By | gauge (zero fill) | vm | hostmetrics system.paging.usage state=cached | computed |
| `paging.utilization` | 1 | gauge (zero fill) | vm | hostmetrics system.paging.usage: state=used / all states | computed |
| `paging.utilization.free` | 1 | gauge (zero fill) | vm | hostmetrics system.paging.usage: state=free / all states | computed |
| `paging.utilization.cached` | 1 | gauge (zero fill) | vm | hostmetrics system.paging.usage: state=cached / all states | computed |
| `paging.faults` | {fault}/s | rate | vm | hostmetrics system.paging.faults | no: hostmetrics reports Linux page faults multiplied by 4096 (gopsutil), not a count of faults |
| `paging.operations` | {operation}/s | rate | vm | hostmetrics system.paging.operations | no: hostmetrics reports the bytes swapped as its major paging operations on Linux, not a count of operations |
| `process.count` | {process} | gauge (zero fill, Linux) | vm | hostmetrics system.processes.count, all statuses | stored `system_processes_count` |
| `process.count.running` | {process} | gauge (zero fill, Linux) | vm | hostmetrics system.processes.count status=running | computed |
| `process.count.sleeping` | {process} | gauge (zero fill, Linux) | vm | hostmetrics system.processes.count status=sleeping | computed |
| `process.count.stopped` | {process} | gauge (zero fill, Linux) | vm | hostmetrics system.processes.count status=stopped | computed |
| `process.count.defunct` | {process} | gauge (zero fill, Linux) | vm | hostmetrics system.processes.count status=zombies | computed |
| `process.count.blocked` | {process} | gauge (zero fill, Linux) | vm | hostmetrics system.processes.count status=blocked | computed |
| `process.count.idle` | {process} | gauge (zero fill, Linux) | vm | hostmetrics system.processes.count status=idle | computed |
| `process.cpu.utilization` | 1 | gauge | process | hostmetrics process.cpu.utilization, summed by process.executable.name | stored `process_cpu_utilization_ratio` |
| `process.memory.utilization` | 1 | gauge | process | hostmetrics process.memory.utilization (a percentage) / 100, summed by process.executable.name | computed |
| `system.uptime` | s | gauge | vm | hostmetrics system.uptime | computed |
| `system.load_average.1m` | {thread} | gauge (Linux) | vm | hostmetrics system.cpu.load_average.1m | computed |
| `system.load_average.5m` | {thread} | gauge (Linux) | vm | hostmetrics system.cpu.load_average.5m | computed |
| `system.load_average.15m` | {thread} | gauge (Linux) | vm | hostmetrics system.cpu.load_average.15m | computed |

## Known limits

- The meaning of a field follows OpenTelemetry where it comes from it. Where it
  differs from the fields shown by existing screens (for example, CPU user time
  with or without guest time), the difference is not reconciled yet.
- The NVIDIA GPU receiver reads `nvidia-smi`, and NVML only for GPM through
  `aio11y-gpm`: MIG SM utilization needs a Hopper or later GPU and that
  helper installed, and has not been checked on such a GPU yet. XID errors are
  counted from the kernel log, so XIDs the kernel's log buffer no longer holds
  are not counted. GPUs of vendors other than NVIDIA and AMD are not read.
- The list of sub-targets is read from the stored series, so a disk with no
  data yet is not listed.
- Fields whose value only the existing screens compute, such as average I/O
  wait per operation, are not in the catalog yet.
