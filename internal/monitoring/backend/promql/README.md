# Prometheus-family storage implementation

How Thanos and VictoriaMetrics fill the metric catalog
(`internal/monitoring/catalog/fields`). Both store OTLP metrics under the same
Prometheus names (dots to underscores, the unit and, for a counter, `_total`
appended), so one set of bindings serves them.

| File | What |
|---|---|
| `bindings.yaml` | Every catalog field: `single` (one stored metric as it is, summed per VM and sub-target), `computed`, or `unsupported` with the reason. `targets` maps each sub-target kind, and `pick_labels` each key a computed field picks a series by (`state`, `status`, …), to the label the series carry. Checked against `bindings.schema.json`. |
| `computed_<area>.go` | The computed fields: picking one value of a set (`pick`), shares, unit conversions, both GPU vendors. Built as PromQL syntax trees (`ast.go`), never as text. |
| `fill.go` | What a zero-filled field takes where its series is missing. |
| `query.go` | A `monitoring.QueryRequest` to PromQL: targets, sub-target filter, window, within, across, top-k. |
| `planner.go`, `chunk.go` | Runs a query over many targets in chunks and merges the answers; two-stage top-k for graphs. |
| `engine.go`, `result.go` | The storage's query side and the common result model. |

Rules, checked by tests:

- every catalog field is bound once, and every computed field has its
  expression (`LoadBindings`);
- no Go source here holds PromQL as text (`TestNoPromQLText`);
- no computed source holds a stored label as text, and every `pick_labels`
  key is picked by some computed field (`TestNoStoredLabelText`,
  `TestPickLabelsUsed`);
- every stored hostmetrics metric read here is sent by the collector
  (`collector.TestScrapersCoverBindings`);
- the rendered queries are pinned in `testdata/render.golden.json`
  (`go test -run TestRenderGolden -update` after checking a deliberate change).
