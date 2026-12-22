// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package members

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI serves the Leases of namespace ns.
type fakeAPI struct {
	mu      sync.Mutex
	leases  map[string]leaseObject
	version int
	down    bool
	auth    []string         // Authorization headers
	left    []time.Duration  // until each request's deadline, 0 if none
	listing func(f *fakeAPI) // before each list, under the lock
	refuse  string           // an Authorization header whose lists get 429
	late    string           // an Authorization header whose patches land but get 504
	forbid  string           // an Authorization header whose patches get 403
	listed  func(f *fakeAPI) // after each list, under the lock
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	if f.down {
		http.Error(w, `{"message":"down"}`, http.StatusServiceUnavailable)
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, "/apis/coordination.k8s.io/v1/namespaces/ns/leases")
	if !ok {
		http.NotFound(w, r)
		return
	}
	name = strings.TrimPrefix(name, "/")
	var body leaseObject
	switch r.Method {
	case http.MethodGet:
		if r.Header.Get("Authorization") == f.refuse {
			http.Error(w, `{"message":"too many requests"}`, http.StatusTooManyRequests)
			return
		}
		if f.listing != nil {
			f.listing(f)
		}
		var items []leaseObject
		for _, l := range f.leases {
			if r.URL.Query().Get("labelSelector") == label+"="+l.Metadata.Labels[label] {
				items = append(items, l)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		if f.listed != nil {
			f.listed(f)
		}
		return
	case http.MethodPost:
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := f.leases[body.Metadata.Name]; ok {
			http.Error(w, `{"message":"exists"}`, http.StatusConflict)
			return
		}
		name = body.Metadata.Name
	case http.MethodPatch:
		if r.Header.Get("Authorization") == f.forbid {
			http.Error(w, `{"message":"forbidden"}`, http.StatusForbidden)
			return
		}
		old, ok := f.leases[name]
		if !ok || r.Header.Get("Content-Type") != "application/merge-patch+json" {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		old.Spec = body.Spec
		body = old
	case http.MethodDelete:
		old, ok := f.leases[name]
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		var options struct {
			Preconditions struct{ ResourceVersion string }
		}
		_ = json.NewDecoder(r.Body).Decode(&options)
		if v := options.Preconditions.ResourceVersion; v != "" && v != old.Metadata.ResourceVersion {
			http.Error(w, `{"message":"conflict"}`, http.StatusConflict)
			return
		}
		delete(f.leases, name)
		return
	}
	f.version++
	body.Metadata.ResourceVersion = strconv.Itoa(f.version)
	f.leases[name] = body
	if r.Method == http.MethodPatch && r.Header.Get("Authorization") == f.late {
		http.Error(w, `{"message":"timeout"}`, http.StatusGatewayTimeout)
	}
}

// deadlines records how long each request has until its deadline.
type deadlines struct {
	base http.RoundTripper
	f    *fakeAPI
}

func (d deadlines) RoundTrip(r *http.Request) (*http.Response, error) {
	var left time.Duration
	if t, ok := r.Context().Deadline(); ok {
		left = time.Until(t)
	}
	d.f.mu.Lock()
	d.f.left = append(d.f.left, left)
	d.f.mu.Unlock()
	return d.base.RoundTrip(r)
}

func (f *fakeAPI) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.leases[name]
	return ok
}

type leaseTest struct {
	t     *testing.T
	api   *fakeAPI
	srv   *httptest.Server
	clock time.Time
	token string
}

func newLeaseTest(t *testing.T) *leaseTest {
	api := &fakeAPI{leases: map[string]leaseObject{}}
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	lt := &leaseTest{t: t, api: api, srv: srv, clock: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), token: filepath.Join(t.TempDir(), "token")}
	lt.setToken("first")
	return lt
}

func (lt *leaseTest) setToken(token string) {
	if err := os.WriteFile(lt.token, []byte(token+"\n"), 0o600); err != nil {
		lt.t.Fatal(err)
	}
}

func (lt *leaseTest) replica(name string) *Lease {
	l := &Lease{API: lt.srv.URL, Namespace: "ns", Group: "g", Name: name, TokenFile: lt.token,
		Client: &http.Client{Transport: deadlines{lt.srv.Client().Transport, lt.api}},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)), now: func() time.Time { return lt.clock }}
	l.init()
	return l
}

// at moves the clock to start plus d and syncs the replicas.
func (lt *leaseTest) at(d time.Duration, replicas ...*Lease) {
	lt.clock = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC).Add(d)
	for _, l := range replicas {
		l.sync(context.Background())
	}
}

func live(t *testing.T, l *Lease, want ...string) {
	t.Helper()
	if got := l.Live(); !slices.Equal(got, want) {
		t.Fatalf("%s sees %v, want %v", l.Name, got, want)
	}
}

func changed(l *Lease) bool {
	select {
	case <-l.Changed():
		return true
	default:
		return false
	}
}

func (lt *leaseTest) down(down bool) {
	lt.api.mu.Lock()
	defer lt.api.mu.Unlock()
	lt.api.down = down
}

// TestLeaseJoinAndLeave: a replica takes AIMCs 15 seconds after its first
// sync, when the others have seen it, and one that stops renewing counts as
// gone 15 seconds after its last renewal was seen.
func TestLeaseJoinAndLeave(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	for d := time.Duration(0); d <= 10*time.Second; d += 5 * time.Second {
		lt.at(d, a)
		live(t, a)
	}
	if changed(a) {
		t.Error("a change before one")
	}
	lt.at(15*time.Second, a, b)
	live(t, a, "a")
	live(t, b, "a")
	if !changed(a) || changed(a) {
		t.Error("not one change")
	}
	lt.at(20*time.Second, a, b)
	live(t, a, "a", "b") // a stops b's AIMCs here
	lt.at(25*time.Second, a, b)
	live(t, b, "a")
	lt.at(30*time.Second, a, b)
	live(t, b, "a", "b") // and b takes them only here
	// b stops renewing; a sees its last renewal, at 30 s, at 35 s.
	lt.at(35*time.Second, a)
	lt.at(40*time.Second, a)
	lt.at(45*time.Second, a)
	live(t, a, "a", "b")
	lt.at(50*time.Second, a)
	live(t, a, "a")
	if lt.api.has("g.b") {
		t.Error("b's expired Lease was not deleted")
	}
}

// joined syncs the replicas until they all count themselves, at 15 s.
func (lt *leaseTest) joined(replicas ...*Lease) {
	for d := time.Duration(0); d <= 15*time.Second; d += 5 * time.Second {
		lt.at(d, replicas...)
	}
	for _, l := range replicas {
		if !slices.Contains(l.Live(), l.Name) {
			lt.t.Fatalf("%s has not joined", l.Name)
		}
		changed(l)
	}
}

// TestLeaseStepsDown: a replica that can not renew stops counting itself
// as live before the others count it as gone, keeps its last view of the
// others, and joins again like a new replica.
func TestLeaseStepsDown(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.joined(b, a)
	lt.down(true)
	lt.at(20*time.Second, a)
	live(t, a, "a", "b")
	lt.at(25*time.Second, a)
	live(t, a, "b")
	if !changed(a) {
		t.Error("no change when a stepped down")
	}
	lt.down(false)
	lt.at(30*time.Second, b, a) // renewals 15 s apart, so b may have taken a's AIMCs
	lt.at(40*time.Second, b, a)
	live(t, a, "b")
	lt.at(45*time.Second, b, a)
	live(t, a, "a", "b")
}

// TestLeaseStepDownJitter: a sync that starts a little late does not move
// the step down a tick later.
func TestLeaseStepDownJitter(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.joined(b, a)
	lt.at(20*time.Second+3*time.Millisecond, b, a)
	lt.down(true)
	lt.at(25*time.Second, a)
	lt.at(30*time.Second, a)
	live(t, a, "b")
}

// TestLeaseFailedSyncKeepsOthers: a replica whose sync fails counts the
// others as of its last good sync, since they may have renewed after it.
func TestLeaseFailedSyncKeepsOthers(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.joined(a, b)             // b sees a's renewal at 15 s
	lt.at(20*time.Second, b)    // a misses one renewal
	lt.at(25*time.Second, b, a) // a renews after b's list
	lt.down(true)
	lt.at(30*time.Second+3*time.Millisecond, b)
	live(t, b, "a", "b")
}

// TestLeaseListFails: a replica that can renew but not list stops
// renewing, so that the others take its AIMCs when it steps down.
func TestLeaseListFails(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	b.TokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(b.TokenFile, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	lt.joined(a, b)
	lt.api.mu.Lock()
	lt.api.refuse = "Bearer b"
	lt.api.mu.Unlock()
	for d := 20 * time.Second; d <= 45*time.Second; d += 5 * time.Second {
		lt.at(d, a, b)
	}
	live(t, b, "a")
	live(t, a, "a")
}

// TestLeaseRenewalAnsweredLate: a replica whose renewals land but answer
// late counts them from its next list, and keeps its AIMCs, which the
// others do not take as they see the renewals.
func TestLeaseRenewalAnsweredLate(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	b.TokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(b.TokenFile, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	lt.joined(a, b)
	lt.api.mu.Lock()
	lt.api.late = "Bearer b"
	lt.api.mu.Unlock()
	for d := 20 * time.Second; d <= 45*time.Second; d += 5 * time.Second {
		lt.at(d, a, b)
		live(t, b, "a", "b")
	}
	live(t, a, "a", "b")
}

// TestLeaseRenewalRefused: a replica that can list but not renew steps
// down before the others count it as gone.
func TestLeaseRenewalRefused(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	b.TokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(b.TokenFile, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	lt.joined(a, b)
	lt.api.mu.Lock()
	lt.api.forbid = "Bearer b"
	lt.api.mu.Unlock()
	lt.at(20*time.Second, a, b)
	live(t, b, "a", "b")
	lt.at(25*time.Second, a, b)
	live(t, b, "a")
	lt.at(30*time.Second, a, b)
	live(t, a, "a", "b")
	lt.at(35*time.Second, a, b)
	live(t, a, "a")
}

// TestLeaseMonotonic: the times of renewals keep the monotonic clock, so
// that a step of the wall clock does not move the step down, also for a
// renewal answered late.
func TestLeaseMonotonic(t *testing.T) {
	lt := newLeaseTest(t)
	b := lt.replica("b")
	b.TokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(b.TokenFile, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Nanoseconds below renewTime's microseconds, on any clock.
	b.now = func() time.Time { return time.Now().Add(123 * time.Nanosecond) }
	b.sync(context.Background()) // creates the Lease
	first := b.renewed
	lt.api.mu.Lock()
	lt.api.late = "Bearer b"
	lt.api.mu.Unlock()
	b.sync(context.Background())
	b.sync(context.Background()) // finds the late renewal in its list
	if !b.renewed.After(first) || !strings.Contains(b.renewed.String(), "m=") || !strings.Contains(b.synced.String(), "m=") {
		t.Errorf("renewed %v after %v, synced %v", b.renewed, first, b.synced)
	}
}

// TestLeaseOneFailedRenewal: a replica that misses one renewal keeps its
// AIMCs, since the others still count it as live.
func TestLeaseOneFailedRenewal(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.joined(b, a)
	lt.down(true)
	lt.at(20*time.Second, a)
	lt.down(false)
	lt.at(25*time.Second, b, a)
	live(t, a, "a", "b")
	live(t, b, "a", "b")
}

// TestLeaseSlowFailure: a replica steps down by the time its failed
// requests end, not by when they started.
func TestLeaseSlowFailure(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.joined(b, a)
	lt.down(true)
	lt.at(20 * time.Second)
	a.now = func() time.Time { // the first call is the sync's start
		a.now = func() time.Time { return lt.clock.Add(4 * time.Second) }
		return lt.clock
	}
	a.sync(context.Background())
	live(t, a, "b")
}

// TestLeaseRenewedDuringASlowSync: a renewal seen in a slow sync counts
// from the end of the sync, which it came before, not from the start.
func TestLeaseRenewedDuringASlowSync(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.at(0, a, b)
	lt.at(5*time.Second, a, b)
	lt.at(10*time.Second, a, b)
	lt.api.listing = func(f *fakeAPI) { // a renews during b's sync, then stops
		old := f.leases["g.a"]
		f.version++
		old.Metadata.ResourceVersion = strconv.Itoa(f.version)
		f.leases["g.a"] = old
		f.listing = nil
	}
	lt.at(15 * time.Second)
	b.now = func() time.Time { // the sync's start, then its end
		b.now = func() time.Time { return lt.clock }
		lt.clock = lt.clock.Add(3 * time.Second)
		return lt.clock.Add(-3 * time.Second)
	}
	b.sync(context.Background())
	lt.at(20*time.Second, b)
	lt.at(25*time.Second, b)
	lt.at(30*time.Second, b)
	live(t, b, "a", "b")
	lt.at(35*time.Second, b)
	live(t, b, "b")
}

// TestLeaseSyncDeadline: every request of a sync, the deletion of an
// expired Lease included, ends within syncFor.
func TestLeaseSyncDeadline(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.at(0, b)
	lt.at(5*time.Second, a)
	lt.at(20*time.Second, a) // deletes b's expired Lease
	if lt.api.has("g.b") {
		t.Fatal("b's Lease was not deleted")
	}
	lt.api.mu.Lock()
	defer lt.api.mu.Unlock()
	for i, left := range lt.api.left {
		if left <= 0 || left > syncFor {
			t.Errorf("request %d: deadline in %v", i, left)
		}
	}
}

// TestLeaseOfACrashedReplica: a Lease counts from when it is first seen,
// whatever its renewTime by another clock, and is deleted 15 seconds after
// it last changed.
func TestLeaseOfACrashedReplica(t *testing.T) {
	lt := newLeaseTest(t)
	var old leaseObject
	old.Metadata.Name, old.Metadata.ResourceVersion, old.Metadata.Labels = "g.c", "1", map[string]string{label: "g"}
	old.Spec.HolderIdentity, old.Spec.RenewTime = "c", lt.clock.Add(-time.Hour).Format(microTime)
	lt.api.leases["g.c"] = old
	lt.api.version = 1
	a := lt.replica("a")
	lt.at(0, a)
	lt.at(5*time.Second, a)
	lt.at(10*time.Second, a)
	live(t, a, "c")
	if !lt.api.has("g.c") {
		t.Fatal("c's Lease was deleted while it counted as live")
	}
	lt.at(15*time.Second, a)
	live(t, a, "a")
	if lt.api.has("g.c") {
		t.Error("c's Lease was not deleted")
	}
}

// TestLeaseRenewedMeanwhile: a Lease renewed after the list that showed it
// expired is not deleted.
func TestLeaseRenewedMeanwhile(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.at(0, b, a)
	lt.at(5*time.Second, a)
	lt.at(10*time.Second, a)
	lt.api.listed = func(f *fakeAPI) { // b renews right after a's list
		old := f.leases["g.b"]
		f.version++
		old.Metadata.ResourceVersion = strconv.Itoa(f.version)
		f.leases["g.b"] = old
	}
	lt.at(15*time.Second, a)
	if !lt.api.has("g.b") {
		t.Error("b's Lease was deleted after b renewed it")
	}
}

// TestLeaseRun: Run creates the Lease with a fresh token for each request,
// and deletes it when it stops.
func TestLeaseRun(t *testing.T) {
	lt := newLeaseTest(t)
	a := lt.replica("a")
	a.now = time.Now
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); !lt.api.has("g.a"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no Lease")
		}
	}
	lt.setToken("second")
	cancel()
	<-done
	if lt.api.has("g.a") {
		t.Error("the Lease was not deleted")
	}
	lt.api.mu.Lock()
	defer lt.api.mu.Unlock()
	if first, last := lt.api.auth[0], lt.api.auth[len(lt.api.auth)-1]; first != "Bearer first" || last != "Bearer second" {
		t.Errorf("tokens %q, %q", first, last)
	}
}

// TestLeaseNames: two groups with dashes do not share a Lease name.
func TestLeaseNames(t *testing.T) {
	a, b := &Lease{Group: "line", Name: "a-datalink-0"}, &Lease{Group: "line-a", Name: "datalink-0"}
	if a.leaseName() == b.leaseName() {
		t.Errorf("both %s", a.leaseName())
	}
}

func TestLeaseResumedBeforeSync(t *testing.T) {
	lt := newLeaseTest(t)
	a, b := lt.replica("a"), lt.replica("b")
	lt.joined(a, b)
	lt.at(30*time.Second, b)
	live(t, a, "b")
	lt.at(35*time.Second, b, a)
	live(t, a, "b")
	if !changed(a) {
		t.Fatal("missing change after the first sync")
	}
}
