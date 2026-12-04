package promql

const (
	memUsage = "system_memory_usage_bytes"
	memShare = "system_memory_utilization_ratio"
	swap     = "system_paging_usage_bytes"
)

func init() {
	register(map[string]computedFn{
		"memory.used":               hm(pick(memUsage, byState, "used")),
		"memory.free":               hm(pick(memUsage, byState, "free")),
		"memory.buffers":            hm(pick(memUsage, byState, "buffered")), // hostmetrics: buffered
		"memory.cached":             hm(pick(memUsage, byState, "cached")),
		"memory.inactive":           hm(pick(memUsage, byState, "inactive")),
		"memory.slab_reclaimable":   hm(pick(memUsage, byState, "slab_reclaimable")),
		"memory.slab_unreclaimable": hm(pick(memUsage, byState, "slab_unreclaimable")),
		// hostmetrics sends the shares itself (system.memory.utilization).
		"memory.utilization":                    hm(pick(memShare, byState, "used")),
		"memory.utilization.free":               hm(pick(memShare, byState, "free")),
		"memory.utilization.buffers":            hm(pick(memShare, byState, "buffered")),
		"memory.utilization.cached":             hm(pick(memShare, byState, "cached")),
		"memory.utilization.inactive":           hm(pick(memShare, byState, "inactive")),
		"memory.utilization.slab_reclaimable":   hm(pick(memShare, byState, "slab_reclaimable")),
		"memory.utilization.slab_unreclaimable": hm(pick(memShare, byState, "slab_unreclaimable")),

		"paging.used":               hm(pick(swap, byState, "used")),
		"paging.free":               hm(pick(swap, byState, "free")),
		"paging.cached":             hm(pick(swap, byState, "cached")),
		"paging.utilization":        hm(share(swap, byState, "used")),
		"paging.utilization.free":   hm(share(swap, byState, "free")),
		"paging.utilization.cached": hm(share(swap, byState, "cached")),
	})
}
