package health

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
)

type fakeBackend struct {
	monitoring.Backend // only the methods below are called
	write              []monitoring.Endpoint
	health             monitoring.BackendHealth
	deliveries         []monitoring.Delivery
	err                error
}

func (f *fakeBackend) WriteEndpoints() []monitoring.Endpoint { return f.write }
func (f *fakeBackend) Health(context.Context) (monitoring.BackendHealth, error) {
	return f.health, nil
}
func (f *fakeBackend) Deliveries(context.Context) ([]monitoring.Delivery, error) {
	return f.deliveries, f.err
}

type fakeTargets struct{ ids []string }

func (f *fakeTargets) Select(context.Context, monitoring.Selector) ([]monitoring.Target, error) {
	out := make([]monitoring.Target, len(f.ids))
	for i, id := range f.ids {
		out[i] = monitoring.Target{EntityID: id}
	}
	return out, nil
}
func (f *fakeTargets) Lookup(context.Context, string) (monitoring.Target, error) {
	return monitoring.Target{}, monitoring.ErrTargetNotFound
}

var t0 = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

func byID(t *testing.T, s *MemStore) map[string]Row {
	t.Helper()
	rows, _ := s.Load(context.Background())
	out := map[string]Row{}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

const (
	writeA = "http://receive-1:19291/api/v1/otlp/v1/metrics"
	writeB = "http://receive-2:19291/api/v1/otlp/v1/metrics"
)

func TestCheckVMs(t *testing.T) {
	b := &fakeBackend{
		write: []monitoring.Endpoint{{URL: writeA}, {URL: writeB}},
		deliveries: []monitoring.Delivery{
			{EntityID: "a", LastSeen: map[string]time.Time{monitoring.CollectorHostmetrics: t0.Add(-20 * time.Second)},
				Writes: []monitoring.WriteDelivery{{Address: "receive-1:19291", Sent: 500}, {Address: "receive-2:19291", Failed: 50}, {Address: "other:4318", Sent: 1}}},
			{EntityID: "b", LastSeen: map[string]time.Time{monitoring.CollectorHostmetrics: t0.Add(-5 * time.Minute)}},
		},
	}
	store := &MemStore{}
	c := &Checker{Backend: b, Targets: &fakeTargets{ids: []string{"a", "b", "c"}}, Store: store, Now: func() time.Time { return t0 }}
	if err := c.CheckVMs(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := byID(t, store)
	for id, want := range map[string]monitoring.Status{
		"vm:a":                          monitoring.StatusUp,
		"vm:b":                          monitoring.StatusDown, // last sample 5m ago
		"vm:c":                          monitoring.StatusDown, // no sample at all
		LinkID("vm:a", "write:"+writeA): monitoring.StatusUp,
		LinkID("vm:a", "write:"+writeB): monitoring.StatusDown, // only failures
		"write:other:4318":              monitoring.StatusUp,   // not configured, reported by a collector
	} {
		if got := rows[id].Status; got != want {
			t.Errorf("%s = %q, want %q (%s)", id, got, want, rows[id].Reason)
		}
	}
	if _, ok := rows["write:"+writeA]; ok {
		t.Error("the VM check saved a configured write address; the node check owns those")
	}
	// The node check takes an unchecked write address' state from the sends.
	b.health = monitoring.BackendHealth{Components: []monitoring.Component{
		{ID: "write:" + writeA, Kind: monitoring.ComponentWrite, Name: writeA, Configured: true},
		{ID: "write:" + writeB, Kind: monitoring.ComponentWrite, Name: writeB, Configured: true},
	}}
	if err := c.CheckNodes(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows = byID(t, store)
	if rows["write:"+writeA].Status != monitoring.StatusUp || rows["write:"+writeB].Status != monitoring.StatusDown {
		t.Errorf("write addresses = %q, %q", rows["write:"+writeA].Status, rows["write:"+writeB].Status)
	}
	if rows["vm:a"].Source != SourceVM || rows["write:"+writeA].Source != SourceNode {
		t.Error("rows carry the wrong source")
	}
	// Each check replaces only its own rows.
	if err := c.CheckVMs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := byID(t, store)["write:"+writeA]; !ok {
		t.Error("the VM check removed the node check's row")
	}
}

func TestCheckVMsStorageDown(t *testing.T) {
	b := &fakeBackend{write: []monitoring.Endpoint{{URL: writeA}}, err: errors.New("unreachable")}
	store := &MemStore{}
	c := &Checker{Backend: b, Targets: &fakeTargets{ids: []string{"a"}}, Store: store, Now: func() time.Time { return t0 }}
	if err := c.CheckVMs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := byID(t, store)["vm:a"]; r.Status != monitoring.StatusUnknown {
		t.Errorf("vm = %q, want unknown", r.Status)
	}
	if st, _ := c.sendState("write:" + writeA); st != monitoring.StatusUnknown {
		t.Errorf("write = %q, want unknown", st)
	}
}

// nodeRun runs the node check on one data node, five seconds a step.
type nodeRun struct {
	t     *testing.T
	now   time.Time
	count float64
	b     *fakeBackend
	c     *Checker
	store *MemStore
}

const nodeID = "store:http://vmstorage-1:8482"

func newNodeRun(t *testing.T) *nodeRun {
	r := &nodeRun{t: t, now: t0, store: &MemStore{}, b: &fakeBackend{}}
	r.c = &Checker{Backend: r.b, Targets: &fakeTargets{}, Store: r.store, IngestWindow: 15 * time.Second, Now: func() time.Time { return r.now }}
	return r
}

// step advances the node's counter by perStep (healthy) or has its health
// address fail, checks, and returns its row.
func (r *nodeRun) step(perStep float64, healthy bool) Row {
	r.t.Helper()
	r.now = r.now.Add(5 * time.Second)
	r.count += perStep
	v := r.count
	comp := monitoring.Component{
		ID: nodeID, Kind: monitoring.ComponentStore, Name: "http://vmstorage-1:8482", Type: "vmstorage",
		DataNode: true, Checked: true, Status: monitoring.StatusUp, Ingested: &v,
	}
	if !healthy {
		comp.Status, comp.Reason, comp.Ingested = monitoring.StatusDown, "connection refused", nil
	}
	r.b.health = monitoring.BackendHealth{Components: []monitoring.Component{comp}}
	if err := r.c.CheckNodes(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	return byID(r.t, r.store)[nodeID]
}

func TestIngestJudgement(t *testing.T) {
	r := newNodeRun(t)
	var row Row
	for range 20 {
		row = r.step(90, true) // 18/s
	}
	if row.Status != monitoring.StatusUp || row.Detail["ingest_rate"] != "18.0/s" {
		t.Fatalf("steady node = %q %v", row.Status, row.Detail)
	}
	// Samples stop while the node still answers its health address.
	for range 4 {
		row = r.step(0, true)
	}
	if row.Status != monitoring.StatusDown || row.Reason != "no samples arriving" {
		t.Fatalf("starved node = %q %q", row.Status, row.Reason)
	}
	// A trickle well below the usual rate is not arriving either.
	for range 4 {
		row = r.step(5, true)
	}
	if row.Status != monitoring.StatusDown || !strings.Contains(row.Reason, "usually") {
		t.Fatalf("trickling node = %q %q", row.Status, row.Reason)
	}
	if len(r.c.Series()[nodeID]) == 0 {
		t.Error("no rates kept for the picture")
	}
}

func TestRecoveryVerdict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		after    float64 // per step after coming back
		contains string
	}{
		{"backfilled", 200, "filled the gap"}, // 40/s, above 1.3 x 18/s
		{"gap kept", 90, "kept the gap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNodeRun(t)
			for range 20 {
				r.step(90, true)
			}
			for range 6 {
				r.step(0, false) // cut off: its health address fails
			}
			r.count = 0 // restarted: the counter starts over
			for range 10 {
				r.step(tc.after, true)
			}
			events, _ := r.store.Events(context.Background(), 100)
			var verdict string
			for _, e := range events {
				if e.ID == nodeID && strings.HasPrefix(e.Reason, "recovery: ") {
					verdict = e.Reason
				}
			}
			if !strings.Contains(verdict, tc.contains) {
				t.Errorf("verdict = %q, want it to contain %q", verdict, tc.contains)
			}
			if row := byID(t, r.store)[nodeID]; !strings.Contains(row.Detail["last_recovery"], tc.contains) {
				t.Errorf("last_recovery = %q", row.Detail["last_recovery"])
			}
		})
	}
}

func TestMergeForget(t *testing.T) {
	prev := []Row{
		{ID: "store:a", Kind: monitoring.ComponentStore, Status: monitoring.StatusUp, Since: t0.Add(-time.Hour)},
		{ID: "store:old", Kind: monitoring.ComponentStore, Status: monitoring.StatusDown, Reason: "no longer reported", Since: t0.Add(-25 * time.Hour)},
		{ID: "relay:cfg", Kind: monitoring.ComponentRelay, Status: monitoring.StatusUp, Configured: true, Since: t0.Add(-time.Hour)},
		{ID: LinkID("x", "y"), Kind: KindLink, Status: monitoring.StatusUp, Since: t0.Add(-time.Hour)},
		{ID: "query:q", Kind: monitoring.ComponentQuery, Status: monitoring.StatusUp, Since: t0.Add(-time.Hour)},
	}
	found := []Row{{ID: "query:q", Kind: monitoring.ComponentQuery, Status: monitoring.StatusDown, Reason: "refused"}}
	rows, remove, events := merge(prev, found, t0, 24*time.Hour)
	got := map[string]Row{}
	for _, r := range rows {
		got[r.ID] = r
	}
	if r := got["store:a"]; r.Status != monitoring.StatusDown || r.Reason != "no longer reported" || !r.Since.Equal(t0) {
		t.Errorf("store gone from the listing = %+v, want down since now", r)
	}
	if r := got["query:q"]; !r.Since.Equal(t0) {
		t.Errorf("changed row since = %v, want now", r.Since)
	}
	want := map[string]bool{"store:old": true, "relay:cfg": true, LinkID("x", "y"): true}
	for _, id := range remove {
		delete(want, id)
	}
	if len(want) != 0 {
		t.Errorf("not removed: %v (removed %v)", want, remove)
	}
	if len(events) != 2 {
		t.Errorf("events = %+v, want the query and the store going down", events)
	}
}
