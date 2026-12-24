// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// Commit and response are separate events. A lost response changes the
// repository but cannot establish a successful delivery in the writer.
type gatedWrite struct {
	outcome       string
	commit, reply chan struct{}
}

func (g *gatedWrite) run(ctx context.Context, write func() error) error {
	if g == nil {
		return write()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.commit:
	}
	if g.outcome != "drop" {
		if err := write(); err != nil {
			return err
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.reply:
	}
	if g.outcome != "ok" {
		return errors.New("no acknowledgement")
	}
	return nil
}

type scheduledRepo struct {
	*qualityRepo
	patch, put atomic.Pointer[gatedWrite]
}

func (q *scheduledRepo) Patch(ctx context.Context, id, path string, e types.ISubmodelElement) error {
	return q.patch.Swap(nil).run(ctx, func() error { return q.qualityRepo.Patch(ctx, id, path, e) })
}
func (q *scheduledRepo) Replace(ctx context.Context, id, path string, e types.ISubmodelElement) error {
	return q.put.Swap(nil).run(ctx, func() error { return q.qualityRepo.Replace(ctx, id, path, e) })
}

// The reference model uses only the input and event schedule. It never
// asks the runner or writer which observation was selected or acknowledged.
type reading struct {
	value, quality string
	at             time.Time
}

func (r reading) observation() *dq.Observation {
	if r.at.IsZero() {
		return nil
	}
	in := dq.Input{Quality: r.quality, ReceivedAt: r.at, MaxSilence: 5 * time.Second}
	if r.quality == "Good" {
		in.SourceTime = r.at
	}
	return &dq.Observation{Inputs: []dq.Input{in}, Quality: r.quality, Freshness: "fresh", ReceivedAt: r.at, SourceTime: in.SourceTime, EvaluatedAt: r.at, ValidUntil: r.at.Add(5 * time.Second)}
}

type deliveryModel struct {
	last, written, active, pending, failed reading
	ack                                    time.Time
}

func (m deliveryModel) record(at time.Time) dq.Snapshot {
	return dq.Snapshot{
		Target: address, ValueType: "xs:double", PublishedAt: at,
		Current: *m.last.observation(), LastUsable: m.last.observation(),
		Written:   &dq.Success{Observation: *m.written.observation(), WrittenAt: m.ack, Value: m.written.value},
		SameValue: m.last.value == m.written.value, Active: m.active.observation(), Pending: m.pending.observation(), Failed: m.failed.observation(),
	}
}

// Merge the PATCH commit/response, PUT capture/commit/response and one
// newer evaluation in every order preserving each request's causality.
func TestPublicationModel(t *testing.T) {
	var schedules, restarts int
	run := func(prefix, patch, put string, restart bool) {
		name := fmt.Sprintf("%s/%s/%s", prefix, patch, put)
		if restart {
			name += "/restart"
			restarts++
		} else {
			schedules++
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { exerciseSchedule(t, prefix, patch, put, restart) })
		})
	}
	var visit func(string, string, string, bool)
	visit = func(prefix, patch, put string, eval bool) {
		// Only a commit changes durable state. A dropped PUT or a lost
		// response leaves the same restart image as one of these cuts.
		if len(prefix) > 0 && (prefix[len(prefix)-1] == 's' || prefix[len(prefix)-1] == 'p') {
			for _, scalar := range []string{"ok", "drop", "lost"} {
				run(prefix, scalar, "ok", true)
			}
		}
		if len(prefix) == 6 {
			run(prefix, "retry", "retry", false)
			for _, scalar := range []string{"ok", "drop", "lost"} {
				for _, companion := range []string{"ok", "drop", "lost"} {
					run(prefix, scalar, companion, false)
				}
			}
			return
		}
		if patch != "" {
			visit(prefix+patch[:1], patch[1:], put, eval)
		}
		if put != "" {
			visit(prefix+put[:1], patch, put[1:], eval)
		}
		if eval {
			visit(prefix+"a", patch, put, false)
			visit(prefix+"b", patch, put, false)
		}
	}
	visit("", "sS", "cpP", true)
	t.Logf("%d complete schedules, %d restarts", schedules, restarts)
	if schedules != 1200 || restarts != 210 {
		t.Fatal(schedules)
	}
}

func exerciseSchedule(t *testing.T, events, scalar, companion string, restart bool) {
	q := &scheduledRepo{qualityRepo: fixture(t)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := writer.New(q, 50, quiet)
	go w.Run(ctx)
	p := plan.Plan{ID: "map#0", Fingerprint: "first", Sources: []plan.Source{{ID: "Reading", Freshness: plan.Freshness{MaxSilence: 5 * time.Second}}},
		Sinks: []plan.Sink{{ID: "Reading", Entry: "Meter", Submodel: address.Submodel, Path: address.Path, IDShort: "Reading", ValueType: types.DataTypeDefXSDDouble}}}
	r := Start(ctx, p, &fakeSources{}, w, quiet)
	defer r.Stop()
	pub := r.publications[0]
	owns := func(string) bool { return true }
	now := func() time.Time { return time.Now().UTC() }
	a := reading{"21.5", "Good", now()}
	r.send(measurement("Reading", 21.5, "Good", a.at))
	advance(25 * time.Millisecond)
	m := deliveryModel{last: a, written: a, ack: a.at.Add(20 * time.Millisecond)}
	stored := m.record(now())
	pub.send(q, qualityID, owns)
	entries, ok := dq.Entries(q.sm, qualityID)
	if !ok {
		t.Fatal("invalid companion")
	}
	entry := entries["Meter"]
	visible := a.value
	var records []dq.Snapshot
	scalars := map[string]bool{}
	check := func() {
		t.Helper()
		if *q.scalar.Value() != visible {
			t.Fatalf("scalar=%s, want %s", *q.scalar.Value(), visible)
		}
		scalars[visible] = true
		changed := len(records) == 0 || !stored.PublishedAt.Equal(records[len(records)-1].PublishedAt)
		if changed {
			records = append(records, stored)
		}
		if len(q.history) != len(records) {
			t.Fatalf("got %d committed records, want %d", len(q.history), len(records))
		}
		if !changed {
			return
		}
		got, ok := entry.Decode()
		if !ok || !reflect.DeepEqual(got, stored) {
			t.Fatalf("unexpected publication\ngot  %s\nwant %s", recordText(got), recordText(stored))
		}
	}
	check()
	b := reading{"22", "Unknown", now()}
	if scalar == "retry" {
		// Fail both first attempts, then permute the two retries.
		q.fail, q.refuse = true, true
		r.send(measurement("Reading", 22, "", b.at))
		advance(20 * time.Millisecond)
		pub.send(q, qualityID, owns)
		check()
		q.mu.Lock()
		q.fail, q.refuse = false, false
		q.mu.Unlock()
		m.failed = b
		scalar, companion = "ok", "ok"
	}
	patch := &gatedWrite{scalar, make(chan struct{}), make(chan struct{})}
	put := &gatedWrite{companion, make(chan struct{}), make(chan struct{})}
	q.patch.Store(patch)
	q.put.Store(put)
	if m.failed == b {
		advance(time.Second)
		if !pub.due(now()) {
			t.Fatal("missing publication retry")
		}
	} else {
		r.send(measurement("Reading", 22, "", b.at))
		advance(20 * time.Millisecond)
	}
	if q.patch.Load() != nil {
		t.Fatal("scalar request did not start")
	}
	m.last, m.active = b, b
	var captured dq.Snapshot
	for _, event := range events {
		advance(time.Millisecond)
		switch event {
		case 's':
			close(patch.commit)
			if scalar != "drop" {
				visible = b.value
			}
		case 'S':
			close(patch.reply)
			if scalar == "ok" {
				m.written, m.ack, m.failed = b, now(), reading{}
				m.active, m.pending = m.pending, reading{}
				if m.active.value == b.value {
					m.active = reading{}
				}
			} else {
				m.active, m.pending, m.failed = reading{}, m.last, b
			}
		case 'a', 'b':
			if event == 'a' {
				m.last = reading{"21.5", "Unknown", now()}
				r.send(measurement("Reading", 21.5, "", m.last.at))
			} else {
				m.last = reading{"22", "Good", now()}
				r.send(measurement("Reading", 22, "Good", m.last.at))
			}
			switch {
			case m.active == b:
				m.pending = m.last
			case m.failed == b:
				if event == 'a' {
					m.pending = m.last
				}
			case event == 'a':
				m.active = m.last
			}
		case 'c':
			if !pub.due(now()) {
				t.Fatal("missing publication")
			}
			captured = m.record(now())
			go pub.send(q, qualityID, owns)
		case 'p':
			close(put.commit)
			if companion != "drop" {
				stored = captured
			}
		case 'P':
			close(put.reply)
		}
		synctest.Wait()
		check()
	}
	if restart {
		cancel()
		synctest.Wait()
		check()
		// The new writer has no delivery history. An equal initial GET must
		// neither count as a PATCH nor renew the old companion.
		writes := q.scalars
		q.patch.Store(nil)
		q.put.Store(nil)
		fresh := writer.New(q, 50, quiet)
		fresh.CheckInitial = true
		go fresh.Run(t.Context())
		next := Start(t.Context(), p, &fakeSources{}, fresh, quiet)
		defer next.Stop()
		v := 21.5
		if visible == "22" {
			v = 22
		}
		next.send(measurement("Reading", v, "Good", now()))
		advance(25 * time.Millisecond)
		next.publications[0].send(q, qualityID, owns)
		if got := q.read(t, now(), "unknown"); got.Snapshot != nil || q.scalars != writes {
			t.Fatal("restart claimed a write")
		}
		current, ok := entry.Decode()
		if !ok || current.Written != nil || current.SameValue {
			t.Fatal("restart retained delivery evidence")
		}
	} else {
		// A replacement queued before failure wins. An equal poll after
		// failure leaves the already queued retry and its clocks intact.
		final := &gatedWrite{"ok", make(chan struct{}), make(chan struct{})}
		q.patch.Store(final)
		advance(1100 * time.Millisecond)
		if scalar != "ok" {
			m.active, m.pending = m.pending, reading{}
		}
		if companion != "ok" {
			if !pub.due(now()) {
				t.Fatal("missing publication retry")
			}
			stored = m.record(now())
			pub.send(q, qualityID, owns)
			check()
		}
		if (q.patch.Load() == nil) != (m.active != (reading{})) {
			t.Fatal("unexpected scalar retry count")
		}
		if m.active != (reading{}) {
			close(final.commit)
			synctest.Wait()
			visible = m.active.value
			check()
			advance(time.Millisecond)
			close(final.reply)
			synctest.Wait()
			m.written, m.ack = m.active, now()
			m.active, m.failed = reading{}, reading{}
		}
		if !reflect.DeepEqual(stored, m.record(stored.PublishedAt)) {
			if !pub.due(now()) {
				t.Fatal("missing final publication")
			}
			stored = m.record(now())
			pub.send(q, qualityID, owns)
			check()
		}
		if got := q.read(t, now(), "usableSnapshot"); got.Snapshot.Written.Value != visible {
			t.Fatal(got)
		}
	}
	// Each captured version is immutable. Pair all observed scalar and
	// companion GETs, including reads spanning A -> B -> A and a restart.
	for i, rec := range records {
		entry.Snapshot = q.history[i]
		for value := range scalars {
			q.scalar.SetValue(&value)
			checkObservationPair(t, entry, q.target, rec, value)
		}
	}
}

func checkObservationPair(t *testing.T, entry dq.Entry, target types.ISubmodel, want dq.Snapshot, value string) {
	t.Helper()
	until := want.Written.ValidUntil
	if want.SameValue {
		until = want.LastUsable.ValidUntil
	}
	for _, clock := range []time.Time{until.Add(-1), until} {
		expected := "unknown"
		switch {
		case value != want.Written.Value:
			expected = "inconsistent"
		case clock.Equal(until):
			expected = "stale"
		case want.SameValue && want.Active == nil && want.Pending == nil && want.Failed == nil:
			expected = "usableSnapshot"
		}
		got := dq.Read(entry, target, address, clock, 0)
		if got.State != expected || got.ScalarIdentity != "unknown" || expected == "inconsistent" && got.Snapshot != nil || expected != "inconsistent" && !reflect.DeepEqual(got.Snapshot, &want) {
			t.Fatalf("scalar %s at %s: got %s, expected %s for %s", value, clock, got.State, expected, recordText(want))
		}
	}
}

func recordText(s dq.Snapshot) string { b, _ := json.Marshal(s); return string(b) }
