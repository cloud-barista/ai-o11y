// Command ai-o11y-server serves the AI-O11y monitoring control plane: it lists
// what to monitor, renders the configuration of the collectors that monitor it,
// and answers queries against the metrics backend. Samples go from the
// collectors to the backend and never through this service.
package main

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	"github.com/cloud-barista/ai-o11y/internal/config"
	"github.com/cloud-barista/ai-o11y/internal/deploy"
	"github.com/cloud-barista/ai-o11y/internal/deploy/semaphore"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/node"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promapi"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/thanos"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/victoria"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/catalog"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/collector"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/health"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/mapping"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/source/tumblebug"
	"github.com/cloud-barista/ai-o11y/internal/rest"
)

const shutdownTimeout = 10 * time.Second

// @title AI-MCMP AI-O11y Service (Prototype)
// @version 0.1.0
// @description Monitoring control plane for AI-MCMP: monitoring targets, collector configuration and metric queries over a Prometheus-family backend.
// @license.name Apache 2.0
// @license.url http://www.apache.org/licenses/LICENSE-2.0.html
// @BasePath /aio11y
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description "Bearer <token>". Required on every route but readiness and this documentation when AIO11Y_AUTH_TOKEN is set.
func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Error().Err(err).Msg("Failed to load configuration")
		os.Exit(1)
	}
	if cfg.Auth.Token == "" {
		log.Warn().Msg("AIO11Y_AUTH_TOKEN is not set: every route is open")
	}

	sources, err := newTargetSources(cfg)
	if err != nil {
		log.Error().Err(err).Msg("Failed to register target sources")
		os.Exit(1)
	}
	log.Info().Strs("targetSources", sources.Names()).Msg("Target sources registered")

	deps, err := newDeps(cfg, sources)
	if err != nil {
		log.Error().Err(err).Msg("Failed to set up monitoring")
		os.Exit(1)
	}

	// Deploy jobs outlive their requests and end with the server: a stopped
	// run stops its Semaphore task and deletes the key registered for it.
	runCtx, stopRuns := context.WithCancel(context.Background())
	defer stopRuns()
	if deps.Deploy != nil {
		deps.Deploy.Ctx = runCtx
		// Jobs a previous run left running, as after a crash.
		deps.Deploy.Recover()
	}

	server := rest.NewServer(cfg, deps)

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Start()
	}()
	rest.MarkReady()
	log.Info().Int("port", server.Port()).Str("basePath", rest.BasePath).Msg("AI-O11y server started")

	checkCtx, stopChecks := context.WithCancel(context.Background())
	defer stopChecks()
	startHealthCheck(checkCtx, cfg, deps)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil {
			log.Error().Err(err).Msg("Server stopped")
			os.Exit(1)
		}
	case sig := <-stop:
		log.Info().Str("signal", sig.String()).Msg("Shutting down")
	}

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("Failed to shut down cleanly")
		os.Exit(1)
	}
	if deps.Deploy != nil {
		// Running jobs stop their Semaphore tasks, delete what they registered
		// and save their end. Those that do not finish in time are ended by
		// Recover on the next start.
		stopRuns()
		done := make(chan struct{})
		go func() {
			deps.Deploy.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			log.Warn().Msg("Deploy jobs did not end in time; the next start ends them")
		}
	}
}

// startHealthCheck runs the health check in the background when the
// database and the metrics backend are configured; without either there is
// nothing to check against or to keep the result in.
func startHealthCheck(ctx context.Context, cfg *config.Config, deps rest.Deps) {
	if deps.HealthCheck == nil {
		log.Warn().Msg("Health check is off: it needs the database and the metrics backend")
		return
	}
	h := cfg.Health
	go deps.HealthCheck.Run(ctx, h.Interval, h.NodeInterval)
	log.Info().Dur("vmInterval", h.Interval).Dur("nodeInterval", h.NodeInterval).Dur("staleAfter", h.StaleAfter).
		Int("gatewayFiles", len(cfg.Backend.Gateways)).Msg("Health check started")
}

// newTargetSources registers the target source providers the configuration
// enables. A provider without its settings is left out rather than failing
// startup, so the service runs with whatever inventories are reachable.
func newTargetSources(cfg *config.Config) (*monitoring.Registry[monitoring.TargetSource], error) {
	sources := monitoring.NewRegistry[monitoring.TargetSource]("target source")
	if cfg.Tumblebug.BaseURL == "" {
		log.Warn().Msg("AIO11Y_TUMBLEBUG_BASE_URL is not set: CB-Tumblebug nodes are not listed")
		return sources, nil
	}
	client := tumblebug.NewClient(tumblebug.Config{
		BaseURL:          cfg.Tumblebug.BaseURL,
		Username:         cfg.Tumblebug.Username,
		Password:         cfg.Tumblebug.Password,
		CredentialHolder: cfg.Tumblebug.CredentialHolder,
		Timeout:          cfg.Tumblebug.Timeout,
	})
	if err := sources.Register(tumblebug.ProviderName, tumblebug.NewSource(client)); err != nil {
		return nil, err
	}
	return sources, nil
}

// newDeps builds what the monitoring routes run on from what is configured:
// the target table needs the database, syncing it also the management
// platform, and queries and collector configuration the metrics backend.
func newDeps(cfg *config.Config, sources *monitoring.Registry[monitoring.TargetSource]) (rest.Deps, error) {
	cat, err := catalog.Load()
	if err != nil {
		return rest.Deps{}, fmt.Errorf("built-in metric catalog: %w", err)
	}
	access, err := writeAccess(cfg.Backend)
	if err != nil {
		return rest.Deps{}, err
	}
	deps := rest.Deps{
		Catalog:    cat,
		Collectors: []monitoring.CollectorKind{collector.Hostmetrics{}, collector.NvidiaGPU{}, collector.AMDGPU{}},
		CollectorOptions: collector.Options{
			TelemetryPort:   cfg.Collector.TelemetryPort,
			SelfReportPort:  cfg.Collector.SelfReportPort,
			StorageDir:      cfg.Collector.StorageDir,
			WriteMode:       collector.WriteMode(cfg.Backend.WriteMode),
			LogsEndpoints:   writeEndpoints(cfg.Backend.LogsWriteURLs, access),
			TracesEndpoints: writeEndpoints(cfg.Backend.TracesWriteURLs, access),
		},
	}
	if src, err := sources.Get(tumblebug.ProviderName); err == nil {
		deps.Source = src
	}

	var db *gorm.DB
	if cfg.DB.Host == "" {
		log.Warn().Msg("AIO11Y_DB_HOST is not set: target routes and queries are unavailable")
	} else {
		var err error
		db, err = mapping.OpenDB(mapping.DBConfig{
			Host: cfg.DB.Host, Port: cfg.DB.Port, Name: cfg.DB.Name, User: cfg.DB.User, Password: cfg.DB.Password,
			ConnectTimeout: cfg.DB.ConnectTimeout, ReadTimeout: cfg.DB.ReadTimeout, WriteTimeout: cfg.DB.WriteTimeout,
		})
		if err != nil {
			return rest.Deps{}, err
		}
		store := mapping.NewStore(db, tumblebug.ProviderName)
		deps.Targets = store
		hs, err := health.NewDBStore(db)
		if err != nil {
			return rest.Deps{}, err
		}
		deps.Health = hs
		if deps.Source != nil {
			deps.Syncer = mapping.NewSyncer(store, deps.Source, mapping.DefaultSyncPause)
		}
	}

	b, err := newBackend(cfg, cat, access)
	if err != nil {
		return rest.Deps{}, err
	}
	if b != nil {
		deps.Backend = b
	}
	deps.AgentSecrets = rest.AgentSecrets{WritePassword: cfg.Deploy.WritePassword, WriteToken: cfg.Deploy.WriteToken}
	deps.CollectorBinaryDir = cfg.Deploy.BinaryDir
	if err := newDeploy(cfg, &deps, db); err != nil {
		return rest.Deps{}, err
	}
	if deps.Health != nil && deps.Backend != nil && deps.Targets != nil {
		h := cfg.Health
		deps.HealthCheck = &health.Checker{
			Backend: deps.Backend, Targets: deps.Targets, Store: deps.Health,
			StaleAfter: h.StaleAfter, IngestWindow: h.IngestWindow, DropRatio: h.DropRatio,
			ForgetAfter: h.ForgetAfter, RecoveryWindow: h.RecoveryWindow,
			Failover: cfg.Backend.WriteMode == config.WriteFailover,
		}
	}
	return deps, nil
}

// newBackend builds the metrics backend AIO11Y_BACKEND_PROVIDER selects, its
// write addresses written to as access says (see writeAccess). It returns nil
// when no query URL is set, leaving queries and collector configuration
// unavailable.
func newBackend(cfg *config.Config, cat monitoring.FieldCatalog, access monitoring.Endpoint) (monitoring.Backend, error) {
	bc := cfg.Backend
	if len(bc.QueryURLs) == 0 {
		log.Warn().Msg("AIO11Y_BACKEND_QUERY_URL is not set: queries and collector configuration are unavailable")
		return nil, nil
	}
	if len(bc.WriteURLs) == 0 {
		log.Warn().Msg("AIO11Y_BACKEND_WRITE_URL is not set: collector configuration is unavailable")
	}
	write := writeEndpoints(bc.WriteURLs, access)
	limits := promql.ChunkLimits{MaxIDs: bc.MaxIDs, MaxConcurrent: bc.MaxConcurrent}
	var headers map[string]string
	switch {
	case bc.QueryUsername != "":
		headers = map[string]string{"Authorization": basicAuth(bc.QueryUsername, bc.QueryPassword)}
	case bc.QueryBearerToken != "":
		headers = map[string]string{"Authorization": "Bearer " + bc.QueryBearerToken}
	}
	tlsCfg := promapi.TLS{CAFile: bc.QueryTLSCAFile, InsecureSkipVerify: bc.QueryTLSInsecureSkipVerify}
	if tlsCfg.InsecureSkipVerify {
		log.Warn().Msg("AIO11Y_BACKEND_QUERY_TLS_INSECURE_SKIP_VERIFY is on: query addresses' certificates are not verified")
	}
	switch bc.Provider {
	case config.BackendVictoria:
		return victoria.New(victoria.Config{
			QueryURLs: bc.QueryURLs, Write: write, Timeout: bc.Timeout, ConnectTimeout: bc.ConnectTimeout, Limits: limits, Headers: headers,
			TLS: tlsCfg, PartialResponse: bc.PartialResponse, InsertMetricsURLs: bc.InsertMetricsURLs, Gateways: gateways(bc.Gateways), Extras: bc.ExtraComponentURLs,
		}, cat)
	case config.BackendThanos:
		return thanos.New(thanos.Config{
			QueryURLs: bc.QueryURLs, Write: write, Timeout: bc.Timeout, ConnectTimeout: bc.ConnectTimeout, Limits: limits, Headers: headers,
			TLS: tlsCfg, PartialResponse: bc.PartialResponse, Gateways: gateways(bc.Gateways), Extras: bc.ExtraComponentURLs,
		}, cat)
	default:
		return nil, fmt.Errorf("unknown metrics backend %q", bc.Provider)
	}
}

// newDeploy turns deployment on when Semaphore is configured: it needs the
// target store (jobs are kept with it) and CB-Tumblebug, which holds the VMs'
// keys.
func newDeploy(cfg *config.Config, deps *rest.Deps, db *gorm.DB) error {
	d := cfg.Deploy
	if d.SemaphoreURL == "" {
		return nil
	}
	access, ok := deps.Source.(deploy.AccessSource)
	if db == nil || deps.Targets == nil || !ok {
		log.Warn().Msg("Deployment is off: AIO11Y_DEPLOY_SEMAPHORE_URL is set but it needs the database and CB-Tumblebug")
		return nil
	}
	jobs, err := deploy.NewDBStore(db)
	if err != nil {
		return err
	}
	deps.RunTokens = &deploy.Tokens{}
	deps.Deploy = &deploy.Service{
		Targets: deps.Targets, Access: access, Jobs: jobs, Tokens: deps.RunTokens, ServerURL: d.PublicURL,
		Runner: semaphore.NewClient(semaphore.Config{
			URL: d.SemaphoreURL, Token: d.SemaphoreToken, Username: d.SemaphoreUsername, Password: d.SemaphorePassword,
			Project: d.SemaphoreProject, PlaybookDir: d.PlaybookDir, Timeout: d.Timeout,
		}),
	}
	log.Info().Str("semaphore", d.SemaphoreURL).Str("publicURL", d.PublicURL).Msg("Deployment through Semaphore is on")
	return nil
}

// gateways are the configured gateway files as the backends take them.
func gateways(in []config.GatewayFile) []node.GatewayFile {
	out := make([]node.GatewayFile, 0, len(in))
	for _, g := range in {
		out = append(out, node.GatewayFile{Bases: g.Bases, File: g.File})
	}
	return out
}

// writeEndpoints are the write addresses urls, each written to as access
// says.
func writeEndpoints(urls []string, access monitoring.Endpoint) []monitoring.Endpoint {
	write := make([]monitoring.Endpoint, len(urls))
	for i, u := range urls {
		write[i] = access
		write[i].URL = u
	}
	return write
}

// writeAccess is how collectors write to every write address, of every
// signal, with no URL set: the write account's username or a bearer token,
// whose password or token is read on the collector's host, and the CA the
// addresses are verified against. The CA file is read here, at startup, and
// rendered into each collector configuration; one that cannot be read or holds
// no PEM certificate is an error.
func writeAccess(bc config.BackendConfig) (monitoring.Endpoint, error) {
	var access monitoring.Endpoint
	switch {
	case bc.WriteUsername != "" && bc.WriteBearer:
		return access, errors.New("AIO11Y_BACKEND_WRITE_USERNAME and _WRITE_BEARER cannot be set together")
	case bc.WriteUsername != "":
		access.BasicAuth = &monitoring.BasicAuth{Username: bc.WriteUsername, PasswordEnv: collector.WritePasswordEnv}
	case bc.WriteBearer:
		access.BearerTokenEnv = collector.WriteTokenEnv
	}
	if bc.WriteTLSCAFile == "" && !bc.WriteTLSInsecureSkipVerify {
		return access, nil
	}
	access.TLS = &monitoring.EndpointTLS{InsecureSkipVerify: bc.WriteTLSInsecureSkipVerify}
	if bc.WriteTLSInsecureSkipVerify {
		log.Warn().Msg("AIO11Y_BACKEND_WRITE_TLS_INSECURE_SKIP_VERIFY is on: collectors do not verify write addresses' certificates")
	}
	if bc.WriteTLSCAFile != "" {
		pem, err := os.ReadFile(bc.WriteTLSCAFile)
		if err != nil {
			return access, fmt.Errorf("failed to read write CA file: %w", err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(pem) {
			return access, fmt.Errorf("write CA file %s holds no PEM certificate", bc.WriteTLSCAFile)
		}
		access.TLS.CAPEM = string(pem)
	}
	return access, nil
}

// basicAuth is the Authorization header value of a basic auth account.
func basicAuth(username, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}
