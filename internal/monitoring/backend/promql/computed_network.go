package promql

import "github.com/cloud-barista/ai-o11y/internal/monitoring"

func init() {
	fields := map[string]computedFn{}
	for field, metric := range map[string]string{
		"network.io":      "system_network_io_bytes_total",
		"network.packets": "system_network_packets_total",
		"network.errors":  "system_network_errors_total",
		"network.dropped": "system_network_dropped_total",
	} {
		for _, d := range []string{"transmit", "receive"} {
			fields[field+"."+d] = hm(pickRate(metric, "direction", d, monitoring.TargetInterface))
		}
	}
	register(fields)
}
