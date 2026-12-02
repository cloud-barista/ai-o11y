package deploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/cloud-barista/ai-o11y/internal/deploy/semaphore"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// Runner runs a playbook against one VM (semaphore.Client).
type Runner interface {
	Run(ctx context.Context, spec semaphore.RunSpec) (*semaphore.RunResult, error)
}

// Playbooks run per action, relative to the playbook folder.
var Playbooks = map[string]string{
	ActionInstall:   "collector-install.yml",
	ActionConfig:    "collector-config.yml",
	ActionUninstall: "collector-uninstall.yml",
}

// maxOutput is how many of a task's last log lines a job keeps.
const maxOutput = 300

// Errors Start returns.
var (
	ErrUnknownAction = errors.New("unknown action")
	// ErrBusy is returned while another job runs on the same target.
	ErrBusy = errors.New("a job is already running on the target")
)

// Service runs the collector playbooks as jobs.
type Service struct {
	Targets monitoring.Mapper
	Access  AccessSource
	Runner  Runner
	Jobs    JobStore
	Tokens  *Tokens
	// ServerURL is how a VM reaches ai-o11y: where install.sh registers,
	// fetches its configuration and downloads the collector.
	ServerURL string
	// Ctx bounds the jobs: they outlive the request that started them and
	// end with the service.
	Ctx context.Context
	Now func() time.Time

	mu      sync.Mutex
	running map[string]string // target -> job id
	wg      sync.WaitGroup
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Start runs action on the target's VM in the background and returns its job,
// running. The job is refused when the target is unknown or another job runs
// on it; reaching the VM, Semaphore and the playbook's outcome end up in the
// job.
func (s *Service) Start(ctx context.Context, targetID, action string) (Job, error) {
	if _, ok := Playbooks[action]; !ok {
		return Job{}, fmt.Errorf("%w %q", ErrUnknownAction, action)
	}
	t, err := s.Targets.Lookup(ctx, targetID)
	if err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	if s.running == nil {
		s.running = map[string]string{}
	}
	if id, ok := s.running[targetID]; ok {
		s.mu.Unlock()
		return Job{}, fmt.Errorf("%w (job %s)", ErrBusy, id)
	}
	id, err := newID()
	if err != nil {
		s.mu.Unlock()
		return Job{}, err
	}
	s.running[targetID] = id
	s.mu.Unlock()

	j := Job{ID: id, TargetID: targetID, Action: action, Status: JobRunning, Output: []string{}, StartedAt: s.now()}
	if err := s.Jobs.Save(ctx, j); err != nil {
		s.release(targetID)
		return Job{}, err
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.release(targetID)
		s.run(j, t)
	}()
	return j, nil
}

// Wait waits for the running jobs, for tests and shutdown.
func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) release(targetID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, targetID)
}

// run runs a job to its end and saves it.
func (s *Service) run(j Job, t monitoring.Target) {
	ctx := s.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	fail := func(err error) {
		j.Status, j.Error = JobFailed, err.Error()
	}
	defer func() {
		at := s.now()
		j.FinishedAt = &at
		// A job ends saved even when the service is stopping.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.Jobs.Save(sctx, j); err != nil {
			log.Error().Err(err).Str("job", j.ID).Msg("Failed to save the job's end")
		}
		log.Info().Str("job", j.ID).Str("target", j.TargetID).Str("action", j.Action).Str("status", j.Status).Msg("Deploy job ended")
	}()

	a, err := s.Access.Access(ctx, t)
	if err != nil {
		fail(fmt.Errorf("reach the VM: %w", err))
		return
	}
	token, err := s.Tokens.Issue(t.EntityID)
	if err != nil {
		fail(err)
		return
	}
	defer s.Tokens.Revoke(token)

	spec := semaphore.RunSpec{
		Name: j.Action + "-" + t.EntityID, Host: a.Host, Port: a.Port, User: a.User, PrivateKey: a.PrivateKey,
		Playbook: Playbooks[j.Action],
		ExtraVars: map[string]any{
			"aio11y_server": strings.TrimRight(s.ServerURL, "/"),
			// A run token, not ai-o11y's own (see Tokens).
			"aio11y_token": token,
			"target_id":    t.EntityID,
			"ns_id":        t.Extra["nsId"],
			"infra_id":     t.Extra["infraId"],
			"node_id":      t.Extra["nodeId"],
			"job_id":       j.ID,
		},
	}
	res, err := s.Runner.Run(ctx, spec)
	if res != nil {
		j.TaskID = res.TaskID
		out := res.Output
		if len(out) > maxOutput {
			out = out[len(out)-maxOutput:]
		}
		// The run token is revoked at the end anyway; it is kept out of the
		// job too.
		j.Output = make([]string, 0, len(out)+len(res.CleanupErrors))
		for _, line := range out {
			j.Output = append(j.Output, strings.ReplaceAll(line, token, "<redacted>"))
		}
		for _, c := range res.CleanupErrors {
			j.Output = append(j.Output, "cleanup: "+c)
		}
	}
	switch {
	case err != nil:
		fail(errors.New("run the playbook: " + strings.ReplaceAll(err.Error(), token, "<redacted>")))
	case !res.Succeeded():
		fail(fmt.Errorf("the playbook ended %s", res.Status))
	default:
		j.Status = JobSuccess
	}
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}
