// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeSources struct {
	mu      sync.Mutex
	value   float64
	err     error
	deliver func(any, error)
	stopped bool
}

func (f *fakeSources) Read(context.Context, plan.Source) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.value, f.err
}

func (f *fakeSources) Subscribe(_ context.Context, _ plan.Source, deliver func(any, error)) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deliver = deliver
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stopped = true
	}, nil
}

func (f *fakeSources) push(v any) {
	f.mu.Lock()
	deliver := f.deliver
	f.mu.Unlock()
	deliver(v, nil)
}

type fakeSinks struct {
	mu      sync.Mutex
	written map[string]any
}

func (f *fakeSinks) Write(_ string, sink plan.Sink, value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written[sink.ID] = value
	return nil
}

func (f *fakeSinks) Forget(string) {}

func (f *fakeSinks) get(id string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.written[id]
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunnerWithTransformation(t *testing.T) {
	script, err := luasandbox.Compile(`function aimc_main(s) return { sum = s.polled + s.pushed } end`,
		luasandbox.Limits{Timeout: time.Second, CallStackSize: 64, RegistryMaxSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Script: script,
		Sources: []plan.Source{{ID: "polled", Interval: 10 * time.Millisecond}, {ID: "pushed"}},
		Sinks:   []plan.Sink{{ID: "sum"}},
	}
	sources := &fakeSources{value: 1}
	sinks := &fakeSinks{written: map[string]any{}}
	s := NewSupervisor(sources, sinks, quiet)
	s.Apply(context.Background(), []plan.Plan{p})

	waitFor(t, "subscription", func() bool { sources.mu.Lock(); defer sources.mu.Unlock(); return sources.deliver != nil })
	if sinks.get("sum") != nil {
		t.Fatal("evaluated before every source had a value")
	}
	sources.push(2.0)
	waitFor(t, "sum 3", func() bool { return sinks.get("sum") == 3.0 })
	sources.push(5.0)
	waitFor(t, "sum 6", func() bool { return sinks.get("sum") == 6.0 })

	// A failing source stops evaluations until it recovers.
	sources.mu.Lock()
	sources.err = errors.New("unreachable")
	sources.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	sources.push(10.0)
	time.Sleep(50 * time.Millisecond)
	if sinks.get("sum") != 6.0 {
		t.Fatalf("evaluated with a stale source: %v", sinks.get("sum"))
	}
	sources.mu.Lock()
	sources.err = nil
	sources.mu.Unlock()
	waitFor(t, "sum 11", func() bool { return sinks.get("sum") == 11.0 })

	// The same fingerprint keeps the runner; an empty set stops it.
	r := s.runners["fp"]
	s.Apply(context.Background(), []plan.Plan{p})
	if s.runners["fp"] != r {
		t.Fatal("an unchanged plan was restarted")
	}
	s.StopAll()
	if !sources.stopped || len(s.runners) != 0 {
		t.Fatal("the runner did not stop")
	}
}

func TestRunnerPairsByID(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#1", Fingerprint: "fp",
		Sources: []plan.Source{{ID: "power"}},
		Sinks:   []plan.Sink{{ID: "power"}},
	}
	sources := &fakeSources{}
	sinks := &fakeSinks{written: map[string]any{}}
	s := NewSupervisor(sources, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "subscription", func() bool { sources.mu.Lock(); defer sources.mu.Unlock(); return sources.deliver != nil })
	sources.push(1830.5)
	waitFor(t, "power", func() bool { return sinks.get("power") == 1830.5 })
}

func TestInvalidPlansDoNotRun(t *testing.T) {
	s := NewSupervisor(&fakeSources{}, &fakeSinks{written: map[string]any{}}, quiet)
	s.Apply(context.Background(), []plan.Plan{{ID: "aimc#2", Fingerprint: "bad", Findings: []string{"broken"}}})
	if len(s.runners) != 0 {
		t.Fatal("an invalid plan runs")
	}
}
