package promql

import "github.com/cloud-barista/ai-o11y/internal/monitoring"

func init() {
	fields := map[string]computedFn{}
	for field, metric := range map[string]string{
		"disk.io":             "system_disk_io_bytes_total",
		"disk.operations":     "system_disk_operations_total",
		"disk.operation_time": "system_disk_operation_time_seconds_total",
		"disk.merged":         "system_disk_merged_total",
	} {
		for _, d := range []string{"read", "write"} {
			fields[field+"."+d] = hm(pickRate(metric, "direction", d, monitoring.TargetDisk))
		}
	}
	const usage = "system_filesystem_usage_bytes"
	for _, s := range []string{"used", "free", "reserved"} {
		fields["filesystem."+s] = hm(pick(usage, "state", s, monitoring.TargetMount))
	}
	fields["filesystem.utilization"] = hm(share(usage, "state", "used", monitoring.TargetMount))
	fields["filesystem.utilization.free"] = hm(share(usage, "state", "free", monitoring.TargetMount))
	fields["filesystem.utilization.reserved"] = hm(share(usage, "state", "reserved", monitoring.TargetMount))
	fields["filesystem.inodes.used"] = hm(pick("system_filesystem_inodes_usage", "state", "used", monitoring.TargetMount))
	fields["filesystem.inodes.free"] = hm(pick("system_filesystem_inodes_usage", "state", "free", monitoring.TargetMount))
	register(fields)
}
