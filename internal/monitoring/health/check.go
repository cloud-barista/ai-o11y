// Package health checks, on an interval, the collectors and the metrics
// storage, and keeps the state it found of each component and link in the
// database, so the health and topology routes read it without asking the
// storage. A row's Since is when its state last changed; every change is
// also kept as an event.
//
// Two checks run on their own intervals: the storage's components (short,
// so a node cut off shows within seconds) and the VMs' collectors (the
// collection interval, as a collector reports no faster). A storage
// component is judged in two steps, the same for every storage: whether it
// answers its health address, and, for one that keeps samples, whether
// samples keep arriving at it.
package health

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/cloud-barista/ai-o11y/internal/monitoring"
	"github.com/cloud-barista/ai-o11y/internal/monitoring/backend/promql"
)

// Defaults for the settings left zero.
const (
	// DefaultInterval is the VM check's: the collectors' collection interval.
	DefaultInterval = 30 * time.Second
	// DefaultNodeInterval is the storage check's.
	DefaultNodeInterval = 5 * time.Second
	// DefaultStaleAfter is three collection intervals: a collector one or two
	// collections late may only be delayed.
	DefaultStaleAfter = 90 * time.Second
	// DefaultIngestWindow is how far back the samples a node received are
	// counted for its current rate: two collection intervals, so the window
	// always holds a collection however the collectors' sends fall.
	DefaultIngestWindow = 60 * time.Second
	// DefaultDropRatio is the share of its usual rate below which samples
	// count as not arriving at a node.
	DefaultDropRatio = 0.2
	// DefaultForgetAfter is how long a component the storage stopped
	// reporting stays, down, before it is dropped.
	DefaultForgetAfter = 24 * time.Hour
	// DefaultRecoveryWindow is how long after a node comes back the samples
	// it receives are watched for the ones it missed.
	DefaultRecoveryWindow = 30 * time.Second
	// DefaultHistory is how far back the rates are kept for the picture.
	DefaultHistory = 15 * time.Minute
)

// baselineSpan is how far back a node's usual rate is taken from.
const baselineSpan = 5 * time.Minute

// Row sources: which check owns a row. A check replaces only its own rows.
const (
	SourceNode = "node"
	SourceVM   = "vm"
)

// KindLink is the kind of a row that holds a link rather than a component.
const KindLink = "link"

// Row is the state of one component or link as the last check found it.
type Row struct {
	// ID is the component's ID, or "link:" with the IDs of both ends.
	ID     string
	Kind   string
	Name   string
	Type   string
	Status monitoring.Status
	Reason string
	Detail map[string]string
	// From and To are a link's ends, by component ID.
	From, To string
	// Source is the check that owns the row (SourceNode, SourceVM).
	Source string
	// Configured rows are dropped as soon as their check stops finding them;
	// others stay, down, for ForgetAfter.
	Configured bool
	Since      time.Time
	CheckedAt  time.Time
}

// Event is a change of a component's or link's status.
type Event struct {
	At     time.Time
	ID     string
	Kind   string
	Name   string
	From   monitoring.Status
	To     monitoring.Status
	Reason string
}

// Point is a node's rate of received samples at a time. Gap marks a check
// that could not read the node's counter: the picture breaks its line there
// instead of joining the readings on either side, and the judgements skip it.
type Point struct {
	T    time.Time
	Rate float64
	Gap  bool
}

// LinkID is the row ID of the link from one component to another.
func LinkID(from, to string) string { return KindLink + ":" + from + "->" + to }

// Store keeps the rows and events.
type Store interface {
	Load(ctx context.Context) ([]Row, error)
	// Apply saves rows, replacing those with the same IDs, deletes the rows
	// with the IDs in remove, and adds events.
	Apply(ctx context.Context, rows []Row, remove []string, events []Event) error
	// Events returns the newest events, newest first, up to limit.
	Events(ctx context.Context, limit int) ([]Event, error)
}

// Checker runs the health checks.
type Checker struct {
	Backend monitoring.Backend
	Targets monitoring.Mapper
	Store   Store
	// Zero values take the defaults above.
	StaleAfter     time.Duration
	IngestWindow   time.Duration
	DropRatio      float64
	ForgetAfter    time.Duration
	RecoveryWindow time.Duration
	History        time.Duration
	// Failover says collectors use the write addresses in order, the next
	// only while the ones before it fail (the "failover" write mode): a later
	// address a collector sends nothing to is then a standby link, not a
	// broken one.
	Failover bool
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu sync.Mutex
	// counters are each component's samples-received counter readings.
	counters map[string][]reading
	// rates are each component's rates, for the picture.
	rates map[string][]Point
	// sends are what the collectors last reported sending to each write
	// address, by component ID; nil until the VM check has run.
	sends    map[string]sendCount
	sendsErr string
	// priority is each configured write address' place in the order
	// collectors use them, 0 first.
	priority map[string]int
	// writeDown are the write addresses the node check last found down.
	writeDown map[string]bool
	// recovering are the nodes that came back, watched for backfill.
	recovering map[string]recovery
	// downs are each node's usual rate and last counter reading when it went
	// down.
	downs map[string]down
	// resets are when each node's counter last started over.
	resets map[string]time.Time
	// recovered is the last recovery verdict per node.
	recovered map[string]string
}

type reading struct {
	t time.Time
	v float64
}

// sendCount adds up what collectors reported sending to one write address:
// over the window, and over the recent window when the storage had it.
type sendCount struct {
	sent, failed             float64
	recentSent, recentFailed float64
	recent                   bool
}

func (s *sendCount) add(w monitoring.WriteDelivery) {
	s.sent += w.Sent
	s.failed += w.Failed
	if w.Recent {
		s.recentSent += w.RecentSent
		s.recentFailed += w.RecentFailed
		s.recent = true
	}
}

// rate is the samples per second sent, over the recent window when known.
func (s sendCount) rate() float64 {
	if s.recent {
		return s.recentSent / promql.RecentWindow.Seconds()
	}
	return s.sent / promql.DeliveryWindow.Seconds()
}

// state is the sending's state, from the recent counts when known so a stop
// shows soon. Nothing sent recently is a standby for a later address in
// failover order, otherwise down; priority is -1 for an address ai-o11y is
// not configured with.
func (s sendCount) state(failover bool, priority int) (monitoring.Status, string) {
	if !s.recent {
		return sendStatus(s.sent, s.failed)
	}
	st, reason := sendStatus(s.recentSent, s.recentFailed)
	switch {
	case st != monitoring.StatusUnknown || priority < 0:
		return st, reason
	case failover && priority > 0:
		return monitoring.StatusStandby, standbyReason(priority)
	default:
		return monitoring.StatusDown, fmt.Sprintf("nothing sent in the last %s", promql.RecentWindow)
	}
}

func standbyReason(priority int) string {
	return fmt.Sprintf("standby: failover order %d, used while the ones before it fail", priority+1)
}

type down struct {
	usual float64
	last  reading
}

type recovery struct {
	downSince, upAt time.Time
	down
}

// Run runs both checks, each on its interval, until ctx is done. A failed
// check is logged and the next one runs on time.
func (c *Checker) Run(ctx context.Context, vmInterval, nodeInterval time.Duration) {
	if vmInterval <= 0 {
		vmInterval = DefaultInterval
	}
	if nodeInterval <= 0 {
		nodeInterval = DefaultNodeInterval
	}
	var wg sync.WaitGroup
	loop := func(interval time.Duration, check func(context.Context) error, name string) {
		defer wg.Done()
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			if err := check(ctx); err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Str("check", name).Msg("Health check failed")
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}
	wg.Add(2)
	go loop(vmInterval, c.CheckVMs, SourceVM)
	go loop(nodeInterval, c.CheckNodes, SourceNode)
	wg.Wait()
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func or[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

// CheckNodes checks the storage's components once and saves what it found.
func (c *Checker) CheckNodes(ctx context.Context) error {
	at := c.now()
	bh, err := c.Backend.Health(ctx)
	if err != nil {
		return err
	}
	var rows []Row
	c.mu.Lock()
	for _, comp := range bh.Components {
		if !comp.Checked {
			comp.Status, comp.Reason = c.sendState(comp.ID)
		}
		if comp.Detail == nil {
			comp.Detail = map[string]string{}
		}
		if rate, ok := c.record(comp.ID, at, comp.Ingested); ok {
			comp.Detail["ingest_rate"] = strconv.FormatFloat(rate, 'f', 1, 64) + "/s"
		}
		if comp.Kind == monitoring.ComponentWrite && comp.Ingested == nil {
			c.markWrite(comp.ID, at, comp.Status == monitoring.StatusDown)
		}
		if comp.DataNode && comp.Status == monitoring.StatusUp {
			if reason := c.arriving(comp.ID, at); reason != "" {
				comp.Status, comp.Reason = monitoring.StatusDown, reason
			}
		}
		if v := c.recovered[comp.ID]; v != "" {
			comp.Detail["last_recovery"] = v
		}
		rows = append(rows, Row{
			ID: comp.ID, Kind: comp.Kind, Name: comp.Name, Type: comp.Type, Status: comp.Status,
			Reason: comp.Reason, Detail: comp.Detail, Source: SourceNode, Configured: comp.Configured, CheckedAt: at,
		})
	}
	c.mu.Unlock()
	for _, l := range bh.Links {
		rows = append(rows, Row{
			ID: LinkID(l.From, l.To), Kind: KindLink, From: l.From, To: l.To, Status: l.Status,
			Reason: l.Reason, Source: SourceNode, CheckedAt: at,
		})
	}
	return c.save(ctx, SourceNode, rows, at)
}

// CheckVMs checks the VMs' collectors once and saves what it found.
func (c *Checker) CheckVMs(ctx context.Context) error {
	at := c.now()
	rows, err := c.findVMs(ctx, at)
	if err != nil {
		return err
	}
	return c.save(ctx, SourceVM, rows, at)
}

// save merges a check's rows with what it saved before and stores them,
// with the events of what changed. Recoveries of data nodes start here.
func (c *Checker) save(ctx context.Context, source string, found []Row, at time.Time) error {
	prev, err := c.Store.Load(ctx)
	if err != nil {
		return err
	}
	var own []Row
	for _, r := range prev {
		if r.Source == source {
			own = append(own, r)
		}
	}
	rows, remove, events := merge(own, found, at, or(c.ForgetAfter, DefaultForgetAfter))
	if source == SourceNode {
		c.mu.Lock()
		events = append(events, c.trackRecoveries(own, rows, at)...)
		c.mu.Unlock()
	}
	return c.Store.Apply(ctx, rows, remove, events)
}

// markWrite notes whether a write address drawn from the collectors' sends
// is down, and breaks its line at once when it is: the sends come only with
// the VM check and lag the window behind.
func (c *Checker) markWrite(id string, at time.Time, isDown bool) {
	if c.writeDown == nil {
		c.writeDown = map[string]bool{}
	}
	c.writeDown[id] = isDown
	if isDown && len(c.rates[id]) > 0 {
		keep := at.Add(-or(c.History, DefaultHistory))
		c.rates[id] = append(trimPoints(c.rates[id], keep), Point{T: at, Gap: true})
	}
}

// record keeps a component's counter reading and returns its current rate.
func (c *Checker) record(id string, at time.Time, v *float64) (float64, bool) {
	if c.counters == nil {
		c.counters, c.rates = map[string][]reading{}, map[string][]Point{}
	}
	if c.resets == nil {
		c.resets = map[string]time.Time{}
	}
	keep := at.Add(-or(c.History, DefaultHistory))
	if v == nil {
		// Only a component whose counter was read before gets a gap. A write
		// address has no counter: its series is what the collectors sent,
		// kept by the VM check.
		had := len(c.counters[id]) > 0
		c.counters[id] = trimReadings(c.counters[id], keep)
		if had {
			c.rates[id] = append(trimPoints(c.rates[id], keep), Point{T: at, Gap: true})
		}
		return 0, false
	}
	rs := append(trimReadings(c.counters[id], keep), reading{at, *v})
	// A counter that went down restarted; what came before it is not
	// comparable.
	if n := len(rs); n > 1 && rs[n-1].v < rs[n-2].v {
		rs = rs[n-1:]
		c.resets[id] = at
	}
	c.counters[id] = rs
	rate, ok := rateOver(rs, at, or(c.IngestWindow, DefaultIngestWindow))
	if ok {
		c.rates[id] = append(trimPoints(c.rates[id], keep), Point{T: at, Rate: rate})
	}
	return rate, ok
}

// rateOver is the per-second increase over the readings in the window
// ending at at, from the oldest reading in it to the newest.
func rateOver(rs []reading, at time.Time, window time.Duration) (float64, bool) {
	if len(rs) < 2 {
		return 0, false
	}
	last := rs[len(rs)-1]
	first := last
	for _, r := range rs {
		if !r.t.Before(at.Add(-window)) {
			first = r
			break
		}
	}
	if first.t.Equal(last.t) {
		first = rs[len(rs)-2]
	}
	dt := last.t.Sub(first.t).Seconds()
	if dt <= 0 {
		return 0, false
	}
	return (last.v - first.v) / dt, true
}

// usualRate is the mean of a node's rates over the baseline span before the
// current window, when there are enough of them.
func (c *Checker) usualRate(id string, at time.Time) (float64, bool) {
	window := or(c.IngestWindow, DefaultIngestWindow)
	var sum float64
	var n int
	for _, p := range c.rates[id] {
		if !p.Gap && p.T.After(at.Add(-baselineSpan)) && !p.T.After(at.Add(-window)) {
			sum += p.Rate
			n++
		}
	}
	if n < 3 {
		return 0, false
	}
	return sum / float64(n), true
}

// arriving says why samples do not count as arriving at a node, empty when
// they do or it cannot be told yet.
func (c *Checker) arriving(id string, at time.Time) string {
	pts := c.rates[id]
	if len(pts) == 0 || pts[len(pts)-1].Gap || !pts[len(pts)-1].T.Equal(at) {
		return ""
	}
	// Until the readings since the counter started cover a whole window (at
	// start, or after the node restarted), a window without a collection in
	// it says nothing.
	if rs := c.counters[id]; len(rs) == 0 || rs[0].t.After(at.Add(-or(c.IngestWindow, DefaultIngestWindow))) {
		return ""
	}
	rate := pts[len(pts)-1].Rate
	if rate <= 0 {
		return "no samples arriving"
	}
	if usual, ok := c.usualRate(id, at); ok && usual > 0 && rate < or(c.DropRatio, DefaultDropRatio)*usual {
		return fmt.Sprintf("samples arriving at %.1f/s, usually %.1f/s", rate, usual)
	}
	return ""
}

// trackRecoveries notes data nodes that went down (their usual rate and
// last counter reading) and came back, and returns the verdict events of
// those whose recovery window has passed: whether the node was sent what it
// missed or kept the gap.
//
// The verdict compares what the node received from its last reading before
// going down to now with what it usually receives: about the usual amount
// for the whole span means it was sent what it missed (a vmagent or a
// collector resending its queue), about the usual amount for the time since
// it came back only means the gap stays (a vmstorage or Receive, whose
// missed share went to the other copies). A burst right after coming back
// may land before the first reading, so rates over the recovery window
// would miss it; the counter does not. A counter that started over (the
// node restarted) counts from zero.
func (c *Checker) trackRecoveries(prev, rows []Row, at time.Time) []Event {
	if c.recovering == nil {
		c.recovering, c.downs, c.recovered = map[string]recovery{}, map[string]down{}, map[string]string{}
	}
	old := map[string]Row{}
	for _, r := range prev {
		old[r.ID] = r
	}
	for _, r := range rows {
		p, ok := old[r.ID]
		if !ok || r.Kind == KindLink || p.Status == r.Status {
			continue
		}
		switch {
		case r.Status == monitoring.StatusDown && p.Status == monitoring.StatusUp:
			u, ok := c.usualRate(r.ID, at)
			rs := c.counters[r.ID]
			if ok && len(rs) > 0 {
				c.downs[r.ID] = down{usual: u, last: rs[len(rs)-1]}
			}
		case r.Status == monitoring.StatusUp && p.Status == monitoring.StatusDown:
			if d, ok := c.downs[r.ID]; ok {
				c.recovering[r.ID] = recovery{downSince: p.Since, upAt: at, down: d}
				delete(c.downs, r.ID)
			}
		}
	}
	var events []Event
	window := or(c.RecoveryWindow, DefaultRecoveryWindow)
	names := map[string]Row{}
	for _, r := range rows {
		names[r.ID] = r
	}
	for _, id := range slices.Sorted(maps.Keys(c.recovering)) {
		rec := c.recovering[id]
		rs := c.counters[id]
		if at.Before(rec.upAt.Add(window)) || len(rs) == 0 {
			continue
		}
		delete(c.recovering, id)
		now := rs[len(rs)-1]
		received := now.v - rec.last.v
		if reset, ok := c.resets[id]; ok && reset.After(rec.last.t) {
			received = now.v
		}
		full := rec.usual * now.t.Sub(rec.last.t).Seconds()
		since := rec.usual * now.t.Sub(rec.upAt).Seconds()
		gap := rec.downSince.Format(time.RFC3339) + " to " + rec.upAt.Format(time.RFC3339)
		verdict := fmt.Sprintf("kept the gap %s: received %.0f samples since, about the usual %.0f for the time back only", gap, received, since)
		if received >= (full+since)/2 {
			verdict = fmt.Sprintf("filled the gap %s: received %.0f samples since, about the usual %.0f for the whole span", gap, received, full)
		}
		c.recovered[id] = verdict
		r := names[id]
		events = append(events, Event{At: at, ID: id, Kind: r.Kind, Name: r.Name, From: monitoring.StatusUp, To: monitoring.StatusUp, Reason: "recovery: " + verdict})
	}
	return events
}

// Series returns a copy of every component's recent rates of received
// samples, oldest first.
func (c *Checker) Series() map[string][]Point {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]Point, len(c.rates))
	for id, pts := range c.rates {
		out[id] = append([]Point(nil), pts...)
	}
	return out
}

// sendState is a write address' state from what the collectors last
// reported sending to it.
func (c *Checker) sendState(id string) (monitoring.Status, string) {
	switch s, ok := c.sends[id]; {
	case c.sends == nil && c.sendsErr == "":
		return monitoring.StatusUnknown, "no collector report read yet"
	case c.sendsErr != "":
		return monitoring.StatusUnknown, "storage did not answer: " + c.sendsErr
	case !ok:
		if p, ok := c.priority[id]; ok && c.Failover && p > 0 {
			return monitoring.StatusStandby, standbyReason(p)
		}
		return monitoring.StatusUnknown, "no collector reports sending to it"
	default:
		p, ok := c.priority[id]
		if !ok {
			p = -1
		}
		return s.state(c.Failover, p)
	}
}

// findVMs runs the VM check and returns its rows, without Since: each VM's
// collector, and its links to the write addresses it sends to.
func (c *Checker) findVMs(ctx context.Context, at time.Time) ([]Row, error) {
	stale := or(c.StaleAfter, DefaultStaleAfter)
	targets, err := c.Targets.Select(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list targets: %w", err)
	}
	deliveries, derr := c.Backend.Deliveries(ctx)

	var rows []Row
	// Write addresses, by the host and port collectors name them by.
	writes := map[string]string{}
	// The configured ones, in the order collectors use them.
	var order []string
	priority := map[string]int{}
	for i, e := range c.Backend.WriteEndpoints() {
		addr := hostPort(e.URL)
		writes[addr] = monitoring.ComponentID(monitoring.ComponentWrite, e.URL)
		order = append(order, addr)
		priority[writes[addr]] = i
	}
	prio := func(id string) int {
		if p, ok := priority[id]; ok {
			return p
		}
		return -1
	}
	sends := map[string]sendCount{}

	byID := map[string]monitoring.Delivery{}
	for _, d := range deliveries {
		byID[d.EntityID] = d
	}
	for _, t := range targets {
		name := t.Name
		if name == "" {
			name = t.EntityID
		}
		vm := Row{
			ID: monitoring.ComponentID(monitoring.ComponentVM, t.EntityID), Kind: monitoring.ComponentVM,
			Name: name, Detail: map[string]string{}, Source: SourceVM, Configured: true, CheckedAt: at,
		}
		if derr != nil {
			vm.Status, vm.Reason = monitoring.StatusUnknown, "storage did not answer: "+derr.Error()
			rows = append(rows, vm)
			continue
		}
		d := byID[t.EntityID]
		vm.Status, vm.Reason = vmStatus(d, at, stale)
		for col, ts := range d.LastSeen {
			vm.Detail["last_seen."+col] = ts.Format(time.RFC3339)
		}
		if d.QueueSize != nil {
			vm.Detail["queue_size"] = strconv.FormatFloat(*d.QueueSize, 'f', -1, 64)
		}
		if len(d.Writes) == 0 && len(d.LastSeen) > 0 {
			vm.Detail["sending"] = "not reported (collector configuration older than the health check)"
		}
		reported := map[string]bool{}
		for _, w := range d.Writes {
			id, ok := writes[w.Address]
			if !ok {
				// A collector sends to an address ai-o11y is not configured
				// with: shown, owned by this check.
				id = monitoring.ComponentID(monitoring.ComponentWrite, w.Address)
				writes[w.Address] = id
				// Configured in the sense of merge: it lives only as long as a
				// collector reports it.
				rows = append(rows, Row{
					ID: id, Kind: monitoring.ComponentWrite, Name: w.Address, Source: SourceVM, Configured: true, CheckedAt: at,
					Detail: map[string]string{"configured": "false"},
				})
			}
			s := sends[id]
			s.add(w)
			sends[id] = s
			var one sendCount
			one.add(w)
			link := Row{ID: LinkID(vm.ID, id), Kind: KindLink, From: vm.ID, To: id, Source: SourceVM, CheckedAt: at}
			link.Status, link.Reason = one.state(c.Failover, prio(id))
			rows = append(rows, link)
			reported[w.Address] = true
		}
		// A collector counts nothing for an address it never sent to, such
		// as a later one in failover order: shown as the standby it is.
		if c.Failover && len(d.Writes) > 0 {
			for i, addr := range order {
				if i == 0 || reported[addr] {
					continue
				}
				rows = append(rows, Row{
					ID: LinkID(vm.ID, writes[addr]), Kind: KindLink, From: vm.ID, To: writes[addr], Source: SourceVM, CheckedAt: at,
					Status: monitoring.StatusStandby, Reason: standbyReason(i),
				})
			}
		}
		rows = append(rows, vm)
	}
	for i := range rows {
		if rows[i].Kind == monitoring.ComponentWrite {
			rows[i].Status, rows[i].Reason = sends[rows[i].ID].state(c.Failover, prio(rows[i].ID))
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if derr != nil {
		c.sends, c.sendsErr = nil, derr.Error()
		return rows, nil
	}
	c.sends, c.sendsErr, c.priority = sends, "", priority
	// A write address with no counter of its own is drawn from what the
	// collectors sent to it; nothing while the node check finds it down.
	if c.rates == nil {
		c.counters, c.rates = map[string][]reading{}, map[string][]Point{}
	}
	keep := at.Add(-or(c.History, DefaultHistory))
	for _, id := range writes {
		if len(c.counters[id]) > 0 {
			continue
		}
		p := Point{T: at, Rate: sends[id].rate()}
		if c.writeDown[id] {
			p = Point{T: at, Gap: true}
		}
		c.rates[id] = append(trimPoints(c.rates[id], keep), p)
	}
	return rows, nil
}

// vmStatus is a VM's collector state from what the storage holds of it.
func vmStatus(d monitoring.Delivery, at time.Time, stale time.Duration) (monitoring.Status, string) {
	if len(d.LastSeen) == 0 {
		return monitoring.StatusDown, "no sample in the storage"
	}
	var newest time.Time
	for _, ts := range d.LastSeen {
		if ts.After(newest) {
			newest = ts
		}
	}
	if age := at.Sub(newest); age > stale {
		return monitoring.StatusDown, fmt.Sprintf("no sample for %s", age.Truncate(time.Second))
	}
	return monitoring.StatusUp, ""
}

// sendStatus is the state of sending from what was sent and refused.
func sendStatus(sent, failed float64) (monitoring.Status, string) {
	switch {
	case failed > 0 && sent == 0:
		return monitoring.StatusDown, fmt.Sprintf("%.0f points failed, none sent", failed)
	case failed > 0:
		return monitoring.StatusUp, fmt.Sprintf("%.0f points failed", failed)
	case sent > 0:
		return monitoring.StatusUp, ""
	default:
		return monitoring.StatusUnknown, "nothing sent in the window"
	}
}

// merge sets Since on the found rows from the previous ones, decides what
// becomes of the previous rows the check did not find, and returns the
// events of what changed (components only: a link follows its ends). A
// configured row or a link not found again is
// removed; any other component (one the storage reported, such as a Thanos
// store after --store.unhealthy-timeout) stays, down, until it has been
// gone for forget.
func merge(prev, found []Row, at time.Time, forget time.Duration) ([]Row, []string, []Event) {
	old := map[string]Row{}
	for _, r := range prev {
		old[r.ID] = r
	}
	seen := map[string]bool{}
	out := make([]Row, 0, len(found))
	var events []Event
	for _, r := range found {
		if seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		r.Since = at
		if p, ok := old[r.ID]; ok {
			if p.Status == r.Status {
				r.Since = p.Since
			} else if r.Kind != KindLink {
				events = append(events, event(r, p.Status, at))
			}
		}
		out = append(out, r)
	}
	var remove []string
	for _, id := range slices.Sorted(maps.Keys(old)) {
		if seen[id] {
			continue
		}
		p := old[id]
		if p.Configured || p.Kind == KindLink || p.Kind == monitoring.ComponentVM {
			remove = append(remove, id)
			continue
		}
		if p.Status != monitoring.StatusDown {
			events = append(events, event(Row{ID: p.ID, Kind: p.Kind, Name: p.Name, Status: monitoring.StatusDown, Reason: "no longer reported"}, p.Status, at))
			p.Since = at
		}
		if at.Sub(p.Since) >= forget {
			remove = append(remove, id)
			continue
		}
		p.Status, p.Reason, p.CheckedAt = monitoring.StatusDown, "no longer reported", at
		out = append(out, p)
	}
	return out, remove, events
}

func event(r Row, from monitoring.Status, at time.Time) Event {
	name := r.Name
	if r.Kind == KindLink {
		name = r.From + " -> " + r.To
	}
	return Event{At: at, ID: r.ID, Kind: r.Kind, Name: name, From: from, To: r.Status, Reason: r.Reason}
}

func trimReadings(rs []reading, keep time.Time) []reading {
	i := 0
	for i < len(rs) && rs[i].t.Before(keep) {
		i++
	}
	return rs[i:]
}

func trimPoints(ps []Point, keep time.Time) []Point {
	i := 0
	for i < len(ps) && ps[i].T.Before(keep) {
		i++
	}
	return ps[i:]
}

// hostPort is a URL's host and port, the port from the scheme when absent,
// as a collector names the address it sends to.
func hostPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	if u.Port() != "" {
		return u.Host
	}
	port := "80"
	if u.Scheme == "https" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port)
}
