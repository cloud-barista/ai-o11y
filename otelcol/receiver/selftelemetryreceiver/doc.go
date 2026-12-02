// Package selftelemetryreceiver is an OpenTelemetry Collector receiver that
// reads the collector's own metrics from its telemetry's Prometheus endpoint
// on localhost and emits the families it is told to keep, so they travel the
// metrics pipeline like any other and reach the storage with the target's
// labels.
//
// It pulls rather than having the telemetry push to an OTLP receiver of the
// same collector: on a configuration reload (SIGHUP) the collector shuts its
// receivers down before its telemetry, whose last push then fails, and the
// collector exits instead of reloading (seen on v0.164). A pull leaves
// nothing to send at shutdown.
//
// A counter keeps its OTLP name (a _total suffix, which the telemetry
// endpoint does not add on v0.164 but a Prometheus endpoint may, is taken
// off), so the storage stores it under the same name as if pushed.
// Labels with empty values are left out: a Thanos Receive refuses a series
// that has one.
package selftelemetryreceiver
