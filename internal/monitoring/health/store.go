package health

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// statusRow is a Row in the health_status table.
type statusRow struct {
	ID         string `gorm:"primaryKey;type:varchar(512) COLLATE utf8mb4_bin"`
	Kind       string `gorm:"size:16;not null;index"`
	Name       string `gorm:"size:512"`
	Type       string `gorm:"size:32"`
	Source     string `gorm:"size:8;index"`
	Configured bool
	Status     string `gorm:"size:16;not null"`
	Reason     string `gorm:"type:text"`
	Detail     string `gorm:"type:text"`
	FromID     string `gorm:"column:from_id;size:512"`
	ToID       string `gorm:"column:to_id;size:512"`
	Since      time.Time
	CheckedAt  time.Time
}

func (statusRow) TableName() string { return "health_status" }

// eventRow is an Event in the health_event table.
type eventRow struct {
	Seq         uint64    `gorm:"primaryKey;autoIncrement"`
	At          time.Time `gorm:"index"`
	ComponentID string    `gorm:"size:512;index"`
	Kind        string    `gorm:"size:16"`
	Name        string    `gorm:"size:1024"`
	FromStatus  string    `gorm:"size:16"`
	ToStatus    string    `gorm:"size:16"`
	Reason      string    `gorm:"type:text"`
}

func (eventRow) TableName() string { return "health_event" }

// DBStore keeps the rows in the health_status table.
type DBStore struct{ db *gorm.DB }

// NewDBStore creates the table when missing and returns the store.
func NewDBStore(db *gorm.DB) (*DBStore, error) {
	if err := db.AutoMigrate(&statusRow{}, &eventRow{}); err != nil {
		return nil, fmt.Errorf("failed to create the health table: %w", err)
	}
	return &DBStore{db: db}, nil
}

// Load returns every row.
func (s *DBStore) Load(ctx context.Context) ([]Row, error) {
	var rs []statusRow
	if err := s.db.WithContext(ctx).Order("id").Find(&rs).Error; err != nil {
		return nil, fmt.Errorf("failed to read health rows: %w", err)
	}
	out := make([]Row, 0, len(rs))
	for _, r := range rs {
		row := Row{
			ID: r.ID, Kind: r.Kind, Name: r.Name, Type: r.Type, Status: monitoring.Status(r.Status), Reason: r.Reason,
			From: r.FromID, To: r.ToID, Source: r.Source, Configured: r.Configured,
			Since: r.Since.UTC(), CheckedAt: r.CheckedAt.UTC(),
		}
		if r.Detail != "" {
			if err := json.Unmarshal([]byte(r.Detail), &row.Detail); err != nil {
				return nil, fmt.Errorf("health row %s detail: %w", r.ID, err)
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// Apply saves rows, deletes the rows with the IDs in remove and adds events,
// in one transaction.
func (s *DBStore) Apply(ctx context.Context, rows []Row, remove []string, events []Event) error {
	rs := make([]statusRow, 0, len(rows))
	for _, r := range rows {
		var detail string
		if len(r.Detail) > 0 {
			b, err := json.Marshal(r.Detail)
			if err != nil {
				return err
			}
			detail = string(b)
		}
		rs = append(rs, statusRow{
			ID: r.ID, Kind: r.Kind, Name: r.Name, Type: r.Type, Status: string(r.Status), Reason: r.Reason, Detail: detail,
			FromID: r.From, ToID: r.To, Source: r.Source, Configured: r.Configured, Since: r.Since, CheckedAt: r.CheckedAt,
		})
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(remove) > 0 {
			if err := tx.Where("id IN ?", remove).Delete(&statusRow{}).Error; err != nil {
				return fmt.Errorf("failed to delete health rows: %w", err)
			}
		}
		if len(rs) > 0 {
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(rs, 200).Error; err != nil {
				return fmt.Errorf("failed to save health rows: %w", err)
			}
		}
		if len(events) == 0 {
			return nil
		}
		es := make([]eventRow, 0, len(events))
		for _, e := range events {
			es = append(es, eventRow{
				At: e.At, ComponentID: e.ID, Kind: e.Kind, Name: e.Name,
				FromStatus: string(e.From), ToStatus: string(e.To), Reason: e.Reason,
			})
		}
		if err := tx.CreateInBatches(es, 200).Error; err != nil {
			return fmt.Errorf("failed to save health events: %w", err)
		}
		return nil
	})
}

// Events returns the newest events, newest first, up to limit.
func (s *DBStore) Events(ctx context.Context, limit int) ([]Event, error) {
	var es []eventRow
	if err := s.db.WithContext(ctx).Order("seq desc").Limit(limit).Find(&es).Error; err != nil {
		return nil, fmt.Errorf("failed to read health events: %w", err)
	}
	out := make([]Event, 0, len(es))
	for _, e := range es {
		out = append(out, Event{
			At: e.At.UTC(), ID: e.ComponentID, Kind: e.Kind, Name: e.Name,
			From: monitoring.Status(e.FromStatus), To: monitoring.Status(e.ToStatus), Reason: e.Reason,
		})
	}
	return out, nil
}

// MemStore keeps the rows in memory, for tests.
type MemStore struct {
	mu     sync.Mutex
	rows   map[string]Row
	events []Event
}

// Load returns every row.
func (m *MemStore) Load(context.Context) ([]Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Row, 0, len(m.rows))
	for _, r := range m.rows {
		out = append(out, r)
	}
	return out, nil
}

// Apply saves rows, deletes those in remove and adds events.
func (m *MemStore) Apply(_ context.Context, rows []Row, remove []string, events []Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]Row{}
	}
	for _, id := range remove {
		delete(m.rows, id)
	}
	for _, r := range rows {
		m.rows[r.ID] = r
	}
	m.events = append(m.events, events...)
	return nil
}

// Events returns the newest events, newest first, up to limit.
func (m *MemStore) Events(_ context.Context, limit int) ([]Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Event
	for i := len(m.events) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.events[i])
	}
	return out, nil
}
