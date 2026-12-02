// Package mapping holds the implementation of the monitoring mapping layer:
// the target table, kept in MariaDB.
package mapping

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

// Store is the Mapper over the target table. A target is saved when its agent
// is installed and kept in step with the platform by a Syncer, so queries
// resolve targets from the table and never call the platform.
type Store struct {
	db       *gorm.DB
	platform string
	now      func() time.Time
}

var _ monitoring.Mapper = (*Store)(nil)

// NewStore returns a Store over db for the targets of the named management
// platform adapter.
func NewStore(db *gorm.DB, platform string) *Store {
	return &Store{db: db, platform: platform, now: func() time.Time { return time.Now().UTC() }}
}

// LabelPrefix starts the attributes users set (SetLabels) rather than the
// platform: a Save, which writes the platform's description, keeps them.
const LabelPrefix = "label."

// Save stores t as the platform describes it now, replacing what was stored
// for its key, except the labels users set (LabelPrefix) that t does not
// name. The time it was first saved is kept.
func (s *Store) Save(ctx context.Context, t monitoring.Target) error {
	if err := t.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidTarget, err)
	}
	if err := fits(t); err != nil {
		return err
	}
	now := s.now()
	row := targetRow{
		EntityID: t.EntityID, Platform: s.platform, Kind: t.Kind, Name: t.Name,
		Provider: t.Provider, Region: t.Region, OS: t.OS, GPUCount: t.GPUCount, GPUModel: t.GPUModel,
		RegisteredAt: now, UpdatedAt: now,
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "entity_id"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"platform", "kind", "name", "provider", "region", "os", "gpu_count", "gpu_model", "updated_at",
			}),
		}).Create(&row).Error; err != nil {
			return fmt.Errorf("failed to save target %q: %w", t.EntityID, err)
		}
		var given []string
		for k := range t.Extra {
			if strings.HasPrefix(k, LabelPrefix) {
				given = append(given, k)
			}
		}
		del := tx.Where("entity_id = ?", t.EntityID)
		if len(given) > 0 {
			del = del.Where("attr NOT LIKE ? OR attr IN ?", LabelPrefix+"%", given)
		} else {
			del = del.Where("attr NOT LIKE ?", LabelPrefix+"%")
		}
		if err := del.Delete(&attributeRow{}).Error; err != nil {
			return fmt.Errorf("failed to replace attributes of target %q: %w", t.EntityID, err)
		}
		if attrs := attributeRows(t); len(attrs) > 0 {
			if err := tx.Create(&attrs).Error; err != nil {
				return fmt.Errorf("failed to save attributes of target %q: %w", t.EntityID, err)
			}
		}
		return nil
	})
}

// SetLabels sets and removes users' labels of the target with key, by their
// names without LabelPrefix. The target must be stored.
func (s *Store) SetLabels(ctx context.Context, key string, set map[string]string, remove []string) error {
	for k, v := range set {
		name := LabelPrefix + k
		if k == "" || utf8.RuneCountInString(name) > maxKey || v == "" || utf8.RuneCountInString(v) > maxLong {
			return fmt.Errorf("%w: label %q must be named, up to %d characters with its prefix, and its value 1 to %d", ErrInvalidTarget, k, maxKey, maxLong)
		}
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&targetRow{}).Where("entity_id = ?", key).Count(&n).Error; err != nil {
			return fmt.Errorf("failed to read target %q: %w", key, err)
		}
		if n == 0 {
			return fmt.Errorf("target %q: %w", key, monitoring.ErrTargetNotFound)
		}
		names := make([]string, 0, len(set)+len(remove))
		for k := range set {
			names = append(names, LabelPrefix+k)
		}
		for _, k := range remove {
			names = append(names, LabelPrefix+k)
		}
		if len(names) > 0 {
			if err := tx.Where("entity_id = ? AND attr IN ?", key, names).Delete(&attributeRow{}).Error; err != nil {
				return fmt.Errorf("failed to replace labels of target %q: %w", key, err)
			}
		}
		rows := make([]attributeRow, 0, len(set))
		for _, k := range slices.Sorted(maps.Keys(set)) {
			rows = append(rows, attributeRow{EntityID: key, Attr: LabelPrefix + k, Value: set[k]})
		}
		if len(rows) > 0 {
			if err := tx.Create(&rows).Error; err != nil {
				return fmt.Errorf("failed to save labels of target %q: %w", key, err)
			}
		}
		return tx.Model(&targetRow{}).Where("entity_id = ?", key).Update("updated_at", s.now()).Error
	})
}

// Delete removes the target with key and its attributes. Deleting a key that
// is not stored is not an error.
func (s *Store) Delete(ctx context.Context, key string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("entity_id = ?", key).Delete(&attributeRow{}).Error; err != nil {
			return fmt.Errorf("failed to delete attributes of target %q: %w", key, err)
		}
		if err := tx.Where("entity_id = ?", key).Delete(&targetRow{}).Error; err != nil {
			return fmt.Errorf("failed to delete target %q: %w", key, err)
		}
		return nil
	})
}

// ErrInvalidTarget wraps a target the table cannot hold as it is.
var ErrInvalidTarget = errors.New("invalid target")

// Column sizes of the target table (db.go).
const (
	maxKey   = 64
	maxShort = 32
	maxMid   = 64
	maxLong  = 255
)

// fits reports a field longer than its column, which the database would
// refuse or cut, leaving a key that no longer finds its row.
func fits(t monitoring.Target) error {
	for _, f := range []struct {
		name, value string
		max         int
	}{
		{"key", t.EntityID, maxKey}, {"kind", t.Kind, maxShort}, {"os", t.OS, maxShort},
		{"name", t.Name, maxLong}, {"provider", t.Provider, maxMid}, {"region", t.Region, maxMid},
		{"gpuModel", t.GPUModel, maxLong},
	} {
		if utf8.RuneCountInString(f.value) > f.max {
			return fmt.Errorf("%w: %s is longer than %d characters", ErrInvalidTarget, f.name, f.max)
		}
	}
	for k, v := range t.Extra {
		if utf8.RuneCountInString(k) > maxKey || utf8.RuneCountInString(v) > maxLong {
			return fmt.Errorf("%w: attribute %q is longer than %d characters or its value than %d", ErrInvalidTarget, k, maxKey, maxLong)
		}
	}
	return nil
}

// Select implements monitoring.Mapper with the (attr, value) index: a target
// matches when it has a row for every condition.
func (s *Store) Select(ctx context.Context, sel monitoring.Selector) ([]monitoring.Target, error) {
	db := s.db.WithContext(ctx)
	var keys []string
	if len(sel) == 0 {
		if err := db.Model(&targetRow{}).Order("entity_id").Pluck("entity_id", &keys).Error; err != nil {
			return nil, fmt.Errorf("failed to list targets: %w", err)
		}
	} else {
		var conds []string
		var args []any
		for _, attr := range slices.Sorted(maps.Keys(sel)) {
			conds = append(conds, "(attr = ? AND value = ?)")
			args = append(args, attr, sel[attr])
		}
		if err := db.Model(&attributeRow{}).
			Where(strings.Join(conds, " OR "), args...).
			Group("entity_id").Having("COUNT(*) = ?", len(sel)).
			Order("entity_id").Pluck("entity_id", &keys).Error; err != nil {
			return nil, fmt.Errorf("failed to select targets: %w", err)
		}
	}
	return s.load(db, keys)
}

// Lookup implements monitoring.Mapper.
func (s *Store) Lookup(ctx context.Context, key string) (monitoring.Target, error) {
	targets, err := s.load(s.db.WithContext(ctx), []string{key})
	if err != nil {
		return monitoring.Target{}, err
	}
	if len(targets) == 0 {
		return monitoring.Target{}, fmt.Errorf("target %q: %w", key, monitoring.ErrTargetNotFound)
	}
	return targets[0], nil
}

// Keys returns the key of every stored target, for syncing with the
// platform.
func (s *Store) Keys(ctx context.Context) ([]string, error) {
	var keys []string
	if err := s.db.WithContext(ctx).Model(&targetRow{}).Order("entity_id").Pluck("entity_id", &keys).Error; err != nil {
		return nil, fmt.Errorf("failed to list target keys: %w", err)
	}
	return keys, nil
}

// load reads the targets with keys, in key order.
func (s *Store) load(db *gorm.DB, keys []string) ([]monitoring.Target, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var rows []targetRow
	if err := db.Where("entity_id IN ?", keys).Order("entity_id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("failed to read targets: %w", err)
	}
	var attrs []attributeRow
	if err := db.Where("entity_id IN ?", keys).Find(&attrs).Error; err != nil {
		return nil, fmt.Errorf("failed to read target attributes: %w", err)
	}
	byKey := map[string][]attributeRow{}
	for _, a := range attrs {
		byKey[a.EntityID] = append(byKey[a.EntityID], a)
	}
	out := make([]monitoring.Target, 0, len(rows))
	for _, r := range rows {
		out = append(out, targetFromRows(r, byKey[r.EntityID]))
	}
	return out, nil
}

// commonAttrs are the attribute names of the common fields, which have their
// own columns; every other attribute is a platform attribute.
var commonAttrs = map[string]bool{
	monitoring.AttrKind: true, monitoring.AttrName: true, monitoring.AttrProvider: true,
	monitoring.AttrRegion: true, monitoring.AttrOS: true, monitoring.AttrGPUCount: true,
	monitoring.AttrGPUModel: true,
}

func attributeRows(t monitoring.Target) []attributeRow {
	attrs := t.Attributes()
	rows := make([]attributeRow, 0, len(attrs))
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		rows = append(rows, attributeRow{EntityID: t.EntityID, Attr: name, Value: attrs[name]})
	}
	return rows
}

func targetFromRows(r targetRow, attrs []attributeRow) monitoring.Target {
	t := monitoring.Target{
		EntityID: r.EntityID, Kind: r.Kind, Name: r.Name, Provider: r.Provider,
		Region: r.Region, OS: r.OS, GPUCount: r.GPUCount, GPUModel: r.GPUModel,
	}
	for _, a := range attrs {
		if commonAttrs[a.Attr] {
			continue
		}
		if t.Extra == nil {
			t.Extra = map[string]string{}
		}
		t.Extra[a.Attr] = a.Value
	}
	return t
}
