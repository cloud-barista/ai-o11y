// Package config loads runtime configuration from environment variables.
package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const envPrefix = "AIO11Y"

// Config holds all runtime configuration for the service.
type Config struct {
	Server    ServerConfig
	Auth      AuthConfig
	Tumblebug TumblebugConfig
	DB        DBConfig
	Backend   BackendConfig
	Collector CollectorConfig
	Health    HealthConfig
	Deploy    DeployConfig
}

// DeployConfig is how ai-o11y installs collectors on VMs through Semaphore.
// An empty SemaphoreURL leaves deployment off.
type DeployConfig struct {
	SemaphoreURL      string
	SemaphoreToken    string
	SemaphoreUsername string
	SemaphorePassword string
	SemaphoreProject  string
	// PlaybookDir is where the playbooks are inside the Semaphore container.
	PlaybookDir string
	// Timeout bounds one run.
	Timeout time.Duration
	// PublicURL is how a VM reaches ai-o11y, such as
	// "http://192.0.2.10:8094": where install.sh registers, fetches its
	// configuration and downloads the collector.
	PublicURL string
	// BinaryDir holds the collector binaries ai-o11y serves,
	// <platform>/aio11y-otelcol.
	BinaryDir string
	// WritePassword and WriteToken are what collectors write to the backend
	// with, handed to install runs; empty when the backend takes neither.
	WritePassword string
	WriteToken    string
}

// HealthConfig is the health check of the collectors and the metrics backend.
type HealthConfig struct {
	// Interval is how often the VMs' collectors are checked.
	Interval time.Duration
	// NodeInterval is how often the storage's components are checked.
	NodeInterval time.Duration
	// StaleAfter is how long a VM may go without a sample before its
	// collector counts as down.
	StaleAfter time.Duration
	// IngestWindow is how far back a storage node's received samples are
	// counted for its current rate.
	IngestWindow time.Duration
	// DropRatio is the share of a node's usual rate below which samples count
	// as not arriving at it.
	DropRatio float64
	// ForgetAfter is how long a component the storage stopped reporting
	// stays, down, before it is dropped.
	ForgetAfter time.Duration
	// RecoveryWindow is how long after a node comes back its received samples
	// are watched for the ones it missed.
	RecoveryWindow time.Duration
}

// GatewayFile is a vmauth gateway's configuration file and the write and
// query addresses (by scheme, host and port) the gateway is reached at.
type GatewayFile struct {
	Bases []string
	File  string
}

// CollectorConfig is about the collector configurations ai-o11y renders.
type CollectorConfig struct {
	// TelemetryPort is the localhost port collectors serve their own metrics
	// on; 0 turns them off.
	TelemetryPort int
	// SelfReportPort is the localhost port of the receiver collectors push
	// their own metrics to, to send them on with the host's; 0 takes the
	// collector package's default.
	SelfReportPort int
	// StorageDir is the directory on a collector's host its disk queue is
	// kept in.
	StorageDir string
}

// BackendConfig is the metrics backend. The settings are the same whichever
// provider is selected; a zero value takes the provider's default. An empty
// query URL leaves queries and collector configuration unavailable.
type BackendConfig struct {
	// Provider is "thanos" or "victoria" (AIO11Y_BACKEND_PROVIDER).
	Provider string
	// QueryURLs are addresses serving the Prometheus query API, in order of
	// preference, given as a comma-separated list; a query moves to the next
	// when one cannot be reached or answers with a 5xx.
	QueryURLs []string
	// WriteURLs are where collectors send samples over OTLP/HTTP, given as a
	// comma-separated list used as WriteMode says. Each is the full URL a
	// collector posts to; nothing is appended.
	WriteURLs []string
	// WriteMode is how collectors use several WriteURLs: "failover" (the
	// default) sends to the first and moves to the next while one fails, "all"
	// sends every sample to each.
	WriteMode string
	// LogsWriteURLs and TracesWriteURLs are where collectors send the host's
	// journal and the spans its applications send them, used as WriteMode
	// says, each the full URL a collector posts to as WriteURLs are. Empty
	// leaves that signal out of the collector configuration.
	LogsWriteURLs   []string
	TracesWriteURLs []string
	// Timeout bounds one query, across every query address it is tried at.
	// ConnectTimeout bounds connecting to one address. Left empty, each takes
	// the provider's default; a value given must be positive.
	Timeout        time.Duration
	ConnectTimeout time.Duration
	// MaxConcurrent is how many query chunks run at once; MaxIDs is how many
	// target ids one chunk selects. Left empty, each takes the provider's
	// default; a value given must be positive.
	MaxConcurrent int
	MaxIDs        int
	// PartialResponse lets a query answer from the stores that respond when
	// another fails, where the backend has several stores behind one query
	// address. Off by default: any failing store fails the query.
	PartialResponse bool
	// QueryUsername and QueryPassword are the basic auth account queries are
	// sent with. Both empty sends none; one without the other is an error.
	QueryUsername string
	QueryPassword string
	// InsertMetricsURLs are the /metrics addresses of a VictoriaMetrics
	// cluster's vminserts, given as a comma-separated list, which the health
	// check reads for the vmstorage nodes each reaches. Empty leaves the
	// storage nodes out. Thanos lists its stores through the query address.
	InsertMetricsURLs []string
	// Gateways are the vmauth configuration files of the gateways in front of
	// the storage, which the health check reads for the components behind
	// them. Given as "<base>|<base>=<file>,...": each file with the
	// addresses ("http://host:8427") the gateway is reached at among the
	// write and query addresses.
	Gateways []GatewayFile
	// ExtraComponentURLs are components the health check cannot find on its
	// own (a Thanos Compactor, the object storage), by their HTTP address,
	// given as a comma-separated list. Each is checked and shown.
	ExtraComponentURLs []string
	// QueryBearerToken is sent as "Authorization: Bearer" with every query,
	// such as the read token of a proxy in front of the query API. It cannot
	// be set together with the basic auth account.
	QueryBearerToken string
	// QueryTLSCAFile is a PEM file of the CAs https query addresses are
	// verified against instead of the system's, such as a private CA. A file
	// that cannot be read fails startup.
	QueryTLSCAFile string
	// QueryTLSInsecureSkipVerify accepts any certificate from a query
	// address. Off by default; on is for trying out a setup only.
	QueryTLSInsecureSkipVerify bool
	// WriteUsername is the basic auth account collectors write with. Its
	// password is not set here: each collector reads it from its own host's
	// environment.
	WriteUsername string
	// WriteBearer makes collectors write with a bearer token, such as the
	// write token of a proxy in front of the backend. The token is not set
	// here: each collector reads it from its own host's environment. It
	// cannot be set together with WriteUsername.
	WriteBearer bool
	// WriteTLSCAFile is a PEM file of the CAs collectors verify https write
	// addresses against instead of their host's, such as a private CA. It is
	// read at startup and rendered into the collector configuration, so a
	// file that cannot be read fails startup.
	WriteTLSCAFile string
	// WriteTLSInsecureSkipVerify makes collectors accept any certificate
	// from a write address. Off by default; on is for trying out a setup only.
	WriteTLSInsecureSkipVerify bool
}

// Write modes AIO11Y_BACKEND_WRITE_MODE selects.
const (
	WriteFailover = "failover"
	WriteAll      = "all"
)

// Metrics backend providers AIO11Y_BACKEND_PROVIDER selects.
const (
	BackendThanos   = "thanos"
	BackendVictoria = "victoria"
)

// DBConfig is the MariaDB that keeps the target table. An empty Host leaves
// the database out: the service starts, but nothing that needs the target
// table is available.
type DBConfig struct {
	Host           string
	Port           int
	Name           string
	User           string
	Password       string
	ConnectTimeout time.Duration
	ReadTimeout    time.Duration
	WriteTimeout   time.Duration
}

// TumblebugConfig is where CB-Tumblebug is reached. An empty BaseURL leaves the
// tumblebug target source unregistered.
type TumblebugConfig struct {
	BaseURL          string
	Username         string
	Password         string
	CredentialHolder string
	Timeout          time.Duration
}

// ServerConfig is where the REST API listens.
type ServerConfig struct {
	Port int
}

// AuthConfig guards the REST API.
type AuthConfig struct {
	// Token is the bearer token every route but readiness and the API
	// documentation requires. Empty turns the check off.
	Token string
}

// Load reads configuration from environment variables and validates it.
// Every setting has a default, so the service starts with no configuration.
func Load() (*Config, error) {
	v := viper.New()
	v.SetEnvPrefix(envPrefix)
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	v.SetDefault("server.port", 8094)
	v.SetDefault("tumblebug.timeout", 2*time.Minute)
	v.SetDefault("db.port", 3306)
	v.SetDefault("db.name", "aio11y")
	v.SetDefault("db.connect_timeout", 5*time.Second)
	v.SetDefault("db.read_timeout", 30*time.Second)
	v.SetDefault("db.write_timeout", 30*time.Second)
	v.SetDefault("backend.provider", BackendThanos)
	v.SetDefault("backend.partial_response", false)
	v.SetDefault("backend.write_mode", WriteFailover)
	v.SetDefault("backend.query_tls_insecure_skip_verify", false)
	v.SetDefault("backend.write_bearer", false)
	v.SetDefault("backend.write_tls_insecure_skip_verify", false)
	v.SetDefault("collector.storage_dir", "/var/lib/aio11y-otelcol/queue")
	v.SetDefault("health.interval", 30*time.Second)
	v.SetDefault("health.stale_after", 90*time.Second)
	v.SetDefault("health.node_interval", 5*time.Second)
	v.SetDefault("health.ingest_window", 60*time.Second)
	v.SetDefault("health.drop_ratio", 0.2)
	v.SetDefault("health.forget_after", 24*time.Hour)
	v.SetDefault("health.recovery_window", 30*time.Second)
	v.SetDefault("deploy.semaphore_username", "admin")
	v.SetDefault("deploy.semaphore_project", "aio11y")
	v.SetDefault("deploy.playbook_dir", "/ansible")
	v.SetDefault("deploy.timeout", 30*time.Minute)
	v.SetDefault("deploy.binary_dir", "/usr/share/aio11y/otelcol")

	// Every key is bound on its own rather than through AutomaticEnv: with it,
	// an AIO11Y_BACKEND left set would shadow every backend.* key as their
	// parent, so an unset one would read empty rather than take its default.
	for _, key := range []string{
		"server.port",
		"auth.token",
		"tumblebug.base_url",
		"tumblebug.username",
		"tumblebug.password",
		"tumblebug.credential_holder",
		"tumblebug.timeout",
		"db.host",
		"db.port",
		"db.name",
		"db.user",
		"db.password",
		"db.connect_timeout",
		"db.read_timeout",
		"db.write_timeout",
		"backend.provider",
		"backend.query_url",
		"backend.write_url",
		"backend.write_mode",
		"backend.logs_write_url",
		"backend.traces_write_url",
		"backend.timeout",
		"backend.connect_timeout",
		"backend.max_concurrent",
		"backend.max_ids",
		"backend.partial_response",
		"backend.query_username",
		"backend.query_password",
		"backend.query_bearer_token",
		"backend.query_tls_ca_file",
		"backend.query_tls_insecure_skip_verify",
		"backend.write_username",
		"backend.write_bearer",
		"backend.write_tls_ca_file",
		"backend.write_tls_insecure_skip_verify",
		"backend.insert_metrics_url",
		"collector.self_report_port",
		"health.interval",
		"health.stale_after",
		"health.node_interval",
		"health.ingest_window",
		"health.drop_ratio",
		"health.forget_after",
		"health.recovery_window",
		"backend.gateway_config",
		"backend.extra_component_url",
		"deploy.semaphore_url",
		"deploy.semaphore_token",
		"deploy.semaphore_username",
		"deploy.semaphore_password",
		"deploy.semaphore_project",
		"deploy.playbook_dir",
		"deploy.timeout",
		"deploy.public_url",
		"deploy.binary_dir",
		"deploy.write_password",
		"deploy.write_token",
		"collector.telemetry_port",
		"collector.storage_dir",
	} {
		if err := v.BindEnv(key); err != nil {
			return nil, fmt.Errorf("failed to bind env for %q: %w", key, err)
		}
	}

	timeout, err := optionalDuration(v, "backend.timeout")
	if err != nil {
		return nil, err
	}
	connectTimeout, err := optionalDuration(v, "backend.connect_timeout")
	if err != nil {
		return nil, err
	}

	maxConcurrent, err := optionalCount(v, "backend.max_concurrent")
	if err != nil {
		return nil, err
	}
	maxIDs, err := optionalCount(v, "backend.max_ids")
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		Server: ServerConfig{Port: v.GetInt("server.port")},
		Auth:   AuthConfig{Token: v.GetString("auth.token")},
		Tumblebug: TumblebugConfig{
			BaseURL:          strings.TrimRight(v.GetString("tumblebug.base_url"), "/"),
			Username:         v.GetString("tumblebug.username"),
			Password:         v.GetString("tumblebug.password"),
			CredentialHolder: v.GetString("tumblebug.credential_holder"),
			Timeout:          v.GetDuration("tumblebug.timeout"),
		},
		DB: DBConfig{
			Host:           v.GetString("db.host"),
			Port:           v.GetInt("db.port"),
			Name:           v.GetString("db.name"),
			User:           v.GetString("db.user"),
			Password:       v.GetString("db.password"),
			ConnectTimeout: v.GetDuration("db.connect_timeout"),
			ReadTimeout:    v.GetDuration("db.read_timeout"),
			WriteTimeout:   v.GetDuration("db.write_timeout"),
		},
		Collector: CollectorConfig{
			TelemetryPort:  v.GetInt("collector.telemetry_port"),
			SelfReportPort: v.GetInt("collector.self_report_port"),
			StorageDir:     v.GetString("collector.storage_dir"),
		},
		Deploy: DeployConfig{
			SemaphoreURL:      strings.TrimRight(strings.TrimSpace(v.GetString("deploy.semaphore_url")), "/"),
			SemaphoreToken:    v.GetString("deploy.semaphore_token"),
			SemaphoreUsername: v.GetString("deploy.semaphore_username"),
			SemaphorePassword: v.GetString("deploy.semaphore_password"),
			SemaphoreProject:  v.GetString("deploy.semaphore_project"),
			PlaybookDir:       v.GetString("deploy.playbook_dir"),
			Timeout:           v.GetDuration("deploy.timeout"),
			PublicURL:         strings.TrimRight(strings.TrimSpace(v.GetString("deploy.public_url")), "/"),
			BinaryDir:         v.GetString("deploy.binary_dir"),
			WritePassword:     v.GetString("deploy.write_password"),
			WriteToken:        v.GetString("deploy.write_token"),
		},
		Health: HealthConfig{
			Interval:       v.GetDuration("health.interval"),
			NodeInterval:   v.GetDuration("health.node_interval"),
			StaleAfter:     v.GetDuration("health.stale_after"),
			IngestWindow:   v.GetDuration("health.ingest_window"),
			DropRatio:      v.GetFloat64("health.drop_ratio"),
			ForgetAfter:    v.GetDuration("health.forget_after"),
			RecoveryWindow: v.GetDuration("health.recovery_window"),
		},
		Backend: BackendConfig{
			Provider:        strings.ToLower(strings.TrimSpace(v.GetString("backend.provider"))),
			QueryURLs:       splitURLs(v.GetString("backend.query_url")),
			WriteURLs:       splitURLs(v.GetString("backend.write_url")),
			WriteMode:       strings.ToLower(strings.TrimSpace(v.GetString("backend.write_mode"))),
			LogsWriteURLs:   splitURLs(v.GetString("backend.logs_write_url")),
			TracesWriteURLs: splitURLs(v.GetString("backend.traces_write_url")),

			InsertMetricsURLs:  splitURLs(v.GetString("backend.insert_metrics_url")),
			ExtraComponentURLs: splitURLs(v.GetString("backend.extra_component_url")),
			Timeout:            timeout,
			ConnectTimeout:     connectTimeout,
			MaxConcurrent:      maxConcurrent,
			MaxIDs:             maxIDs,
			PartialResponse:    v.GetBool("backend.partial_response"),
			QueryUsername:      v.GetString("backend.query_username"),
			QueryPassword:      v.GetString("backend.query_password"),
			WriteUsername:      v.GetString("backend.write_username"),

			QueryBearerToken:           v.GetString("backend.query_bearer_token"),
			QueryTLSCAFile:             strings.TrimSpace(v.GetString("backend.query_tls_ca_file")),
			QueryTLSInsecureSkipVerify: v.GetBool("backend.query_tls_insecure_skip_verify"),

			WriteBearer:                v.GetBool("backend.write_bearer"),
			WriteTLSCAFile:             strings.TrimSpace(v.GetString("backend.write_tls_ca_file")),
			WriteTLSInsecureSkipVerify: v.GetBool("backend.write_tls_insecure_skip_verify"),
		},
	}
	if cfg.Backend.Provider != BackendThanos && cfg.Backend.Provider != BackendVictoria {
		return nil, fmt.Errorf("%s_BACKEND_PROVIDER must be %q or %q, got %q", envPrefix, BackendThanos, BackendVictoria, cfg.Backend.Provider)
	}
	h := cfg.Health
	if h.Interval <= 0 || h.NodeInterval <= 0 || h.StaleAfter <= 0 || h.IngestWindow <= 0 || h.ForgetAfter <= 0 || h.RecoveryWindow <= 0 {
		return nil, fmt.Errorf("%s_HEALTH_INTERVAL, _NODE_INTERVAL, _STALE_AFTER, _INGEST_WINDOW, _FORGET_AFTER and _RECOVERY_WINDOW must be positive", envPrefix)
	}
	if h.DropRatio <= 0 || h.DropRatio >= 1 {
		return nil, fmt.Errorf("%s_HEALTH_DROP_RATIO must be between 0 and 1, got %v", envPrefix, h.DropRatio)
	}
	if d := cfg.Deploy; d.SemaphoreURL != "" {
		if d.PublicURL == "" {
			return nil, fmt.Errorf("%s_DEPLOY_PUBLIC_URL is required with _DEPLOY_SEMAPHORE_URL: VMs reach ai-o11y there", envPrefix)
		}
		if d.SemaphoreToken == "" && d.SemaphorePassword == "" {
			return nil, fmt.Errorf("%s_DEPLOY_SEMAPHORE_TOKEN or _DEPLOY_SEMAPHORE_PASSWORD is required with _DEPLOY_SEMAPHORE_URL", envPrefix)
		}
		if d.Timeout <= 0 {
			return nil, fmt.Errorf("%s_DEPLOY_TIMEOUT must be positive", envPrefix)
		}
	}
	if cfg.Backend.Gateways, err = gatewayFiles(v.GetString("backend.gateway_config")); err != nil {
		return nil, fmt.Errorf("%s_BACKEND_GATEWAY_CONFIG: %w", envPrefix, err)
	}
	if cfg.Backend.WriteMode != WriteFailover && cfg.Backend.WriteMode != WriteAll {
		return nil, fmt.Errorf("%s_BACKEND_WRITE_MODE must be %q or %q, got %q", envPrefix, WriteFailover, WriteAll, cfg.Backend.WriteMode)
	}
	if (cfg.Backend.QueryUsername == "") != (cfg.Backend.QueryPassword == "") {
		return nil, fmt.Errorf("%s_BACKEND_QUERY_USERNAME and _QUERY_PASSWORD must be set together", envPrefix)
	}
	if cfg.Backend.QueryUsername != "" && cfg.Backend.QueryBearerToken != "" {
		return nil, fmt.Errorf("%s_BACKEND_QUERY_USERNAME and _QUERY_BEARER_TOKEN cannot be set together: a query carries one Authorization header", envPrefix)
	}
	if cfg.Backend.WriteUsername != "" && cfg.Backend.WriteBearer {
		return nil, fmt.Errorf("%s_BACKEND_WRITE_USERNAME and _WRITE_BEARER cannot be set together: a write carries one Authorization header", envPrefix)
	}
	if cfg.Server.Port <= 0 || cfg.Server.Port > 65535 {
		return nil, fmt.Errorf("%s_SERVER_PORT must be between 1 and 65535, got %d", envPrefix, cfg.Server.Port)
	}
	if cfg.Collector.TelemetryPort < 0 || cfg.Collector.TelemetryPort > 65535 {
		return nil, fmt.Errorf("%s_COLLECTOR_TELEMETRY_PORT must be between 0 and 65535, got %d", envPrefix, cfg.Collector.TelemetryPort)
	}
	if cfg.DB.Host != "" && (cfg.DB.Port <= 0 || cfg.DB.Port > 65535) {
		return nil, fmt.Errorf("%s_DB_PORT must be between 1 and 65535, got %d", envPrefix, cfg.DB.Port)
	}
	return cfg, nil
}

// splitURLs reads a comma-separated list of addresses, dropping empty entries
// and trailing slashes.
// gatewayFiles reads "<base>|<base>=<file>,...".
func gatewayFiles(s string) ([]GatewayFile, error) {
	var out []GatewayFile
	for _, entry := range strings.Split(s, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		bases, file, ok := strings.Cut(entry, "=")
		file = strings.TrimSpace(file)
		if !ok || file == "" {
			return nil, fmt.Errorf("%q is not <base>|<base>=<file>", entry)
		}
		var gf GatewayFile
		for _, b := range strings.Split(bases, "|") {
			if b = strings.TrimRight(strings.TrimSpace(b), "/"); b != "" {
				gf.Bases = append(gf.Bases, b)
			}
		}
		if len(gf.Bases) == 0 {
			return nil, fmt.Errorf("%q names no address", entry)
		}
		gf.File = file
		out = append(out, gf)
	}
	return out, nil
}

func splitURLs(s string) []string {
	var out []string
	for _, u := range strings.Split(s, ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// optionalCount reads a count that may be left empty, which gives 0 for the
// caller's default. A value given must be a positive integer.
func optionalCount(v *viper.Viper, key string) (int, error) {
	env := envName(key)
	raw := strings.TrimSpace(v.GetString(key))
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q; leave it empty for the default", env, raw)
	}
	return n, nil
}

func envName(key string) string {
	return envPrefix + "_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// optionalDuration reads a duration that may be left empty, which gives 0 for
// the caller's default. A value given must be positive: there is no setting
// for "no limit".
func optionalDuration(v *viper.Viper, key string) (time.Duration, error) {
	env := envName(key)
	raw := strings.TrimSpace(v.GetString(key))
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration such as 30s: %w", env, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be positive, got %s; leave it empty for the default", env, raw)
	}
	return d, nil
}
