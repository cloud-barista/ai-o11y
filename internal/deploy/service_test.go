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
	// tracked is the job as saved when the run registered its task.
	tracked Job
	// onTrack, when set, is closed once the run has tracked its task.
	onTrack chan struct{}
	jobs    *MemStore

	// settles are what successive Settle calls answer; the last repeats.
	settles []settleAnswer
	settled []semaphore.Ref
}

type settleAnswer struct {
	res *semaphore.Settled
	err error
}

func (f *fakeRunner) Settle(_ context.Context, ref semaphore.Ref) (*semaphore.Settled, error) {
	f.settled = append(f.settled, ref)
	a := f.settles[min(len(f.settled), len(f.settles))-1]
	return a.res, a.err
}

func (f *fakeRunner) Run(ctx context.Context, spec semaphore.RunSpec) (*semaphore.RunResult, error) {
	f.spec = spec
	tok := spec.ExtraVars["aio11y_token"].(string)
	_, f.tokenOK = f.tokens.Valid([]byte(tok))
	if spec.Track != nil {
		spec.Track(semaphore.Ref{ProjectID: 1, KeyID: 2, InventoryID: 3, TaskID: 7})
		f.tracked, _ = f.jobs.Get(context.Background(), spec.ExtraVars["job_id"].(string))
		if f.onTrack != nil {
			close(f.onTrack)
		}
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return &semaphore.RunResult{TaskID: 7, Status: semaphore.StatusStopped}, ctx.Err()
		}
	}
	return &semaphore.RunResult{TaskID: 7, Status: f.status, Output: []string{"TASK [install]", "token " + tok}}, nil
}

func newService(r *fakeRunner, access AccessSource) (*Service, *MemStore) {
	jobs := &MemStore{}
	tokens := &Tokens{}
	r.tokens, r.jobs = tokens, jobs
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

func TestRunSavesWhatItRegisters(t *testing.T) {
	r := &fakeRunner{status: semaphore.StatusSuccess}
	s, _ := newService(r, fakeAccess{})
	if _, err := s.Start(context.Background(), "u1", ActionInstall); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	want := semaphore.Ref{ProjectID: 1, KeyID: 2, InventoryID: 3, TaskID: 7}
	if r.tracked.Status != JobRunning || r.tracked.Run != want || r.tracked.TaskID != 7 {
		t.Errorf("job while running = %+v, want its Semaphore refs saved", r.tracked)
	}
}

func TestRecover(t *testing.T) {
	ref := semaphore.Ref{ProjectID: 1, KeyID: 2, InventoryID: 3, TaskID: 9}
	fail := errors.New("semaphore is down")
	cases := []struct {
		name     string
		ref      semaphore.Ref
		answers  []settleAnswer
		status   string
		errHas   string
		attempts int
	}{
		{"ended in success", ref, []settleAnswer{{res: &semaphore.Settled{Status: semaphore.StatusSuccess}}}, JobSuccess, "", 1},
		{"ended in error", ref, []settleAnswer{{res: &semaphore.Settled{Status: semaphore.StatusError}}}, JobFailed, "ended error", 1},
		{"still running", ref, []settleAnswer{{res: &semaphore.Settled{Status: semaphore.StatusStopped, Stopped: true}}}, JobInterrupted, "was stopped", 1},
		{"no task yet", semaphore.Ref{ProjectID: 1, KeyID: 2}, []settleAnswer{{res: &semaphore.Settled{}}}, JobInterrupted, "before its Semaphore task started", 1},
		{"semaphore late", ref, []settleAnswer{{err: fail}, {err: fail}, {res: &semaphore.Settled{Status: semaphore.StatusSuccess}}}, JobSuccess, "", 3},
		{"semaphore never answers", ref, []settleAnswer{{err: fail}}, JobInterrupted, "key 2 and inventory 3", 4},
		{"cleanup failed", ref, []settleAnswer{{res: &semaphore.Settled{Status: semaphore.StatusSuccess, CleanupErrors: []string{"key 2: refused"}}}}, JobSuccess, "cleanup: key 2: refused", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{settles: tc.answers}
			s, jobs := newService(r, fakeAccess{})
			s.RecoverInterval, s.RecoverAttempts = time.Millisecond, 4
			left := Job{ID: "j1", TargetID: "u1", Action: ActionInstall, Status: JobRunning, TaskID: tc.ref.TaskID, Run: tc.ref, Output: []string{}, StartedAt: time.Unix(0, 0)}
			_ = jobs.Save(context.Background(), left)

			s.Recover()
			s.Wait()
			got, _ := jobs.Get(context.Background(), "j1")
			if got.Status != tc.status || got.FinishedAt == nil || !strings.Contains(got.Error, tc.errHas) {
				t.Errorf("job = %+v, want %s with error holding %q", got, tc.status, tc.errHas)
			}
			if len(r.settled) != tc.attempts || r.settled[0] != tc.ref {
				t.Errorf("settled %v, want %d calls with %+v", r.settled, tc.attempts, tc.ref)
			}
		})
	}
}

func TestRecoverKeepsTargetBusy(t *testing.T) {
	r := &fakeRunner{status: semaphore.StatusSuccess, settles: []settleAnswer{{err: errors.New("down")}, {res: &semaphore.Settled{Status: semaphore.StatusSuccess}}}}
	s, jobs := newService(r, fakeAccess{})
	s.RecoverInterval, s.RecoverAttempts = 50*time.Millisecond, 3
	_ = jobs.Save(context.Background(), Job{ID: "j1", TargetID: "u1", Status: JobRunning, Run: semaphore.Ref{ProjectID: 1, TaskID: 9}, StartedAt: time.Unix(0, 0)})

	s.Recover()
	if _, err := s.Start(context.Background(), "u1", ActionInstall); !errors.Is(err, ErrBusy) {
		t.Errorf("start while recovering = %v, want ErrBusy", err)
	}
	s.Wait()
	if _, err := s.Start(context.Background(), "u1", ActionInstall); err != nil {
		t.Errorf("start after recovering = %v", err)
	}
	s.Wait()
}

func TestRecoverLeavesJobWhenStopping(t *testing.T) {
	r := &fakeRunner{settles: []settleAnswer{{err: errors.New("down")}}}
	s, jobs := newService(r, fakeAccess{})
	ctx, cancel := context.WithCancel(context.Background())
	s.Ctx = ctx
	s.RecoverInterval, s.RecoverAttempts = time.Hour, 3
	_ = jobs.Save(context.Background(), Job{ID: "j1", TargetID: "u1", Status: JobRunning, Run: semaphore.Ref{ProjectID: 1, TaskID: 9}, StartedAt: time.Unix(0, 0)})

	s.Recover()
	cancel()
	s.Wait()
	if got, _ := jobs.Get(context.Background(), "j1"); got.Status != JobRunning {
		t.Errorf("job = %+v, want it left running for the next start", got)
	}
}

func TestStopInterruptsJob(t *testing.T) {
	r := &fakeRunner{status: semaphore.StatusSuccess, block: make(chan struct{}), onTrack: make(chan struct{})}
	s, jobs := newService(r, fakeAccess{})
	ctx, cancel := context.WithCancel(context.Background())
	s.Ctx = ctx
	j, err := s.Start(context.Background(), "u1", ActionInstall)
	if err != nil {
		t.Fatal(err)
	}
	<-r.onTrack
	cancel()
	s.Wait()
	got, _ := jobs.Get(context.Background(), j.ID)
	if got.Status != JobInterrupted || !strings.Contains(got.Error, "task 7 was stopped") || got.FinishedAt == nil {
		t.Errorf("job = %+v, want it interrupted", got)
	}
}
