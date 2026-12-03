# Metric catalog fields

Each file here lists the fields one area answers (`cpu.yaml`, `memory.yaml`, ...).
The files are built into the binary and checked at start and in `go test`
against `fields.schema.json`. Editors that read JSON Schema (for example the
VS Code YAML extension, through the first line of each file) show the allowed
keys and values, with a description of each, while you type.

A field says **what** the API answers, the same for every storage:

| Key | Meaning |
|---|---|
| `name` | ai-o11y's own name, area first: `memory.used`, `disk.io.read` |
| `area` | the file it lives in |
| `unit` | OpenTelemetry unit notation, always quoted: `"By"`, `"1"`, `"{cpu}"` |
| `kind` | `gauge` (value at an instant), `rate` (per second; the storage takes the counter's rate), `info` |
| `target` | what one value belongs to: left out for one value per VM, or `disk`, `mount`, `interface`, `gpu`, `mig`, `process` |
| `zero_fill` | the collector leaves the series out when it is 0, so a query may take a missing value as 0 |
| `requires` | what a target needs, such as `os:linux` |
| `description` | what the value means |
| `source` | which collector metric it comes from |

Values with a fixed set of choices (memory states, CPU modes, directions) are
part of the name (`memory.used`, `cpu.utilization.iowait`), not labels. Values
that differ per VM (disks, mounts, GPUs) are targets.

**How** a storage fills a field is not here. For the Prometheus family see
`internal/monitoring/backend/promql/bindings.yaml` (a stored metric, a
computed expression, or unsupported with a reason).

To add a field: add it here, then bind it in every storage's bindings. A field
a storage does not bind fails that storage's tests.
