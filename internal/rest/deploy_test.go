package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloud-barista/ai-o11y/internal/config"
	"github.com/cloud-barista/ai-o11y/internal/deploy"
	"github.com/cloud-barista/ai-o11y/internal/deploy/semaphore"
	"github.com/cloud-barista/ai-o11y/internal/model"
	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

type okAccess struct{}

func (okAccess) Access(context.Context, monitoring.Target) (deploy.Access, error) {
	return deploy.Access{Host: "10.0.0.5", Port: 22, User: "ubuntu", PrivateKey: "KEY"}, nil
}

type okRunner struct{}

func (okRunner) Run(context.Context, semaphore.RunSpec) (*semaphore.RunResult, error) {
	return &semaphore.RunResult{TaskID: 4, Status: semaphore.StatusSuccess, Output: []string{"ok"}}, nil
}

func (okRunner) Settle(context.Context, semaphore.Ref) (*semaphore.Settled, error) {
	return &semaphore.Settled{Status: semaphore.StatusSuccess}, nil
}

func TestDeployRoutes(t *testing.T) {
	targets := fleet()
	svc := &deploy.Service{Targets: targets, Access: okAccess{}, Runner: okRunner{}, Jobs: &deploy.MemStore{}, Tokens: &deploy.Tokens{}, ServerURL: "http://aio11y:8094"}
	s := newTestServer(t, Deps{Targets: targets, Deploy: svc})

	code, body := call(t, s, http.MethodPost, "/targets/k1/agent", "")
	if code != http.StatusAccepted {
		t.Fatalf("install: %d %s", code, body)
	}
	var j model.JobInfo
	_ = json.Unmarshal([]byte(body), &j)
	svc.Wait()
	code, body = call(t, s, http.MethodGet, "/jobs/"+j.ID, "")
	if code != http.StatusOK || !strings.Contains(body, `"status":"success"`) || !strings.Contains(body, `"taskId":4`) {
		t.Errorf("job: %d %s", code, body)
	}
	if code, body := call(t, s, http.MethodGet, "/targets/k1/jobs", ""); code != http.StatusOK || !strings.Contains(body, j.ID) {
		t.Errorf("target jobs: %d %s", code, body)
	}
	if code, _ := call(t, s, http.MethodPost, "/targets/nope/agent/config", ""); code != http.StatusNotFound {
		t.Errorf("unknown target: %d", code)
	}
	if code, _ := call(t, s, http.MethodGet, "/jobs/nope", ""); code != http.StatusNotFound {
		t.Errorf("unknown job: %d", code)
	}

	code, body = call(t, s, http.MethodPatch, "/targets/k1/labels", `{"set":{"team":"a"}}`)
	if code != http.StatusOK || !strings.Contains(body, `"label.team":"a"`) {
		t.Errorf("labels: %d %s", code, body)
	}
	if code, _ := call(t, s, http.MethodPatch, "/targets/k1/labels", `{}`); code != http.StatusBadRequest {
		t.Errorf("empty labels: %d", code)
	}

	off := newTestServer(t, Deps{Targets: targets})
	if code, _ := call(t, off, http.MethodPost, "/targets/k1/agent", ""); code != http.StatusServiceUnavailable {
		t.Errorf("without deploy: %d", code)
	}
}

func TestRunTokenAuth(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "linux-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "linux-amd64", "aio11y-otelcol"), []byte("ELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	runs := &deploy.Tokens{}
	tok, _ := runs.Issue("k1")
	s := NewServer(&config.Config{Server: config.ServerConfig{Port: 8094}, Auth: config.AuthConfig{Token: "main"}}, Deps{
		Targets: fleet(), RunTokens: runs, CollectorBinaryDir: dir, AgentSecrets: AgentSecrets{WritePassword: "pw"},
	})
	do := func(method, path, token string) int {
		req := httptest.NewRequest(method, BasePath+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		s.echo.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{http.MethodGet, "/agent/secrets", tok, http.StatusOK},
		{http.MethodGet, "/targets/k1/collectorConfig", tok, http.StatusServiceUnavailable}, // passes auth; no backend here
		{http.MethodGet, "/targets/k3/collectorConfig", tok, http.StatusUnauthorized},       // another target
		{http.MethodGet, "/targets", tok, http.StatusUnauthorized},                          // not an install route
		{http.MethodGet, "/agent/secrets", "", http.StatusUnauthorized},
		{http.MethodGet, "/agent/secrets", "main", http.StatusOK},
		{http.MethodGet, "/agent/binary/linux-amd64", "", http.StatusOK}, // open
		{http.MethodGet, "/agent/binary/linux-arm64", "", http.StatusNotFound},
		{http.MethodGet, "/agent/binary/windows-amd64", "", http.StatusBadRequest},
	} {
		if got := do(tc.method, tc.path, tc.token); got != tc.want {
			t.Errorf("%s %s with %q = %d, want %d", tc.method, tc.path, tc.token, got, tc.want)
		}
	}
	runs.Revoke(tok)
	if got := do(http.MethodGet, "/agent/secrets", tok); got != http.StatusUnauthorized {
		t.Errorf("revoked token = %d", got)
	}
}
