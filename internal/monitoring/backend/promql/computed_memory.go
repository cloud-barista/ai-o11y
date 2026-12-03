package promql

const (
	memUsage = "system_memory_usage_bytes"
	memShare = "system_memory_utilization_ratio"
	swap     = "system_paging_usage_bytes"
)

func init() {
	register(map[string]computedFn{
		"memory.used":               hm(pick(memUsage, "state", "used")),
		"memory.free":               hm(pick(memUsage, "state", "free")),
		"memory.buffers":            hm(pick(memUsage, "state", "buffered")), // hostmetrics: buffered
		"memory.cached":             hm(pick(memUsage, "state", "cached")),
		"memory.inactive":           hm(pick(memUsage, "state", "inactive")),
		"memory.slab_reclaimable":   hm(pick(memUsage, "state", "slab_reclaimable")),
		"memory.slab_unreclaimable": hm(pick(memUsage, "state", "slab_unreclaimable")),
		// hostmetrics sends the shares itself (system.memory.utilization).
		"memory.utilization":                    hm(pick(memShare, "state", "used")),
		"memory.utilization.free":               hm(pick(memShare, "state", "free")),
		"memory.utilization.buffers":            hm(pick(memShare, "state", "buffered")),
		"memory.utilization.cached":             hm(pick(memShare, "state", "cached")),
		"memory.utilization.inactive":           hm(pick(memShare, "state", "inactive")),
		"memory.utilization.slab_reclaimable":   hm(pick(memShare, "state", "slab_reclaimable")),
		"memory.utilization.slab_unreclaimable": hm(pick(memShare, "state", "slab_unreclaimable")),

		"paging.used":               hm(pick(swap, "state", "used")),
		"paging.free":               hm(pick(swap, "state", "free")),
		"paging.cached":             hm(pick(swap, "state", "cached")),
		"paging.utilization":        hm(share(swap, "state", "used")),
		"paging.utilization.free":   hm(share(swap, "state", "free")),
		"paging.utilization.cached": hm(share(swap, "state", "cached")),
	})
}
