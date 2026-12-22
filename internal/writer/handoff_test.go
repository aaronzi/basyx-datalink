// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
// SPDX-License-Identifier: MIT

package writer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func TestInitialValue(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		err   error
		match bool
	}{
		{"number", 1.0, nil, true},
		{"lexical", "1", nil, true},
		{"different", 2.0, nil, false},
		{"empty", nil, nil, false},
		{"unreadable", []any{1.0}, nil, false},
		{"denied", 1.0, client.ErrForbidden, false},
		{"missing", nil, client.ErrNotFound, false},
		{"failed", 1.0, errors.New("unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWriter(nil)
			reads := 0
			w.CheckInitial = true
			w.initialValue = func(_ context.Context, id, path string) (any, string, error) {
				reads++
				if id != sink.Submodel || path != sink.Path {
					t.Fatalf("target %s %s", id, path)
				}
				return tc.value, "", tc.err
			}
			for range 4 {
				if err := write(w, p, sink, 1.0); err != nil {
					t.Fatal(err)
				}
			}
			if n, _ := w.Backlog(); reads != 1 || (n == 0) != tc.match {
				t.Fatalf("reads %d, pending %d", reads, n)
			}
			if _, _, ok := w.Written(p, sink.ID); ok {
				t.Fatal("read counted as PATCH")
			}
			if id, ok := w.WroteTo(sink.Submodel, sink.Path, 1.0); ok {
				t.Fatalf("initial value attributed to plan %q before any PATCH", id)
			}
			if err := write(w, p, sink, 2.0); err != nil {
				t.Fatal(err)
			}
			if n, _ := w.Backlog(); reads != 1 || n != 1 {
				t.Fatalf("changed value: reads %d, pending %d", reads, n)
			}
			w.Forget(p)
			if err := write(w, p, sink, 1.0); err != nil {
				t.Fatal(err)
			}
			if reads != 2 {
				t.Fatalf("read count on reacquisition %d", reads)
			}
		})
	}
}

func TestInterruptedInitialization(t *testing.T) {
	for _, why := range []string{"timeout", "moved", "stopped"} {
		t.Run(why, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWriter(nil)
				owned := true
				w.Owns = func(string) bool { return owned }
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				w.CheckInitial = true
				w.initialValue = func(read context.Context, _, _ string) (any, string, error) {
					switch why {
					case "timeout":
						<-read.Done()
					case "moved":
						owned = false
					case "stopped":
						cancel()
						w.Forget(p)
					}
					return 1.0, "", nil
				}
				one := *p
				one.Sinks = append(one.Sinks, sink)
				start := time.Now()
				err := w.Write(ctx, &one, map[string]any{sink.ID: 1.0})
				if why == "stopped" {
					if n, _ := w.Backlog(); n != 0 || !errors.Is(err, context.Canceled) {
						t.Fatalf("pending %d, err %v", n, err)
					}
					return
				}
				if n, _ := w.Backlog(); n != 1 || err != nil || time.Since(start) > 2*time.Second {
					t.Fatalf("pending %d, err %v, duration %v", n, err, time.Since(start))
				}
				if why == "moved" {
					if _, it := w.next(); it != nil {
						t.Fatal("old owner took the write")
					}
					owned = true
				}
				if _, it := w.next(); it == nil {
					t.Fatal("stale match suppressed the write")
				}
			})
		})
	}
}

func TestOwnershipLostDuringTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		w := newWriter(r)
		w.interval = time.Second
		var lost atomic.Bool
		w.Owns = func(string) bool { return !lost.Load() }
		go w.Run(t.Context())
		if err := write(w, p, sink, 1.0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		lost.Store(true)
		time.Sleep(time.Second)
		synctest.Wait()
		if n, _ := w.Backlog(); n != 1 || len(r.got()) != 0 {
			t.Fatal(n, r.got())
		}
		lost.Store(false)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := r.got(); len(got) != 1 || got[0] != "urn:sm=1" {
			t.Fatal(got)
		}
	})
}

func TestRestartDuringInitialPatch(t *testing.T) {
	gate := make(chan struct{})
	r := &recorder{gate: gate}
	w := newWriter(r)
	w.CheckInitial = true
	w.initialValue = func(context.Context, string, string) (any, string, error) { return 3.0, "", nil }
	run(t, w)
	if err := write(w, p, sink, 4.0); err != nil {
		t.Fatal(err)
	}
	waitAttempts(t, r, 1)
	w.Forget(p)
	next := *p
	next.Fingerprint = "next"
	err := write(w, &next, sink, 3.0)
	close(gate)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, r, "4", "3")
}

func TestRepeatedValueDuringPatch(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		restart, ordered, fail bool
	}{
		{name: "poll"},
		{name: "restart", restart: true},
		{name: "ordered restart", restart: true, ordered: true},
		{name: "retry after restart", restart: true, fail: true},
		{name: "retry after poll", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gate := make(chan struct{})
				r := &recorder{gate: gate}
				if tc.fail {
					r.fail = 1
					r.failWith = errors.New("temporary")
				}
				w := newWriter(r)
				w.CheckInitial = true
				w.initialValue = func(context.Context, string, string) (any, string, error) { return 3.0, "", nil }
				go w.Run(t.Context())
				if err := write(w, p, sink, 4.0); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				next := *p
				if tc.restart {
					w.Forget(p)
					next.Fingerprint = "next"
				}
				if tc.ordered {
					next.QueueCapacity = 1
				}
				done := make(chan error, 1)
				go func() { done <- write(w, &next, sink, 4.0) }()
				synctest.Wait()
				close(gate)
				time.Sleep(time.Second)
				synctest.Wait()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("evaluation blocked")
				}
				if got := r.got(); len(got) != 1 || got[0] != "urn:sm=4" {
					t.Fatal(got)
				}
				if n, _ := w.Backlog(); n != 0 {
					t.Fatal(n)
				}
			})
		})
	}
}

func TestSharedTargetKeepsBothChanges(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	w.CheckInitial = true
	w.initialValue = func(context.Context, string, string) (any, string, error) { return 3.0, "", nil }
	run(t, w)
	next := *p
	next.QueueCapacity = 1
	second := sink
	second.ID = "second"
	next.Sinks = append(next.Sinks, sink, second)
	if err := w.Write(t.Context(), &next, map[string]any{sink.ID: 4.0, second.ID: 3.0}); err != nil {
		t.Fatal(err)
	}
	eventually(t, r, "4", "3")
}

func TestRestartAtDifferentEndpoint(t *testing.T) {
	gate := make(chan struct{})
	r := &recorder{gate: gate}
	w := newWriter(r)
	var moved atomic.Bool
	w.endpoint = func(string) string {
		if moved.Load() {
			return "https://repo/b"
		}
		return "https://repo/a"
	}
	w.CheckInitial = true
	w.initialValue = func(context.Context, string, string) (any, string, error) { return 3.0, w.endpoint(sink.Submodel), nil }
	run(t, w)
	if err := write(w, p, sink, 4.0); err != nil {
		t.Fatal(err)
	}
	waitAttempts(t, r, 1)
	w.Forget(p)
	moved.Store(true)
	next := *p
	next.Fingerprint = "next"
	err := write(w, &next, sink, 4.0)
	close(gate)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, r, "4", "4")
}

func TestRefusalWithUnresolvedEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{fail: 1, failWith: aasclient.ErrNotRegistered}
		w := newWriter(r)
		var registered atomic.Bool
		w.endpoint = func(string) string {
			if registered.Load() {
				return "https://repo/a"
			}
			return ""
		}
		go w.Run(t.Context())
		ordered := *p
		ordered.QueueCapacity = 1
		send := func() {
			if err := write(w, &ordered, sink, 7.0); err != nil {
				t.Fatal(err)
			}
		}
		send()
		send()
		if len(r.got()) != 0 {
			t.Fatal("retried an unresolved target")
		}
		registered.Store(true)
		send()
		if got := r.got(); len(got) != 1 || got[0] != "urn:sm=7" {
			t.Fatal(got)
		}
	})
}

func TestEndpointResolvedDuringRequest(t *testing.T) {
	for _, method := range []string{"GET", "PATCH"} {
		t.Run(method, func(t *testing.T) {
			r := &recorder{}
			w := newWriter(r)
			var registered atomic.Bool
			const url = "https://repo/a"
			w.endpoint = func(string) string {
				if registered.Load() {
					return url
				}
				return ""
			}
			w.CheckInitial = method == "GET"
			w.initialValue = func(context.Context, string, string) (any, string, error) {
				registered.Store(true)
				return 7.0, url, nil
			}
			w.patch = func(ctx context.Context, s plan.Sink, prop types.IProperty) (string, error) {
				registered.Store(true)
				return url, r.patch(ctx, s, prop)
			}
			run(t, w)
			ordered := *p
			ordered.QueueCapacity = 1
			for range 2 {
				if err := write(w, &ordered, sink, 7.0); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if method == "GET" {
				want = 0
			}
			if n := len(r.got()); n != want {
				t.Fatalf("PATCH count %d want %d", n, want)
			}
		})
	}
}
