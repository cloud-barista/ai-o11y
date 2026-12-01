# ai-o11y

Monitoring control plane for the AI-MCMP platform. It keeps the monitoring
targets, renders the configuration of the collector that runs on each target,
and answers metric queries over a Prometheus-family backend (Thanos or
VictoriaMetrics). Samples go from the collectors to the backend, never through
this service. Collectors can also send the host's systemd journal and the
traces of its applications over OTLP, such as to VictoriaLogs and
VictoriaTraces; ai-o11y does not query them.

```
CB-Tumblebug ──(targets)──▶ ai-o11y ──(PromQL)──▶ Thanos / VictoriaMetrics
                              │                        ▲
                     collector config                  │ OTLP/HTTP
                              ▼                        │
                        VM: aio11y-otelcol ────────────┘
                        (host metrics, NVIDIA and AMD GPUs;
                         journal and traces when configured)
```

## Layout

| Path | What |
|---|---|
| `cmd/ai-o11y-server` | The service. |
| `internal/rest` | REST API (Echo), under `/aio11y`. |
| `internal/monitoring/mapping` | Target table (MariaDB) and the sync with CB-Tumblebug. |
| `internal/monitoring/source/tumblebug` | Management platform adapter for CB-Tumblebug. |
| `internal/monitoring/catalog` | Metric catalog: the fields the API answers, as YAML under `fields/` (storage neutral), see [docs/metric-catalog.md](docs/metric-catalog.md). |
| `internal/monitoring/backend/promql` | Storage implementation of the Prometheus family: how each field is filled (`bindings.yaml`, `computed_*.go`), PromQL built as syntax trees, queries run in chunks of targets, answers in the common result model. |
| `internal/monitoring/backend` | Prometheus query API client (`promapi`) and the Thanos and VictoriaMetrics backends, selected by `AIO11Y_BACKEND_PROVIDER`. |
| `internal/monitoring/collector` | Renders the collector configuration of a target. |
| `otelcol/` | The collector, built with the OpenTelemetry Collector Builder, and its own components (`otelcol/receiver/nvidiagpureceiver`, `otelcol/receiver/amdgpureceiver`). Not part of the service's Go module. |
| `otelcol/cmd/aio11y-gpm` | Helper the NVIDIA GPU receiver runs to read NVML GPM (SM utilization per MIG instance); a separate executable because opening NVML links libc and the collector stays static. |

## Build and run

```sh
make build            # bin/ai-o11y-server
make test
make lint
make swag             # api/docs from the handlers' godoc

make otelcol          # otelcol/_build/aio11y-otelcol (static, linux/amd64) and aio11y-gpm
make otelcol-validate # render a target's configuration and validate it with the collector
make -C otelcol test  # tests of the collector's own components, its helpers and install scripts
```

To try ai-o11y with a replicated store for metrics, logs and traces on one
host, `cp .env.example .env && docker compose up -d` at the top of the
repository; [deploy](deploy/README.md) explains the two choices of metrics
store (VictoriaMetrics, or Prometheus with Thanos) and how to stop a node.

To run the collector on a VM, [otelcol/install](otelcol/install/README.md)
registers the VM as a target, fetches its configuration and installs a systemd
service.

The service starts with no configuration; each part it is not given (database,
CB-Tumblebug, metrics backend) leaves the routes that need it answering 503.
Configuration is environment variables, listed with their defaults in
[conf/template-setup.env](conf/template-setup.env).

## API

All routes are under `/aio11y` and, when `AIO11Y_AUTH_TOKEN` is set, need
`Authorization: Bearer <token>`. The Swagger UI is at `/aio11y/api/index.html`.

| Route | What |
|---|---|
| `POST /targets` | Register a target when its agent is installed. The body names the node as ai-app names a deployment target (`kind`, `nsId`, `infraId`, `nodeId`) and carries its description from CB-Tumblebug (`uid`, `name`, `os`, `gpuCount`, `gpuModel`, ...); without `uid` the description is read from CB-Tumblebug. |
| `GET /targets` | List targets; query parameters are attribute conditions (`?nsId=ns01`). |
| `GET /targets/{targetId}` · `DELETE /targets/{targetId}` | One target. |
| `GET /targets/{targetId}/collectorConfig` | The collector configuration (YAML) for the target. |
| `GET /targets/{targetId}/metrics` | The catalog as it stands for the target: what it has and what it does not, with the reason. |
| `POST /targets/sync` | Bring the targets in step with CB-Tumblebug: update listed targets, delete a missing one only when CB-Tumblebug answers it is gone. |
| `GET /targets/{targetId}/subtargets?kind=disk` | The target's sub-targets of one kind (disks, mounts, interfaces, GPUs, processes) as the storage holds them. |
| `GET /metrics` | The metric catalog and the views a field can be asked for. |
| `GET /metrics/{field}` | One field for targets named by `targetId` or selected by `select.<attribute>`, in a fixed view (`view=default`, `top`, `vm-sum`, `fleet-avg`, ...); `from`, `to`, `step` make a graph; a sub-target is picked by its kind (`disk=sda`). |
| `GET /readyz` | Readiness. |

## Known limits

- **Collector**: the collector's own metrics are off by default
  (`AIO11Y_COLLECTOR_TELEMETRY_PORT=0`) and nothing reads them yet; set a port
  to serve them on localhost. While the backend does not answer, the collector
  keeps samples on its disk (`AIO11Y_COLLECTOR_STORAGE_DIR`, up to 256 MiB,
  newest dropped beyond that) and sends them in order once it answers again,
  also after a collector restart. A restart puts the request that was being
  sent behind the others, so a backend that refuses out-of-order samples
  (Prometheus without an out-of-order window) may refuse it. The collector
  refuses new samples while it uses more than 300 MiB of memory (memory
  limiter at 400 MiB with 100 MiB headroom).
- **Logs and traces**: with `AIO11Y_BACKEND_LOGS_WRITE_URL` or
  `_TRACES_WRITE_URL` set, collectors send logs or traces as
  `AIO11Y_BACKEND_WRITE_MODE` says, by the same disk queue rules as samples,
  each signal with queues of its own (up to 256 MiB each) under
  `AIO11Y_COLLECTOR_STORAGE_DIR`. Logs are the systemd journal from the
  collector's first start on (`journalctl`, priority info and above), read on
  after a restart from where it stopped; Windows targets send no logs, their
  event log is not read yet. Traces are what applications on the host send the
  collector over OTLP on `127.0.0.1:4317` (gRPC) and `127.0.0.1:4318` (HTTP):
  another program holding either port there keeps the collector from
  starting. ai-o11y has no logs or traces query yet.
- **Processes**: per-process fields cover only the 10 processes using the
  most CPU and the 10 using the most memory in each collection, added up by
  executable name.
- **GPU**: NVIDIA GPUs are read with `nvidia-smi` and AMD GPUs with `amd-smi`;
  other vendors are not read. SM utilization per MIG instance comes from NVML
  GPM, which only Hopper and later GPUs have, through the helper `aio11y-gpm`
  installed next to the collector; without either it is left out. It has not
  been checked on a GPU with GPM yet, only with a fake NVML. XID errors
  are counted from the kernel log (`/dev/kmsg`) since boot, as far back as its
  buffer holds. The common `hw.gpu.*` fields and `hw.power` read both
  vendors; amd-smi gives no encoder or decoder share. `amd-smi` needs root
  (`/dev/kfd`), and an SR-IOV virtual function such as the Radeon PRO V710 on
  Azure reports little more than VRAM use. A target's metric listing cannot
  tell which fields its particular GPU leaves empty. The GPU model and count
  come from the node's CB-Tumblebug spec; where the spec has no count (Azure
  Standard_NV4ads_V710_v5), the target's `gpuCount` stays 0 and the model alone
  chooses the GPU receiver. A spec CB-Tumblebug cannot answer for leaves the
  target without GPUs until a later sync reads it.
- **Registration**: the body of `POST /targets` is ai-app's, named in
  CB-Tumblebug's terms (`nsId`, `infraId`, `nodeId`); another management
  platform needs it reworked.
- **Sync**: a sync replaces a target's description with what CB-Tumblebug lists,
  attributes given at registration included.
- **Backend**: verified locally against Prometheus 3.16 with a Thanos 0.42
  Sidecar and Querier, and against two single-node VictoriaMetrics 1.155 behind
  vmauth ([poc/deploy](poc/deploy)). The backend must store Prometheus names
  (`system_cpu_time_seconds_total`): Prometheus with its default
  `otlp.translation_strategy`, VictoriaMetrics with
  `-opentelemetry.usePrometheusNaming`. A Thanos Receive stores the same names;
  ai-o11y has not been run against one yet.
  `AIO11Y_BACKEND_PARTIAL_RESPONSE` is off for now and applies to Thanos only;
  a VictoriaMetrics cluster's vmselect answers partially unless started with
  `-search.denyPartialResponse`.
- **Write failover**: with several `AIO11Y_BACKEND_WRITE_URL`s and
  `AIO11Y_BACKEND_WRITE_MODE=failover` only the last address has the disk
  queue: while every address fails, samples wait there and go to the last
  address once it answers, even if an earlier one answers first. The collector
  tries the first address again every collection interval (the failover
  connector's retry interval).
- **Write to every address**: with `AIO11Y_BACKEND_WRITE_MODE=all` each address
  has a disk queue of its own (up to 256 MiB each), so an address that fails
  catches up from it once it answers while the others go on.
- **Accounts**: queries are sent with a basic auth account
  (`AIO11Y_BACKEND_QUERY_USERNAME`, `_QUERY_PASSWORD`) or a bearer token
  (`AIO11Y_BACKEND_QUERY_BEARER_TOKEN`), not both; https query addresses are
  verified against the system's CAs or `AIO11Y_BACKEND_QUERY_TLS_CA_FILE`.
  Collectors write with a basic auth account (`AIO11Y_BACKEND_WRITE_USERNAME`)
  or a bearer token (`AIO11Y_BACKEND_WRITE_BEARER=true`), not both, the same
  for metrics, logs and traces. ai-o11y knows neither the password nor the
  token: collectors read them from `AIO11Y_WRITE_PASSWORD` or
  `AIO11Y_WRITE_TOKEN` on their host. A collector without the password still
  starts, and every write is refused; one without the token does not start.
  https write addresses are verified against each collector host's CAs or
  `AIO11Y_BACKEND_WRITE_TLS_CA_FILE`, which ai-o11y reads at startup and puts
  into the rendered configuration, so the CA need not be installed on the
  hosts. Over plain HTTP the accounts and tokens travel in clear text; outside
  a private network the backend needs TLS in front.
- **Metric catalog**: see the known limits in
  [docs/metric-catalog.md](docs/metric-catalog.md).

## Third-party licenses

ai-o11y is Apache-2.0. Its dependencies are Apache-2.0, MIT, BSD or ISC, except
these under the Mozilla Public License 2.0, used unmodified. Their source is
available from the projects below (MPL-2.0 §3.2).

| Module | Used by | Source |
|---|---|---|
| `github.com/go-sql-driver/mysql` | service (MariaDB driver) | https://github.com/go-sql-driver/mysql |
| `github.com/hashicorp/go-version` | collector (through OpenTelemetry Collector components) | https://github.com/hashicorp/go-version |
| `github.com/hashicorp/golang-lru`, `.../v2` | collector (through OpenTelemetry Collector components) | https://github.com/hashicorp/golang-lru |
