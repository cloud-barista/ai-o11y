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
| `internal/monitoring/health` | Health check on two intervals: the storage's components (health address, samples arriving, recovery after a cut) and each VM's collector, saved in MariaDB (`health_status`, `health_event`) for the health and topology routes. |
| `internal/monitoring/backend/node` | What the backends share to find and check the storage's components: health and metrics requests, telling the program from its metrics, reading a vmauth gateway's configuration. |
| `internal/deploy` | Collector install, configuration and removal on VMs through Semaphore, as jobs: the VM's SSH access read for one run (`AccessSource`, CB-Tumblebug today), one-run tokens, and the Semaphore client (`internal/deploy/semaphore`, from ai-app). |
| `deploy/ansible` | The collector playbooks Semaphore runs (`collector-install.yml`, `collector-config.yml`, `collector-uninstall.yml`), with `otelcol/install` mounted as `collector/`. |
| `otelcol/` | The collector, built with the OpenTelemetry Collector Builder, and its own components (`otelcol/receiver/nvidiagpureceiver`, `otelcol/receiver/amdgpureceiver`, `otelcol/receiver/selftelemetryreceiver`). Not part of the service's Go module. |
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
| `GET /health` | Summary of the last health check: components per kind by status, and the ones down or unknown. |
| `GET /topology` | The monitoring path as a graph in columns (VM collectors, write addresses, relays, storage nodes, readers, query addresses) with the status of each node and link, recent rates of received samples, and the latest status changes. |
| `GET /ui/topology` | A temporary page that draws `/topology` (it asks for the API token). |
| `PATCH /targets/{targetId}/labels` | Set and remove a target's labels (`label.<name>`): queries select by them at once (`select.label.team=a`); a sync or reinstall keeps them. |
| `POST /targets/{targetId}/agent` · `POST /targets/{targetId}/agent/config` · `DELETE /targets/{targetId}/agent` | Install the collector on the target's VM, have it fetch its configuration and reload it in place (no restart), or remove it; each runs in the background through Semaphore and answers a job. |
| `GET /jobs/{jobId}` · `GET /targets/{targetId}/jobs` | A deploy job: status, Semaphore task, the end of the playbook's log. |
| `GET /agent/binary/{platform}` | The collector built into the image (`linux-amd64`, `linux-arm64`); open. |
| `GET /agent/secrets` | The backend write password or token for an install run (ai-o11y's token or a run token). |
| `GET /readyz` | Readiness. |

## Known limits

- **Collector deployment**: `AIO11Y_DEPLOY_SEMAPHORE_URL` turns it on, with
  `AIO11Y_DEPLOY_PUBLIC_URL` (how VMs reach ai-o11y). The VM is reached with
  the SSH key CB-Tumblebug holds for its node (public IP, else private IP),
  read for each run and registered in Semaphore for that run only, as ai-app
  does; ai-o11y keeps no keys, so only CB-Tumblebug's VMs can be installed on.
  A run passes the VM a token of its own (Semaphore keeps a task's variables),
  which opens registration, the configuration and `/agent/secrets` for its
  target only and ends with the run (45 minutes at most). One job runs per
  target at a time. `AIO11Y_DEPLOY_WRITE_PASSWORD` / `_WRITE_TOKEN` are handed
  to the collector when the backend needs them.
  Run tokens are held in memory, so a job does not survive a restart of
  ai-o11y, and several ai-o11y instances cannot share jobs. On a stop, a
  running job stops its Semaphore task, deletes the key and inventory it
  registered and ends `interrupted`. After a crash, the next start asks
  Semaphore how each job left running ended: one whose task ended on its own
  gets that outcome, one still running is stopped and ends `interrupted`, and
  the key and inventory are deleted either way (retried while Semaphore does
  not answer, for about five minutes).

- **Health check**: the storage's components are checked every
  `AIO11Y_HEALTH_NODE_INTERVAL` (5s), the VMs' collectors every
  `AIO11Y_HEALTH_INTERVAL` (30s). Components are found from the query and write
  addresses, the vmauth gateway files in `AIO11Y_BACKEND_GATEWAY_CONFIG`
  (`<base>|<base>=<file>,...`), and from there what each component names: a
  vmagent's remote write URLs (only with `-remoteWrite.showURL`), the vmstorage
  nodes a vminsert or vmselect reaches, the stores a Thanos Querier lists.
  Components found no other way go in `AIO11Y_BACKEND_EXTRA_COMPONENT_URL` (a
  Thanos Compactor, the object storage). A component is down when its health
  address does not answer; a storage node is also down when samples stop
  arriving at it (its received-samples counter over
  `AIO11Y_HEALTH_INGEST_WINDOW`, 60s, falls below `AIO11Y_HEALTH_DROP_RATIO`,
  0.2, of its usual rate), so a node cut off while it still answers shows
  within about a minute. When a node comes back, the samples it received over
  the outage tell whether it was sent what it missed or kept the gap; this is
  inferred from counts, not read from the stored data. A component the storage
  stops reporting stays down for `AIO11Y_HEALTH_FORGET_AFTER` (24h); one taken
  out of a gateway file goes at once. A write address that serves no metrics (a
  Thanos Receive's write port) takes its state from what the collectors report,
  over a 150s window, so it follows a cut by a minute or two. A VM with no
  sample for `AIO11Y_HEALTH_STALE_AFTER` (90s) is down. Components are named by
  their addresses inside the storage's network, so ai-o11y must run there to
  check them.
- **Collector**: the collector serves its own metrics on localhost
  (`AIO11Y_COLLECTOR_SELF_REPORT_PORT`, 18890), reads three of them back (data
  points sent and failed per write address, the send queue) with its own
  receiver (`otelcol/receiver/selftelemetryreceiver`) and sends them with the
  host's, for the health check; a collector installed before needs its
  configuration fetched again (`install.sh --config-only`).
  `AIO11Y_COLLECTOR_TELEMETRY_PORT` also serves them on another localhost
  port. While the backend does not answer, the collector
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
  `AIO11Y_BACKEND_PARTIAL_RESPONSE` is off by default: a query fails when a
  store does not answer (Thanos `partial_response=false`, VictoriaMetrics
  `deny_partial_response=1` on every query, so a cluster's vmselect needs no
  `-search.denyPartialResponse`). A Thanos Querier that answers but cannot
  reach its stores fails a query with 422 (`execution`, `proxy Series()`),
  before and after it drops them (`--store.unhealthy-timeout`, 5m), and
  ai-o11y moves to the next query address. With partial responses on, as the
  bundled `compose.yaml` sets them, such a Querier answers an empty success,
  which ai-o11y cannot tell from no data, so queries show nothing until that
  Querier reaches its stores again (measured on Thanos v0.42.5).
  `THANOS_ENDPOINT_STRICT=true` in the compose files keeps the stores listed
  (strict endpoints), at the cost of every query with partial responses off
  failing while any store is down, a replica included.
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
