package promql

import (
	"github.com/prometheus/prometheus/promql/parser"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// reporting is, per collector that leaves a series out when its value is
// zero, an expression that is 0 for every VM the collector is reporting from.
// A field with zero_fill, asked with FillZero, takes it where its own series
// is missing.
var reporting = map[string]func() parser.Expr{
	// The CPU scraper sends CPU time every scrape, so a VM with CPU time is
	// one hostmetrics reports from.
	monitoring.CollectorHostmetrics: func() parser.Expr {
		return mul(num(0), agg(parser.GROUP, sel(cpuTime), entity))
	},
}
