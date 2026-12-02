package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/deploy/semaphore"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

type fakeTargets struct{}

func (fakeTargets) Select(context.Context, monitoring.Selector) ([]monitoring.Target, error) {
	return nil, nil
}
func (fakeTargets) Lookup(_ context.Context, id string) (monitoring.Target, error) {
	if id != "u1" {
		return monitoring.Target{}, monitoring.ErrTargetNotFound
	}
	return monitoring.Target{EntityID: "u1", Extra: map[string]string{"nsId": "ns01", "infraId": "inf01", "nodeId": "n01"}}, nil
}

type fakeAccess struct{ err error }

func (f fakeAccess) Access(context.Context, monitoring.Target) (Access, error) {
	return Access{Host: "10.0.0.5", Port: 22, User: "ubuntu", PrivateKey: "KEY"}, f.err
}

type fakeRunner struct {
	spec    semaphore.RunSpec
	status  string
	tokenOK bool
	tokens  *Tokens
	block   chan struct{}
}

func (f *fakeRunner) Run(_ context.Context, spec semaphore.RunSpec) (*semaphore.RunResult, error) {
	f.spec = spec
	tok := spec.ExtraVars["aio11y_token"].(string)
	_, f.tokenOK = f.tokens.Valid([]byte(tok))
	if f.block != nil {
		<-f.block
	}
	return &semaphore.RunResult{TaskID: 7, Status: f.status, Output: []string{"TASK [install]", "token " + tok}}, nil
}

func newService(r *fakeRunner, access AccessSource) (*Service, *MemStore) {
	jobs := &MemStore{}
	tokens := &Tokens{}
	r.tokens = tokens
	return &Service{Targets: fakeTargets{}, Access: access, Runner: r, Jobs: jobs, Tokens: tokens, ServerURL: "http://aio11y:8094/"}, jobs
}

func TestStart(t *testing.T) {
	r := &fakeRunner{status: semaphore.StatusSuccess}
	s, jobs := newService(r, fakeAccess{})
	j, err := s.Start(context.Background(), "u1", ActionInstall)
	if err != nil {
		t.Fatal(err)
	}
	s.Wait()
	got, _ := jobs.Get(context.Background(), j.ID)
	if got.Status != JobSuccess || got.TaskID != 7 || got.FinishedAt == nil {
		t.Fatalf("job = %+v", got)
	}
	if r.spec.Playbook != "collector-install.yml" || r.spec.Host != "10.0.0.5" || r.spec.ExtraVars["aio11y_server"] != "http://aio11y:8094" || r.spec.ExtraVars["node_id"] != "n01" {
		t.Errorf("spec = %+v", r.spec)
	}
	if !r.tokenOK {
		t.Error("the run token was not valid during the run")
	}
	tok := r.spec.ExtraVars["aio11y_token"].(string)
	if _, ok := s.Tokens.Valid([]byte(tok)); ok {
		t.Error("the run token outlived the run")
	}
	if strings.Contains(strings.Join(got.Output, "\n"), tok) {
		t.Error("the run token is in the job output")
	}
}

func TestStartFails(t *testing.T) {
	r := &fakeRunner{status: semaphore.StatusError}
	s, jobs := newService(r, fakeAccess{})
	j, _ := s.Start(context.Background(), "u1", ActionConfig)
	s.Wait()
	if got, _ := jobs.Get(context.Background(), j.ID); got.Status != JobFailed || !strings.Contains(got.Error, "ended") {
		t.Errorf("failed task job = %+v", got)
	}

	s, jobs = newService(&fakeRunner{}, fakeAccess{err: ErrNoAccess})
	j, _ = s.Start(context.Background(), "u1", ActionUninstall)
	s.Wait()
	if got, _ := jobs.Get(context.Background(), j.ID); got.Status != JobFailed || !strings.Contains(got.Error, "reach the VM") {
		t.Errorf("no access job = %+v", got)
	}

	if _, err := s.Start(context.Background(), "nope", ActionInstall); !errors.Is(err, monitoring.ErrTargetNotFound) {
		t.Errorf("unknown target = %v", err)
	}
	if _, err := s.Start(context.Background(), "u1", "reboot"); !errors.Is(err, ErrUnknownAction) {
		t.Errorf("unknown action = %v", err)
	}
}

func TestStartBusy(t *testing.T) {
	r := &fakeRunner{status: semaphore.StatusSuccess, block: make(chan struct{})}
	s, _ := newService(r, fakeAccess{})
	if _, err := s.Start(context.Background(), "u1", ActionInstall); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(context.Background(), "u1", ActionConfig); !errors.Is(err, ErrBusy) {
		t.Errorf("second job = %v, want ErrBusy", err)
	}
	close(r.block)
	s.Wait()
	if _, err := s.Start(context.Background(), "u1", ActionConfig); err != nil {
		t.Errorf("after the first ended = %v", err)
	}
	s.Wait()
}

func TestTokens(t *testing.T) {
	now := time.Unix(0, 0)
	tk := &Tokens{TTL: time.Minute, Now: func() time.Time { return now }}
	tok, err := tk.Issue("u1")
	if err != nil {
		t.Fatal(err)
	}
	if target, ok := tk.Valid([]byte(tok)); !ok || target != "u1" {
		t.Errorf("fresh token = %q %v", target, ok)
	}
	if _, ok := tk.Valid([]byte("x" + tok[1:])); ok {
		t.Error("a wrong token is valid")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := tk.Valid([]byte(tok)); ok {
		t.Error("an expired token is valid")
	}
}
