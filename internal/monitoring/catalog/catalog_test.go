package catalog

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

func TestLoadBuiltin(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(c.Fields()); n < 100 {
		t.Fatalf("loaded %d fields, want the whole catalog", n)
	}
	f, err := c.Lookup("memory.used")
	if err != nil {
		t.Fatal(err)
	}
	if f.Unit != "By" || f.Kind != monitoring.KindGauge || f.TargetKind() != monitoring.TargetVM {
		t.Errorf("memory.used = %+v", f)
	}
	if _, err := c.Lookup("memory.bogus"); !errors.Is(err, monitoring.ErrUnknownField) {
		t.Errorf("Lookup(memory.bogus) error = %v, want ErrUnknownField", err)
	}
}

// schemaOnly is a file system with the real schema and one area file.
func schemaOnly(t *testing.T, area, body string) fstest.MapFS {
	t.Helper()
	schema, err := files.ReadFile(schemaFile)
	if err != nil {
		t.Fatal(err)
	}
	return fstest.MapFS{
		schemaFile:                 {Data: schema},
		"fields/" + area + ".yaml": {Data: []byte(body)},
	}
}

func TestLoadRejects(t *testing.T) {
	for name, tc := range map[string]struct{ area, body, want string }{
		"unquoted unit":  {"cpu", "- {name: cpu.a, area: cpu, unit: 1, kind: gauge, description: d, source: s}\n", "unit"},
		"unknown unit":   {"cpu", "- {name: cpu.a, area: cpu, unit: \"Byte\", kind: gauge, description: d, source: s}\n", "unit"},
		"brace unquoted": {"cpu", "- {name: cpu.a, area: cpu, unit: {cpu}, kind: gauge, description: d, source: s}\n", "unit"},
		"missing source": {"cpu", "- {name: cpu.a, area: cpu, unit: \"1\", kind: gauge, description: d}\n", "source"},
		"unknown key":    {"cpu", "- {name: cpu.a, area: cpu, unit: \"1\", kind: gauge, description: d, source: s, where: x}\n", "where"},
		"wrong file":     {"cpu", "- {name: memory.a, area: memory, unit: \"1\", kind: gauge, description: d, source: s}\n", "belongs in memory.yaml"},
		"duplicate":      {"cpu", "- {name: cpu.a, area: cpu, unit: \"1\", kind: gauge, description: d, source: s}\n- {name: cpu.a, area: cpu, unit: \"1\", kind: gauge, description: d, source: s}\n", "twice"},
		"bad target":     {"cpu", "- {name: cpu.a, area: cpu, unit: \"1\", kind: gauge, target: core, description: d, source: s}\n", "target"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(schemaOnly(t, tc.area, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("load error = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}
