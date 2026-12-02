package config

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQueryAccountSetTogether(t *testing.T) {
	t.Setenv("AIO11Y_BACKEND_QUERY_USERNAME", "reader")
	t.Setenv("AIO11Y_BACKEND_QUERY_PASSWORD", "")
	if _, err := Load(); err == nil {
		t.Error("a query username without a password loaded")
	}
	t.Setenv("AIO11Y_BACKEND_QUERY_PASSWORD", "pw")
	if cfg, err := Load(); err != nil || cfg.Backend.QueryUsername != "reader" {
		t.Errorf("Load = %v", err)
	}
}

func TestQueryBasicAndBearerRefused(t *testing.T) {
	t.Setenv("AIO11Y_BACKEND_QUERY_USERNAME", "reader")
	t.Setenv("AIO11Y_BACKEND_QUERY_PASSWORD", "pw")
	t.Setenv("AIO11Y_BACKEND_QUERY_BEARER_TOKEN", "read-token")
	if _, err := Load(); err == nil {
		t.Error("a basic auth account and a bearer token loaded together")
	}
	t.Setenv("AIO11Y_BACKEND_QUERY_USERNAME", "")
	t.Setenv("AIO11Y_BACKEND_QUERY_PASSWORD", "")
	cfg, err := Load()
	if err != nil || cfg.Backend.QueryBearerToken != "read-token" {
		t.Errorf("Load = %+v, %v, want the bearer token alone", cfg, err)
	}
	if cfg != nil && cfg.Backend.QueryTLSInsecureSkipVerify {
		t.Error("QueryTLSInsecureSkipVerify is on by default")
	}
}

func TestWriteBasicAndBearerRefused(t *testing.T) {
	t.Setenv("AIO11Y_BACKEND_WRITE_USERNAME", "writer")
	t.Setenv("AIO11Y_BACKEND_WRITE_BEARER", "true")
	if _, err := Load(); err == nil {
		t.Error("a write account and a write bearer token loaded together")
	}
	t.Setenv("AIO11Y_BACKEND_WRITE_USERNAME", "")
	cfg, err := Load()
	if err != nil || !cfg.Backend.WriteBearer {
		t.Errorf("Load = %+v, %v, want the bearer token alone", cfg, err)
	}
	t.Setenv("AIO11Y_BACKEND_WRITE_BEARER", "")
	cfg, err = Load()
	if err != nil || cfg.Backend.WriteBearer || cfg.Backend.WriteTLSInsecureSkipVerify || cfg.Backend.WriteTLSCAFile != "" {
		t.Errorf("Load = %+v, %v, want no bearer token, CA or insecure skip verify by default", cfg, err)
	}
}

func TestBackendTimeouts(t *testing.T) {
	t.Setenv("AIO11Y_BACKEND_TIMEOUT", "")
	t.Setenv("AIO11Y_BACKEND_CONNECT_TIMEOUT", "3s")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Backend.Timeout != 0 || cfg.Backend.ConnectTimeout != 3*time.Second {
		t.Errorf("timeouts = %s, %s, want empty for the default and 3s", cfg.Backend.Timeout, cfg.Backend.ConnectTimeout)
	}
	t.Setenv("AIO11Y_BACKEND_MAX_IDS", "")
	t.Setenv("AIO11Y_BACKEND_MAX_CONCURRENT", "8")
	if cfg, err = Load(); err != nil || cfg.Backend.MaxIDs != 0 || cfg.Backend.MaxConcurrent != 8 {
		t.Errorf("counts = %+v, %v, want empty for the default and 8", cfg, err)
	}
	for _, bad := range []string{"0", "-1", "many"} {
		t.Setenv("AIO11Y_BACKEND_MAX_IDS", bad)
		if _, err := Load(); err == nil {
			t.Errorf("AIO11Y_BACKEND_MAX_IDS=%q loaded", bad)
		}
	}
	t.Setenv("AIO11Y_BACKEND_MAX_IDS", "")
	for _, bad := range []string{"0", "0s", "-1s", "soon"} {
		t.Setenv("AIO11Y_BACKEND_CONNECT_TIMEOUT", bad)
		if _, err := Load(); err == nil {
			t.Errorf("AIO11Y_BACKEND_CONNECT_TIMEOUT=%q loaded", bad)
		}
	}
}

// TestBackendEnvDoesNotShadowBackendKeys sets AIO11Y_BACKEND, the name the
// provider used to be read from, beside the backend settings: it must neither
// hide them nor drop the defaults of the ones left unset.
func TestBackendEnvDoesNotShadowBackendKeys(t *testing.T) {
	t.Setenv("AIO11Y_BACKEND", "victoria")
	t.Setenv("AIO11Y_BACKEND_PROVIDER", "victoria")
	t.Setenv("AIO11Y_BACKEND_QUERY_URL", "http://vm-a:8427/,http://vm-b:8427")
	t.Setenv("AIO11Y_BACKEND_WRITE_URL", "http://vm-a:8427/opentelemetry")
	t.Setenv("AIO11Y_BACKEND_WRITE_USERNAME", "writer")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	b := cfg.Backend
	if b.Provider != BackendVictoria {
		t.Errorf("Provider = %q, want %q", b.Provider, BackendVictoria)
	}
	if want := []string{"http://vm-a:8427", "http://vm-b:8427"}; !slices.Equal(b.QueryURLs, want) {
		t.Errorf("QueryURLs = %q, want %q", b.QueryURLs, want)
	}
	if want := []string{"http://vm-a:8427/opentelemetry"}; !slices.Equal(b.WriteURLs, want) {
		t.Errorf("WriteURLs = %q, want %q", b.WriteURLs, want)
	}
	if b.WriteUsername != "writer" {
		t.Errorf("WriteUsername = %q, want writer", b.WriteUsername)
	}
	if b.WriteMode != WriteFailover {
		t.Errorf("WriteMode = %q, want the default %q", b.WriteMode, WriteFailover)
	}

	t.Setenv("AIO11Y_BACKEND_PROVIDER", "")
	if cfg, err = Load(); err != nil || cfg.Backend.Provider != BackendThanos {
		t.Errorf("AIO11Y_BACKEND alone = %+v, %v, want the default %q", cfg, err, BackendThanos)
	}
}

// TestTemplateVariablesLoad gives every variable conf/template-setup.env
// exports a value of its own and checks each lands in Config. A variable that
// cannot be set together with others is loaded apart, with those cleared.
func TestTemplateVariablesLoad(t *testing.T) {
	cases := map[string]struct {
		value string
		got   func(*Config) any
		want  any
		apart []string
	}{
		"AIO11Y_SERVER_PORT":                            {"18094", func(c *Config) any { return c.Server.Port }, 18094, nil},
		"AIO11Y_AUTH_TOKEN":                             {"tok", func(c *Config) any { return c.Auth.Token }, "tok", nil},
		"AIO11Y_TUMBLEBUG_BASE_URL":                     {"http://tb:1323/tumblebug/", func(c *Config) any { return c.Tumblebug.BaseURL }, "http://tb:1323/tumblebug", nil},
		"AIO11Y_TUMBLEBUG_USERNAME":                     {"tbuser", func(c *Config) any { return c.Tumblebug.Username }, "tbuser", nil},
		"AIO11Y_TUMBLEBUG_PASSWORD":                     {"tbpw", func(c *Config) any { return c.Tumblebug.Password }, "tbpw", nil},
		"AIO11Y_TUMBLEBUG_CREDENTIAL_HOLDER":            {"holder", func(c *Config) any { return c.Tumblebug.CredentialHolder }, "holder", nil},
		"AIO11Y_TUMBLEBUG_TIMEOUT":                      {"7m", func(c *Config) any { return c.Tumblebug.Timeout }, 7 * time.Minute, nil},
		"AIO11Y_DB_HOST":                                {"dbhost", func(c *Config) any { return c.DB.Host }, "dbhost", nil},
		"AIO11Y_DB_PORT":                                {"3307", func(c *Config) any { return c.DB.Port }, 3307, nil},
		"AIO11Y_DB_NAME":                                {"dbname", func(c *Config) any { return c.DB.Name }, "dbname", nil},
		"AIO11Y_DB_USER":                                {"dbuser", func(c *Config) any { return c.DB.User }, "dbuser", nil},
		"AIO11Y_DB_PASSWORD":                            {"dbpw", func(c *Config) any { return c.DB.Password }, "dbpw", nil},
		"AIO11Y_DB_CONNECT_TIMEOUT":                     {"6s", func(c *Config) any { return c.DB.ConnectTimeout }, 6 * time.Second, nil},
		"AIO11Y_DB_READ_TIMEOUT":                        {"31s", func(c *Config) any { return c.DB.ReadTimeout }, 31 * time.Second, nil},
		"AIO11Y_DB_WRITE_TIMEOUT":                       {"32s", func(c *Config) any { return c.DB.WriteTimeout }, 32 * time.Second, nil},
		"AIO11Y_BACKEND_PROVIDER":                       {"VICTORIA", func(c *Config) any { return c.Backend.Provider }, BackendVictoria, nil},
		"AIO11Y_BACKEND_QUERY_URL":                      {"http://q1, http://q2/", func(c *Config) any { return strings.Join(c.Backend.QueryURLs, ",") }, "http://q1,http://q2", nil},
		"AIO11Y_BACKEND_WRITE_URL":                      {"http://w1/", func(c *Config) any { return strings.Join(c.Backend.WriteURLs, ",") }, "http://w1", nil},
		"AIO11Y_BACKEND_WRITE_MODE":                     {"ALL", func(c *Config) any { return c.Backend.WriteMode }, WriteAll, nil},
		"AIO11Y_BACKEND_LOGS_WRITE_URL":                 {"http://l1/, http://l2", func(c *Config) any { return strings.Join(c.Backend.LogsWriteURLs, ",") }, "http://l1,http://l2", nil},
		"AIO11Y_BACKEND_TRACES_WRITE_URL":               {"http://t1/", func(c *Config) any { return strings.Join(c.Backend.TracesWriteURLs, ",") }, "http://t1", nil},
		"AIO11Y_BACKEND_TIMEOUT":                        {"45s", func(c *Config) any { return c.Backend.Timeout }, 45 * time.Second, nil},
		"AIO11Y_BACKEND_CONNECT_TIMEOUT":                {"4s", func(c *Config) any { return c.Backend.ConnectTimeout }, 4 * time.Second, nil},
		"AIO11Y_BACKEND_MAX_CONCURRENT":                 {"3", func(c *Config) any { return c.Backend.MaxConcurrent }, 3, nil},
		"AIO11Y_BACKEND_MAX_IDS":                        {"100", func(c *Config) any { return c.Backend.MaxIDs }, 100, nil},
		"AIO11Y_BACKEND_QUERY_USERNAME":                 {"reader", func(c *Config) any { return c.Backend.QueryUsername }, "reader", nil},
		"AIO11Y_BACKEND_QUERY_PASSWORD":                 {"readpw", func(c *Config) any { return c.Backend.QueryPassword }, "readpw", nil},
		"AIO11Y_BACKEND_WRITE_USERNAME":                 {"writer", func(c *Config) any { return c.Backend.WriteUsername }, "writer", nil},
		"AIO11Y_BACKEND_PARTIAL_RESPONSE":               {"true", func(c *Config) any { return c.Backend.PartialResponse }, true, nil},
		"AIO11Y_BACKEND_QUERY_BEARER_TOKEN":             {"read-token", func(c *Config) any { return c.Backend.QueryBearerToken }, "read-token", []string{"AIO11Y_BACKEND_QUERY_USERNAME", "AIO11Y_BACKEND_QUERY_PASSWORD"}},
		"AIO11Y_BACKEND_QUERY_TLS_CA_FILE":              {" /etc/aio11y/ca.pem ", func(c *Config) any { return c.Backend.QueryTLSCAFile }, "/etc/aio11y/ca.pem", nil},
		"AIO11Y_BACKEND_QUERY_TLS_INSECURE_SKIP_VERIFY": {"true", func(c *Config) any { return c.Backend.QueryTLSInsecureSkipVerify }, true, nil},
		"AIO11Y_BACKEND_WRITE_BEARER":                   {"true", func(c *Config) any { return c.Backend.WriteBearer }, true, []string{"AIO11Y_BACKEND_WRITE_USERNAME"}},
		"AIO11Y_BACKEND_WRITE_TLS_CA_FILE":              {" /etc/aio11y/write-ca.pem ", func(c *Config) any { return c.Backend.WriteTLSCAFile }, "/etc/aio11y/write-ca.pem", nil},
		"AIO11Y_BACKEND_WRITE_TLS_INSECURE_SKIP_VERIFY": {"true", func(c *Config) any { return c.Backend.WriteTLSInsecureSkipVerify }, true, nil},
		"AIO11Y_COLLECTOR_TELEMETRY_PORT":               {"8888", func(c *Config) any { return c.Collector.TelemetryPort }, 8888, nil},
		"AIO11Y_COLLECTOR_STORAGE_DIR":                  {"/srv/queue", func(c *Config) any { return c.Collector.StorageDir }, "/srv/queue", nil},
		"AIO11Y_COLLECTOR_SELF_REPORT_PORT":             {"18891", func(c *Config) any { return c.Collector.SelfReportPort }, 18891, nil},
		"AIO11Y_BACKEND_INSERT_METRICS_URL":             {"http://i1/metrics", func(c *Config) any { return strings.Join(c.Backend.InsertMetricsURLs, ",") }, "http://i1/metrics", nil},
		"AIO11Y_BACKEND_GATEWAY_CONFIG":                 {"http://g:8427|http://h:14318=/etc/g.yml", func(c *Config) any { return c.Backend.Gateways[0].Bases[1] + "=" + c.Backend.Gateways[0].File }, "http://h:14318=/etc/g.yml", nil},
		"AIO11Y_BACKEND_EXTRA_COMPONENT_URL":            {"http://compact:10902", func(c *Config) any { return strings.Join(c.Backend.ExtraComponentURLs, ",") }, "http://compact:10902", nil},
		"AIO11Y_HEALTH_INTERVAL":                        {"31s", func(c *Config) any { return c.Health.Interval }, 31 * time.Second, nil},
		"AIO11Y_HEALTH_NODE_INTERVAL":                   {"6s", func(c *Config) any { return c.Health.NodeInterval }, 6 * time.Second, nil},
		"AIO11Y_HEALTH_STALE_AFTER":                     {"91s", func(c *Config) any { return c.Health.StaleAfter }, 91 * time.Second, nil},
		"AIO11Y_HEALTH_INGEST_WINDOW":                   {"61s", func(c *Config) any { return c.Health.IngestWindow }, 61 * time.Second, nil},
		"AIO11Y_HEALTH_DROP_RATIO":                      {"0.3", func(c *Config) any { return c.Health.DropRatio }, 0.3, nil},
		"AIO11Y_HEALTH_RECOVERY_WINDOW":                 {"32s", func(c *Config) any { return c.Health.RecoveryWindow }, 32 * time.Second, nil},
		"AIO11Y_HEALTH_FORGET_AFTER":                    {"25h", func(c *Config) any { return c.Health.ForgetAfter }, 25 * time.Hour, nil},
		"AIO11Y_DEPLOY_SEMAPHORE_URL":                   {"http://sem:3000/", func(c *Config) any { return c.Deploy.SemaphoreURL }, "http://sem:3000", nil},
		"AIO11Y_DEPLOY_SEMAPHORE_TOKEN":                 {"semtok", func(c *Config) any { return c.Deploy.SemaphoreToken }, "semtok", nil},
		"AIO11Y_DEPLOY_SEMAPHORE_USERNAME":              {"semuser", func(c *Config) any { return c.Deploy.SemaphoreUsername }, "semuser", nil},
		"AIO11Y_DEPLOY_SEMAPHORE_PASSWORD":              {"sempw", func(c *Config) any { return c.Deploy.SemaphorePassword }, "sempw", nil},
		"AIO11Y_DEPLOY_SEMAPHORE_PROJECT":               {"proj", func(c *Config) any { return c.Deploy.SemaphoreProject }, "proj", nil},
		"AIO11Y_DEPLOY_PLAYBOOK_DIR":                    {"/pb", func(c *Config) any { return c.Deploy.PlaybookDir }, "/pb", nil},
		"AIO11Y_DEPLOY_TIMEOUT":                         {"20m", func(c *Config) any { return c.Deploy.Timeout }, 20 * time.Minute, nil},
		"AIO11Y_DEPLOY_PUBLIC_URL":                      {"http://aio11y:8094/", func(c *Config) any { return c.Deploy.PublicURL }, "http://aio11y:8094", nil},
		"AIO11Y_DEPLOY_BINARY_DIR":                      {"/bin/oc", func(c *Config) any { return c.Deploy.BinaryDir }, "/bin/oc", nil},
		"AIO11Y_DEPLOY_WRITE_PASSWORD":                  {"wpw", func(c *Config) any { return c.Deploy.WritePassword }, "wpw", nil},
		"AIO11Y_DEPLOY_WRITE_TOKEN":                     {"wtok", func(c *Config) any { return c.Deploy.WriteToken }, "wtok", nil},
	}

	raw, err := os.ReadFile("../../conf/template-setup.env")
	if err != nil {
		t.Fatal(err)
	}
	exported := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		name, _, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "export "), "=")
		if !ok || strings.HasPrefix(name, "#") {
			continue
		}
		exported[name] = true
	}
	for name := range exported {
		if _, ok := cases[name]; !ok {
			t.Errorf("template variable %s has no case here", name)
		}
	}
	for name := range cases {
		if !exported[name] {
			t.Errorf("case %s is not in the template", name)
		}
	}

	for name, c := range cases {
		if c.apart == nil {
			t.Setenv(name, c.value)
		}
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for name, c := range cases {
		if c.apart == nil {
			if got := c.got(cfg); got != c.want {
				t.Errorf("%s=%q: got %v, want %v", name, c.value, got, c.want)
			}
		}
	}
	for name, c := range cases {
		if c.apart == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			for _, other := range c.apart {
				t.Setenv(other, "")
			}
			t.Setenv(name, c.value)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := c.got(cfg); got != c.want {
				t.Errorf("%s=%q: got %v, want %v", name, c.value, got, c.want)
			}
		})
	}
}

func TestWriteMode(t *testing.T) {
	t.Setenv("AIO11Y_BACKEND_WRITE_MODE", "")
	cfg, err := Load()
	if err != nil || cfg.Backend.WriteMode != WriteFailover {
		t.Fatalf("unset = %+v, %v, want failover", cfg, err)
	}
	t.Setenv("AIO11Y_BACKEND_WRITE_MODE", " All ")
	if cfg, err = Load(); err != nil || cfg.Backend.WriteMode != WriteAll {
		t.Fatalf("all = %+v, %v", cfg, err)
	}
	t.Setenv("AIO11Y_BACKEND_WRITE_MODE", "round-robin")
	if _, err := Load(); err == nil {
		t.Error("an unknown write mode loaded")
	}
}

func TestBackendProvider(t *testing.T) {
	t.Setenv("AIO11Y_BACKEND_PROVIDER", "")
	cfg, err := Load()
	if err != nil || cfg.Backend.Provider != BackendThanos {
		t.Fatalf("unset = %+v, %v, want thanos", cfg, err)
	}
	// Set beside the other backend settings, the provider still reads.
	t.Setenv("AIO11Y_BACKEND_PROVIDER", "victoria")
	t.Setenv("AIO11Y_BACKEND_QUERY_URL", "http://vmauth:8427")
	if cfg, err = Load(); err != nil || cfg.Backend.Provider != BackendVictoria || len(cfg.Backend.QueryURLs) != 1 {
		t.Fatalf("victoria = %+v, %v", cfg, err)
	}
	t.Setenv("AIO11Y_BACKEND_PROVIDER", "mimir")
	if _, err := Load(); err == nil {
		t.Error("an unknown provider loaded")
	}
}
