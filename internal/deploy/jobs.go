package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/cloud-barista/ai-o11y/internal/deploy/semaphore"
)

// Actions a job runs, each with its playbook (deploy/ansible).
const (
	ActionInstall   = "install"
	ActionConfig    = "config"
	ActionUninstall = "uninstall"
)

// Job statuses.
const (
	JobRunning = "running"
	JobSuccess = "success"
	JobFailed  = "failed"
	// JobInterrupted is a job ai-o11y stopped following because it stopped
	// or crashed while the job ran, and whose outcome Semaphore could not
	// give: what the VM ended up with is unknown.
	JobInterrupted = "interrupted"
)

// Job is one run of a playbook against a target's VM.
type Job struct {
	ID       string
	TargetID string
	Action   string
	Status   string
	// TaskID is the Semaphore task, zero when none started.
	TaskID int
	// Run is what the job registered in Semaphore, kept while it runs so
	// that a restarted ai-o11y can end it (Service.Recover).
	Run semaphore.Ref
	// Error says why a failed job failed.
	Error string
	// Output is the end of the task log.
	Output     []string
	StartedAt  time.Time
	FinishedAt *time.Time
}

// ErrJobNotFound is returned for an unknown job.
var ErrJobNotFound = errors.New("job not found")

// JobStore keeps jobs.
type JobStore interface {
	Save(ctx context.Context, j Job) error
	Get(ctx context.Context, id string) (Job, error)
	// List returns a target's jobs, newest first, up to limit.
	List(ctx context.Context, targetID string, limit int) ([]Job, error)
	// Running returns the jobs still marked running.
	Running(ctx context.Context) ([]Job, error)
}

// jobRow is a Job in the deploy_job table.
type jobRow struct {
	ID       string `gorm:"primaryKey;size:36"`
	TargetID string `gorm:"size:256;index"`
	Action   string `gorm:"size:16"`
	Status   string `gorm:"size:16"`
	TaskID   int
	// The Semaphore project, key and inventory the job registered.
	SemaphoreProject   int
	SemaphoreKey       int
	SemaphoreInventory int
	Error              string    `gorm:"type:text"`
	Output             string    `gorm:"type:mediumtext"`
	StartedAt          time.Time `gorm:"index"`
	FinishedAt         *time.Time
}

func (jobRow) TableName() string { return "deploy_job" }

// DBStore keeps jobs in the deploy_job table.
type DBStore struct{ db *gorm.DB }

// NewDBStore creates the table when missing.
func NewDBStore(db *gorm.DB) (*DBStore, error) {
	if err := db.AutoMigrate(&jobRow{}); err != nil {
		return nil, fmt.Errorf("failed to create the deploy job table: %w", err)
	}
	return &DBStore{db: db}, nil
}

func toRow(j Job) jobRow {
	return jobRow{
		ID: j.ID, TargetID: j.TargetID, Action: j.Action, Status: j.Status, TaskID: j.TaskID,
		SemaphoreProject: j.Run.ProjectID, SemaphoreKey: j.Run.KeyID, SemaphoreInventory: j.Run.InventoryID,
		Error: j.Error, Output: strings.Join(j.Output, "\n"), StartedAt: j.StartedAt, FinishedAt: j.FinishedAt,
	}
}

func fromRow(r jobRow) Job {
	j := Job{
		ID: r.ID, TargetID: r.TargetID, Action: r.Action, Status: r.Status, TaskID: r.TaskID,
		Run:   semaphore.Ref{ProjectID: r.SemaphoreProject, KeyID: r.SemaphoreKey, InventoryID: r.SemaphoreInventory, TaskID: r.TaskID},
		Error: r.Error, Output: []string{}, StartedAt: r.StartedAt.UTC(), FinishedAt: r.FinishedAt,
	}
	if r.Output != "" {
		j.Output = strings.Split(r.Output, "\n")
	}
	return j
}

// Save implements JobStore.
func (s *DBStore) Save(ctx context.Context, j Job) error {
	r := toRow(j)
	if err := s.db.WithContext(ctx).Save(&r).Error; err != nil {
		return fmt.Errorf("failed to save job %s: %w", j.ID, err)
	}
	return nil
}

// Get implements JobStore.
func (s *DBStore) Get(ctx context.Context, id string) (Job, error) {
	var r jobRow
	err := s.db.WithContext(ctx).First(&r, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("failed to read job %s: %w", id, err)
	}
	return fromRow(r), nil
}

// List implements JobStore.
func (s *DBStore) List(ctx context.Context, targetID string, limit int) ([]Job, error) {
	var rs []jobRow
	if err := s.db.WithContext(ctx).Where("target_id = ?", targetID).Order("started_at desc").Limit(limit).Find(&rs).Error; err != nil {
		return nil, fmt.Errorf("failed to list jobs of %s: %w", targetID, err)
	}
	out := make([]Job, 0, len(rs))
	for _, r := range rs {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// Running implements JobStore.
func (s *DBStore) Running(ctx context.Context) ([]Job, error) {
	var rs []jobRow
	if err := s.db.WithContext(ctx).Where("status = ?", JobRunning).Order("started_at").Find(&rs).Error; err != nil {
		return nil, fmt.Errorf("failed to list running jobs: %w", err)
	}
	out := make([]Job, 0, len(rs))
	for _, r := range rs {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// MemStore keeps jobs in memory, for tests.
type MemStore struct {
	mu   sync.Mutex
	jobs map[string]Job
}

// Save implements JobStore.
func (m *MemStore) Save(_ context.Context, j Job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs == nil {
		m.jobs = map[string]Job{}
	}
	j.Output = append([]string(nil), j.Output...)
	m.jobs[j.ID] = j
	return nil
}

// Get implements JobStore.
func (m *MemStore) Get(_ context.Context, id string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Job{}, ErrJobNotFound
	}
	return j, nil
}

// List implements JobStore.
func (m *MemStore) List(_ context.Context, targetID string, limit int) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for _, j := range m.jobs {
		if j.TargetID == targetID {
			out = append(out, j)
		}
	}
	for i := range out {
		for k := i + 1; k < len(out); k++ {
			if out[k].StartedAt.After(out[i].StartedAt) {
				out[i], out[k] = out[k], out[i]
			}
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Running implements JobStore.
func (m *MemStore) Running(_ context.Context) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for _, j := range m.jobs {
		if j.Status == JobRunning {
			out = append(out, j)
		}
	}
	return out, nil
}
