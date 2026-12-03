package deploy

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/deploy/semaphore"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/mapping"
)

// TestDBStore runs against the MariaDB named by AIO11Y_TEST_DB_*, as the
// mapping tests do; without AIO11Y_TEST_DB_HOST it is skipped.
func TestDBStore(t *testing.T) {
	host := os.Getenv("AIO11Y_TEST_DB_HOST")
	if host == "" {
		t.Skip("AIO11Y_TEST_DB_HOST is not set")
	}
	port, _ := strconv.Atoi(os.Getenv("AIO11Y_TEST_DB_PORT"))
	if port == 0 {
		port = 3306
	}
	db, err := mapping.OpenDB(mapping.DBConfig{
		Host: host, Port: port, Name: os.Getenv("AIO11Y_TEST_DB_NAME"),
		User: os.Getenv("AIO11Y_TEST_DB_USER"), Password: os.Getenv("AIO11Y_TEST_DB_PASSWORD"),
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewDBStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("DELETE FROM deploy_job").Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	j := Job{ID: "j1", TargetID: "u1", Action: ActionInstall, Status: JobRunning, Output: []string{}, StartedAt: at}
	if err := s.Save(ctx, j); err != nil {
		t.Fatal(err)
	}
	end := at.Add(time.Minute)
	j.Status, j.TaskID, j.Output, j.FinishedAt = JobSuccess, 3, []string{"a", "b"}, &end
	if err := s.Save(ctx, j); err != nil {
		t.Fatal(err)
	}
	ref := semaphore.Ref{ProjectID: 1, KeyID: 2, InventoryID: 3, TaskID: 4}
	_ = s.Save(ctx, Job{ID: "j2", TargetID: "u1", Action: ActionConfig, Status: JobRunning, TaskID: 4, Run: ref, StartedAt: at.Add(time.Hour)})
	running, err := s.Running(ctx)
	if err != nil || len(running) != 1 || running[0].ID != "j2" || running[0].Run != ref {
		t.Fatalf("running = %+v, %v, want j2 with its Semaphore refs", running, err)
	}
	got, err := s.Get(ctx, "j1")
	if err != nil || got.Status != JobSuccess || got.TaskID != 3 || len(got.Output) != 2 || got.FinishedAt == nil {
		t.Fatalf("job = %+v, %v", got, err)
	}
	list, _ := s.List(ctx, "u1", 10)
	if len(list) != 2 || list[0].ID != "j2" {
		t.Errorf("list = %+v, want newest first", list)
	}
	if _, err := s.Get(ctx, "none"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("missing job = %v", err)
	}
}
