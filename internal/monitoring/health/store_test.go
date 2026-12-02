package health

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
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
	if err := db.Exec("DELETE FROM health_status").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("DELETE FROM health_event").Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 1, 2, 3, 0, time.UTC)
	rows := []Row{
		{ID: "vm:a", Kind: monitoring.ComponentVM, Name: "a", Type: "t", Source: SourceVM, Configured: true, Status: monitoring.StatusUp, Detail: map[string]string{"queue_size": "3"}, Since: at, CheckedAt: at},
		{ID: LinkID("vm:a", "write:w"), Kind: KindLink, From: "vm:a", To: "write:w", Status: monitoring.StatusDown, Reason: "50 points failed, none sent", Since: at, CheckedAt: at},
	}
	if err := s.Apply(ctx, rows, nil, nil); err != nil {
		t.Fatal(err)
	}
	rows[0].Status = monitoring.StatusDown
	ev := Event{At: at, ID: "vm:a", Kind: monitoring.ComponentVM, Name: "a", From: monitoring.StatusUp, To: monitoring.StatusDown, Reason: "r"}
	if err := s.Apply(ctx, rows[:1], []string{rows[1].ID}, []Event{ev, ev}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != monitoring.StatusDown || got[0].Detail["queue_size"] != "3" || !got[0].Since.Equal(at) ||
		got[0].Source != SourceVM || !got[0].Configured || got[0].Type != "t" {
		t.Errorf("rows = %+v, want vm:a replaced and the link removed", got)
	}
	es, err := s.Events(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0] != ev {
		t.Errorf("events = %+v, want the newest one", es)
	}
}
