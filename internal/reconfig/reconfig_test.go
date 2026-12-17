// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package reconfig

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/discovery"
	"github.com/eclipse-basyx/basyx-datalink/internal/events"
	"github.com/eclipse-basyx/basyx-datalink/internal/members"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/telemetrytest"
)

// fake is a repository of AIMCs: each AIMC has one plan whose fingerprint
// is the AIMC ID and its version, and which reads the AIMC and the AIDs.
type fake struct {
	mu       sync.Mutex
	version  map[string]int
	reads    map[string][]string
	uses     map[string][]string
	down     bool
	unread   []string // AIMCs whose submodels All can not read
	all, one []string // calls, for the test
	block    chan struct{}
	blockOne chan struct{}
	delay    time.Duration // of All
}

func (f *fake) plans(id string) []plan.Plan {
	if f.version[id] == 0 {
		return nil
	}
	return []plan.Plan{{ID: id + "#0", Fingerprint: id + "@" + string(rune('0'+f.version[id])),
		Reads: append([]string{id}, f.reads[id]...), Uses: f.uses[id]}}
}

func (f *fake) All(ctx context.Context, owns func(string) bool) (map[string][]plan.Plan, error) {
	time.Sleep(f.delay)
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.all = append(f.all, "all")
	if f.down {
		return nil, errors.New("down")
	}
	out := map[string][]plan.Plan{}
	for id := range f.version {
		if p := f.plans(id); p != nil && !slices.Contains(f.unread, id) && owns(id) {
			out[id] = p
		}
	}
	if f.unread != nil {
		return out, &discovery.Unreadable{AIMCs: f.unread, Err: errors.New("down")}
	}
	return out, nil
}

func (f *fake) One(ctx context.Context, id string) ([]plan.Plan, error) {
	if f.blockOne != nil {
		select {
		case <-f.blockOne:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.one = append(f.one, id)
	if f.down {
		return nil, errors.New("down")
	}
	return f.plans(id), nil
}

func (f *fake) set(id string, version int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version[id] = version
}

type harness struct {
	t       *testing.T
	f       *fake
	in      chan events.Event
	lost    chan struct{}
	mu      sync.Mutex
	applied [][]string // fingerprints per Apply
	trigger []string   // submodel/event per Trigger
	cancel  context.CancelFunc
	done    chan struct{}
	loop    *Loop
}

func start(t *testing.T, f *fake) *harness { return startWith(t, f, time.Hour) }

func startWith(t *testing.T, f *fake, resync time.Duration) *harness {
	return startAs(t, f, resync, members.Single("datalink"))
}

func startAs(t *testing.T, f *fake, resync time.Duration, m members.Set) *harness {
	h := &harness{t: t, f: f, in: make(chan events.Event, 16), lost: make(chan struct{}, 1), done: make(chan struct{})}
	l := &Loop{
		Load:    f,
		Members: m,
		Apply: func(_ context.Context, plans []plan.Plan) {
			var fps []string
			for _, p := range plans {
				fps = append(fps, p.Fingerprint)
			}
			h.mu.Lock()
			h.applied = append(h.applied, fps)
			h.mu.Unlock()
		},
		Resync:   resync,
		Debounce: 20 * time.Millisecond,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Trigger: func(submodel, cause string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.trigger = append(h.trigger, submodel+"/"+cause)
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.loop = cancel, l
	go func() { l.Run(ctx, h.in, h.lost); close(h.done) }()
	t.Cleanup(func() { cancel(); <-h.done })
	return h
}

// wait waits until Apply has been called n times and gives the last plans.
func (h *harness) wait(n int) []string {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		if len(h.applied) >= n {
			last := h.applied[len(h.applied)-1]
			h.mu.Unlock()
			return last
		}
		h.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	h.t.Fatalf("Apply was not called %d times", n)
	return nil
}

// quiet checks that Apply was called no more than n times after a while.
func (h *harness) quiet(n int) {
	h.t.Helper()
	time.Sleep(100 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.applied) != n {
		h.t.Fatalf("Apply was called %d times, want %d: %v", len(h.applied), n, h.applied)
	}
}

// waitAll waits until the loop has run n full discoveries.
func (h *harness) waitAll(n int) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for all, _ := h.calls(); len(all) < n; all, _ = h.calls() {
		if time.Now().After(deadline) {
			h.t.Fatalf("%d discoveries, want %d", len(all), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func (h *harness) calls() (all, one []string) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	return slices.Clone(h.f.all), slices.Clone(h.f.one)
}

func newFake() *fake {
	return &fake{
		version: map[string]int{"urn:aimc:a": 1, "urn:aimc:b": 1},
		reads:   map[string][]string{"urn:aimc:a": {"urn:aid:1"}, "urn:aimc:b": {"urn:aid:2"}},
		uses:    map[string][]string{"urn:aimc:a": {"urn:operational-data"}},
	}
}

func TestEventForAnAIMCRecompilesOnlyIt(t *testing.T) {
	f := newFake()
	h := start(t, f)
	if got := h.wait(1); !slices.Equal(got, []string{"urn:aimc:a@1", "urn:aimc:b@1"}) {
		t.Fatalf("first discovery %v", got)
	}
	f.set("urn:aimc:a", 2)
	h.in <- events.Event{ID: "1", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	if got := h.wait(2); !slices.Equal(got, []string{"urn:aimc:a@2", "urn:aimc:b@1"}) {
		t.Fatalf("after the event %v", got)
	}
	if all, one := h.calls(); len(all) != 1 || !slices.Equal(one, []string{"urn:aimc:a"}) {
		t.Fatalf("calls %v %v", all, one)
	}
}

// TestUnreadableAIMCKeepsItsPlans: an AIMC whose submodels can not be read
// keeps its running plans, the others are applied, and the discovery is
// retried sooner. At the start, the others run.
func TestUnreadableAIMCKeepsItsPlans(t *testing.T) {
	f := newFake()
	h := startWith(t, f, time.Hour)
	h.wait(1)
	f.mu.Lock()
	f.version["urn:aimc:a"], f.version["urn:aimc:b"], f.unread = 2, 2, []string{"urn:aimc:a"}
	f.mu.Unlock()
	h.lost <- struct{}{}
	if got := h.wait(2); !slices.Equal(got, []string{"urn:aimc:a@1", "urn:aimc:b@2"}) {
		t.Fatalf("after a partial discovery %v", got)
	}
	h.waitAll(3) // retried after 1s, not after the resync of an hour
	f.mu.Lock()
	f.unread = nil
	f.mu.Unlock()
	h.waitAll(4)
	if got := h.wait(4); !slices.Equal(got, []string{"urn:aimc:a@2", "urn:aimc:b@2"}) {
		t.Fatalf("once readable %v", got)
	}

	g := newFake()
	g.unread = []string{"urn:aimc:a"}
	if got := start(t, g).wait(1); !slices.Equal(got, []string{"urn:aimc:b@1"}) {
		t.Fatalf("at the start %v", got)
	}
}

func TestEventForAnAIDRecompilesItsAIMCs(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	h.in <- events.Event{ID: "1", Subject: "urn:aid:2"}
	h.wait(2)
	if _, one := h.calls(); !slices.Equal(one, []string{"urn:aimc:b"}) {
		t.Fatalf("recompiled %v, want urn:aimc:b", one)
	}
}

func TestOtherEventsAndDuplicatesAreDropped(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	// A sink submodel that DataLink writes to, and a new submodel that is
	// no AIMC.
	h.in <- events.Event{ID: "1", Subject: "urn:operational-data"}
	h.in <- events.Event{ID: "2", Subject: "urn:other", SemanticID: "https://example.com/nameplate"}
	h.quiet(1)
	h.in <- events.Event{ID: "3", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	h.wait(2)
	h.in <- events.Event{ID: "3", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	h.quiet(2)
}

// TestEventLag: each event with a time since the start counts its lag once.
func TestEventLag(t *testing.T) {
	lags := func() float64 { return telemetrytest.Value(t, "datalink.event.lag") }
	base := lags()
	f := newFake()
	h := start(t, f)
	h.wait(1)
	h.in <- events.Event{ID: "1", Subject: "urn:other", Time: time.Now()}
	h.in <- events.Event{ID: "1", Subject: "urn:other", Time: time.Now()}                   // a duplicate
	h.in <- events.Event{ID: "3", Subject: "urn:other", Time: time.Now().Add(-time.Minute)} // replayed from before the start
	h.in <- events.Event{ID: "2", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}       // without a time
	h.wait(2)
	if n := lags() - base; n != 1 {
		t.Fatalf("%v lags, want 1", n)
	}
}

func TestEventsAreDebounced(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	for i := range 5 {
		h.in <- events.Event{ID: string(rune('a' + i)), Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	}
	h.in <- events.Event{ID: "x", Subject: "urn:aid:1"}
	h.wait(2)
	h.quiet(2)
	if _, one := h.calls(); !slices.Equal(one, []string{"urn:aimc:a"}) {
		t.Fatalf("recompiled %v, want urn:aimc:a once", one)
	}
}

// replicas is a set of replicas that the test changes.
type replicas struct {
	mu      sync.Mutex
	live    []string
	changed chan struct{}
}

func (r *replicas) Self() string { return "a" }

func (r *replicas) Live() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.live)
}

func (r *replicas) Changed() <-chan struct{} { return r.changed }

// TestOwnership: a replica runs only the AIMCs it owns, ignores events for
// the others, and takes them over when the replicas change.
func TestOwnership(t *testing.T) {
	f := newFake()
	for i := range 8 {
		f.version[fmt.Sprintf("urn:aimc:%d", i)] = 1
	}
	r := &replicas{live: []string{"a", "b"}, changed: make(chan struct{}, 1)}
	var mine, theirs []string
	for id := range f.version {
		if members.Owner(r.live, id) == "a" {
			mine = append(mine, id+"@1")
		} else {
			theirs = append(theirs, id)
		}
	}
	slices.Sort(mine)
	if len(mine) == 0 || len(theirs) == 0 {
		t.Fatalf("the test needs AIMCs on both replicas: %v, %v", mine, theirs)
	}
	h := startAs(t, f, time.Hour, r)
	if got := h.wait(1); !slices.Equal(got, mine) {
		t.Fatalf("got %v, want %v", got, mine)
	}
	f.set(theirs[0], 2)
	h.in <- events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: theirs[0], SemanticID: aimc.SemanticID}
	h.quiet(1)
	r.mu.Lock()
	r.live = []string{"a"}
	r.mu.Unlock()
	r.changed <- struct{}{}
	if got := h.wait(2); len(got) != len(f.version) || !slices.Contains(got, theirs[0]+"@2") {
		t.Fatalf("after b left: %v", got)
	}
}

// TestOwnershipMovesDuringAnOutage: AIMCs that moved to another replica
// stop even if the discovery fails.
func TestOwnershipMovesDuringAnOutage(t *testing.T) {
	f := newFake()
	for i := range 8 {
		f.version[fmt.Sprintf("urn:aimc:%d", i)] = 1
	}
	r := &replicas{live: []string{"a"}, changed: make(chan struct{}, 1)}
	h := startAs(t, f, time.Hour, r)
	if got := h.wait(1); len(got) != len(f.version) {
		t.Fatalf("alone: %v", got)
	}
	var mine []string
	for id := range f.version {
		if members.Owner([]string{"a", "b"}, id) == "a" {
			mine = append(mine, id+"@1")
		}
	}
	slices.Sort(mine)
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	r.mu.Lock()
	r.live = []string{"a", "b"}
	r.mu.Unlock()
	r.changed <- struct{}{}
	if got := h.wait(2); !slices.Equal(got, mine) {
		t.Fatalf("after b joined: %v, want %v", got, mine)
	}
}

// TestOwnershipOfPendingEvents: an event taken before the replicas changed
// does not bring back an AIMC that moved away.
func TestOwnershipOfPendingEvents(t *testing.T) {
	f := newFake()
	r := &replicas{live: []string{"a"}, changed: make(chan struct{}, 1)}
	theirs := ""
	for i := 0; theirs == ""; i++ {
		if id := fmt.Sprintf("urn:aimc:%d", i); members.Owner([]string{"a", "b"}, id) == "b" {
			theirs = id
		}
	}
	f.version[theirs] = 1
	h := startAs(t, f, time.Hour, r)
	h.wait(1)
	f.set(theirs, 2)
	h.in <- events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: theirs, SemanticID: aimc.SemanticID}
	time.Sleep(5 * time.Millisecond) // the event is taken; the debounce is 20 ms
	r.mu.Lock()
	r.live = []string{"a", "b"}
	r.mu.Unlock()
	r.changed <- struct{}{}
	time.Sleep(100 * time.Millisecond)
	h.mu.Lock()
	last := h.applied[len(h.applied)-1]
	h.mu.Unlock()
	if slices.ContainsFunc(last, func(fp string) bool { return strings.HasPrefix(fp, theirs+"@") }) {
		t.Errorf("%s runs after it moved: %v", theirs, last)
	}
}

// TestOwnershipMovesDuringADiscovery: a change stops a discovery that hangs,
// and the AIMCs that moved away stop at once.
func TestOwnershipMovesDuringADiscovery(t *testing.T) {
	f := newFake()
	for i := range 8 {
		f.version[fmt.Sprintf("urn:aimc:%d", i)] = 1
	}
	r := &replicas{live: []string{"a"}, changed: make(chan struct{}, 1)}
	h := startAs(t, f, time.Hour, r)
	h.wait(1)
	f.block = make(chan struct{}) // never closed
	h.lost <- struct{}{}
	time.Sleep(50 * time.Millisecond) // into All, which hangs
	r.mu.Lock()
	r.live = []string{"a", "b"}
	r.mu.Unlock()
	r.changed <- struct{}{}
	var mine []string
	for id := range f.version {
		if members.Owner([]string{"a", "b"}, id) == "a" {
			mine = append(mine, id+"@1")
		}
	}
	slices.Sort(mine)
	if got := h.wait(2); !slices.Equal(got, mine) {
		t.Fatalf("got %v, want %v", got, mine)
	}
}

// TestOwnershipMovesDuringARecompile: a change stops a recompile that
// hangs, and the AIMCs that moved away stop at once, though the discovery
// that follows fails.
func TestOwnershipMovesDuringARecompile(t *testing.T) {
	f := newFake()
	for i := range 8 {
		f.version[fmt.Sprintf("urn:aimc:%d", i)] = 1
	}
	r := &replicas{live: []string{"a"}, changed: make(chan struct{}, 1)}
	var mine []string
	for id := range f.version {
		if members.Owner([]string{"a", "b"}, id) == "a" {
			mine = append(mine, id+"@1")
		}
	}
	slices.Sort(mine)
	h := startAs(t, f, time.Hour, r)
	h.wait(1)
	f.blockOne = make(chan struct{}) // never closed
	h.in <- events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: strings.TrimSuffix(mine[0], "@1"), SemanticID: aimc.SemanticID}
	time.Sleep(50 * time.Millisecond) // past the debounce, into One, which hangs
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	r.mu.Lock()
	r.live = []string{"a", "b"}
	r.mu.Unlock()
	r.changed <- struct{}{}
	if got := h.wait(2); !slices.Equal(got, mine) {
		t.Fatalf("got %v, want %v", got, mine)
	}
}

func TestNewAndDeletedAIMCs(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	f.set("urn:aimc:c", 1)
	h.in <- events.Event{ID: "1", Type: events.SubmodelCreated, Subject: "urn:aimc:c", SemanticID: aimc.SemanticID}
	if got := h.wait(2); !slices.Contains(got, "urn:aimc:c@1") {
		t.Fatalf("after creating %v", got)
	}
	f.set("urn:aimc:a", 0)
	h.in <- events.Event{ID: "2", Type: events.SubmodelDeleted, Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	if got := h.wait(3); !slices.Equal(got, []string{"urn:aimc:b@1", "urn:aimc:c@1"}) {
		t.Fatalf("after deleting %v", got)
	}
	// The deleted AIMC's AID concerns no plan any more.
	h.in <- events.Event{ID: "3", Subject: "urn:aid:1"}
	h.quiet(3)
}

func TestEventsDuringDiscoveryWait(t *testing.T) {
	f := newFake()
	f.block = make(chan struct{})
	h := start(t, f)
	h.in <- events.Event{ID: "1", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	time.Sleep(50 * time.Millisecond)
	if _, one := h.calls(); len(one) != 0 {
		t.Fatalf("an event was applied during the discovery: %v", one)
	}
	close(f.block)
	h.wait(2)
	if _, one := h.calls(); !slices.Equal(one, []string{"urn:aimc:a"}) {
		t.Fatalf("recompiled %v", one)
	}
}

func TestNoEventsBeforeTheFirstDiscovery(t *testing.T) {
	f := newFake()
	f.down = true
	h := start(t, f)
	h.waitAll(1)
	h.in <- events.Event{ID: "1", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	time.Sleep(50 * time.Millisecond)
	if _, one := h.calls(); len(one) != 0 {
		t.Fatalf("an event was applied before a discovery: %v", one)
	}
	if h.loop.Ready() {
		t.Fatal("ready before a discovery")
	}
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	h.lost <- struct{}{}
	h.wait(2)
	if _, one := h.calls(); !slices.Equal(one, []string{"urn:aimc:a"}) {
		t.Fatalf("recompiled %v", one)
	}
	if !h.loop.Ready() {
		t.Fatal("not ready after the discovery")
	}
}

func TestFailedRecompileRunsADiscovery(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	h.in <- events.Event{ID: "1", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	// The running plans stay; the discovery that follows fails too.
	if got := h.wait(2); !slices.Equal(got, []string{"urn:aimc:a@1", "urn:aimc:b@1"}) {
		t.Fatalf("plans after a failed recompile %v", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if all, _ := h.calls(); len(all) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no discovery after the failed recompile")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLostRunsADiscovery(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	f.set("urn:aimc:b", 2)
	h.lost <- struct{}{}
	if got := h.wait(2); !slices.Equal(got, []string{"urn:aimc:a@1", "urn:aimc:b@2"}) {
		t.Fatalf("after the loss %v", got)
	}
}

func TestUsedSubmodelOnlyOnCreateOrDelete(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	// DataLink's own writes.
	h.in <- events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: "urn:operational-data"}
	h.quiet(1)
	h.in <- events.Event{ID: "2", Type: events.SubmodelDeleted, Subject: "urn:operational-data"}
	h.wait(2)
	h.in <- events.Event{ID: "3", Type: events.SubmodelCreated, Subject: "urn:operational-data"}
	h.wait(3)
	if _, one := h.calls(); !slices.Equal(one, []string{"urn:aimc:a", "urn:aimc:a"}) {
		t.Fatalf("recompiled %v", one)
	}
}

func TestResyncAndRetry(t *testing.T) {
	f := newFake()
	f.down = true
	h := startWith(t, f, 50*time.Millisecond)
	// A failed discovery is retried.
	h.waitAll(2)
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	h.wait(1)
	// And a successful one runs again at the resync.
	all, _ := h.calls()
	f.set("urn:aimc:b", 2)
	h.waitAll(len(all) + 1)
	if got := h.wait(2); !slices.Equal(got, []string{"urn:aimc:a@1", "urn:aimc:b@2"}) {
		t.Fatalf("after the resync %v", got)
	}
}

// TestSteadyWritesDuringSlowDiscoveries: DataLink's own writes keep
// coming from an MQTT broker through events.Coalesce while discoveries are
// slow. They wait as one event, so a discovery does not start the next one,
// and an event for an AIMC still applies.
func TestSteadyWritesDuringSlowDiscoveries(t *testing.T) {
	f := newFake()
	f.delay = 200 * time.Millisecond
	h := start(t, f)
	h.wait(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	missed := func() {
		select {
		case h.lost <- struct{}{}:
		default:
		}
	}
	deliver := events.Coalesce(ctx, h.in, 100, missed)
	missed() // a reconnection
	for i, begin := 0, time.Now(); time.Since(begin) < time.Second; i++ {
		deliver(events.Event{ID: fmt.Sprint("w", i), Type: events.SubmodelUpdated, Subject: "urn:operational-data"})
		if i%50 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	// The first and the reconnection's; dropping would give one per 200ms.
	if all, _ := h.calls(); len(all) > 3 {
		t.Fatalf("%d discoveries", len(all))
	}
	f.set("urn:aimc:a", 2)
	deliver(events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: "urn:aimc:a", SemanticID: aimc.SemanticID})
	deadline := time.Now().Add(5 * time.Second)
	for _, one := h.calls(); !slices.Contains(one, "urn:aimc:a"); _, one = h.calls() {
		if time.Now().After(deadline) {
			t.Fatal("the AIMC was not recompiled")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestUpdateOfAUsedSubmodelRecompilesNoReader(t *testing.T) {
	f := newFake()
	// b has an unresolved target in the submodel that a writes to.
	f.reads["urn:aimc:b"] = append(f.reads["urn:aimc:b"], "urn:operational-data")
	h := start(t, f)
	h.wait(1)
	h.in <- events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: "urn:operational-data"}
	h.quiet(1)
	h.in <- events.Event{ID: "2", Type: events.SubmodelDeleted, Subject: "urn:operational-data"}
	h.wait(2)
	if _, one := h.calls(); !slices.Equal(one, []string{"urn:aimc:a", "urn:aimc:b"}) {
		t.Fatalf("recompiled %v", one)
	}
}

func TestRecompileStopsAtAnOutage(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	f.mu.Lock()
	f.down = true
	f.mu.Unlock()
	h.in <- events.Event{ID: "1", Subject: "urn:aimc:a", SemanticID: aimc.SemanticID}
	h.in <- events.Event{ID: "2", Subject: "urn:aimc:b", SemanticID: aimc.SemanticID}
	h.waitAll(2)
	if _, one := h.calls(); !slices.Equal(one, []string{"urn:aimc:a"}) {
		t.Fatalf("recompiled %v, want only the first", one)
	}
}

func TestConcernsAIMC10(t *testing.T) {
	l := &Loop{readers: map[string][]string{}, users: map[string][]string{}}
	if got := l.concerns(events.Event{Subject: "urn:x", SemanticID: aimc.SemanticID10}); !slices.Equal(got, []string{"urn:x"}) {
		t.Fatalf("an AIMC 1.0 concerns %v", got)
	}
}

func TestSeenForgetsTheOldest(t *testing.T) {
	s := seen{ids: map[string]bool{}}
	for i := range seenMax + 1 {
		s.add(fmt.Sprint(i))
	}
	if len(s.ids) != seenMax || s.ids["0"] || !s.ids["1"] {
		t.Fatalf("%d IDs remembered, oldest kept %v", len(s.ids), s.ids["0"])
	}
}

// TestUpdatesTrigger: each update event, once, reaches the plans that
// write to devices, which read their AAS sources on it.
func TestUpdatesTrigger(t *testing.T) {
	f := newFake()
	h := start(t, f)
	h.wait(1)
	h.in <- events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: "urn:operational-data"}
	h.in <- events.Event{ID: "1", Type: events.SubmodelUpdated, Subject: "urn:operational-data"}
	h.in <- events.Event{ID: "2", Type: events.SubmodelCreated, Subject: "urn:other"}
	h.quiet(1)
	// After lost events, write plans read all their sources again.
	h.lost <- struct{}{}
	h.wait(2)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.trigger, []string{"urn:operational-data/event 1", "/lost events"}) {
		t.Errorf("triggered %q", h.trigger)
	}
}
