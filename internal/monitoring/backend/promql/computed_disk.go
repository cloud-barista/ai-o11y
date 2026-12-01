package promql

func init() {
	const dev = "device"
	fields := map[string]computedFn{}
	for field, metric := range map[string]string{
		"disk.io":             "system_disk_io_bytes_total",
		"disk.operations":     "system_disk_operations_total",
		"disk.operation_time": "system_disk_operation_time_seconds_total",
		"disk.merged":         "system_disk_merged_total",
	} {
		for _, d := range []string{"read", "write"} {
			fields[field+"."+d] = hm(pickRate(metric, "direction", d, dev))
		}
	}
	const usage, mnt = "system_filesystem_usage_bytes", "mountpoint"
	for _, s := range []string{"used", "free", "reserved"} {
		fields["filesystem."+s] = hm(pick(usage, "state", s, mnt))
	}
	fields["filesystem.utilization"] = hm(share(usage, "state", "used", mnt))
	fields["filesystem.utilization.free"] = hm(share(usage, "state", "free", mnt))
	fields["filesystem.utilization.reserved"] = hm(share(usage, "state", "reserved", mnt))
	fields["filesystem.inodes.used"] = hm(pick("system_filesystem_inodes_usage", "state", "used", mnt))
	fields["filesystem.inodes.free"] = hm(pick("system_filesystem_inodes_usage", "state", "free", mnt))
	register(fields)
}
