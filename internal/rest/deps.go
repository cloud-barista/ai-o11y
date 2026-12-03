package rest

import (
	"context"

	"github.com/cloud-barista/ai-o11y/internal/deploy"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/collector"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/health"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/mapping"
)

// TargetStore is the target table: targets saved at agent install, looked up
// when querying.
type TargetStore interface {
	monitoring.Mapper
	Save(ctx context.Context, t monitoring.Target) error
	Delete(ctx context.Context, key string) error
	// SetLabels sets and removes a target's labels (mapping.LabelPrefix).
	SetLabels(ctx context.Context, key string, set map[string]string, remove []string) error
}

// AgentSecrets are what collectors write to the backend with, handed to
// install runs.
type AgentSecrets struct {
	WritePassword string
	WriteToken    string
}

// TargetSyncer brings the target table in step with the management platform.
type TargetSyncer interface {
	Sync(ctx context.Context) (mapping.SyncResult, error)
}

// Deps is what the monitoring routes run on. A nil part leaves the routes
// that need it answering 503, so the service starts with what is configured.
type Deps struct {
	Targets TargetStore
	Syncer  TargetSyncer
	// Source is the management platform adapter, used to describe a target
	// registered with its platform names only.
	Source     monitoring.TargetSource
	Catalog    monitoring.FieldCatalog
	Backend    monitoring.Backend
	Collectors []monitoring.CollectorKind
	// CollectorOptions are the deployment-wide settings of rendered collector
	// configurations.
	CollectorOptions collector.Options
	// Health is where the health check keeps what it found.
	Health health.Store
	// HealthCheck is the running health check, which holds the recent rates
	// of received samples in memory; nil when it is off.
	HealthCheck *health.Checker
	// Deploy runs the collector playbooks; nil leaves the deploy routes 503.
	Deploy *deploy.Service
	// RunTokens open the routes an install run reads (see deploy.Tokens).
	RunTokens *deploy.Tokens
	// AgentSecrets are handed to install runs.
	AgentSecrets AgentSecrets
	// CollectorBinaryDir holds the collector binaries, <platform>/aio11y-otelcol.
	CollectorBinaryDir string
}

// handler serves the monitoring routes.
type handler struct {
	Deps
}
