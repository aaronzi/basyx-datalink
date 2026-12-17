// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// fakeDevices records what a plan that writes to devices hands on.
type fakeDevices struct {
	*fakeSinks
	mu     sync.Mutex
	primed []map[string]any
	loops  int
	causes []string
}

func (f *fakeDevices) Write(ctx context.Context, p *plan.Plan, values map[string]any) error {
	f.mu.Lock()
	f.causes = append(f.causes, writer.CauseOf(ctx))
	f.mu.Unlock()
	return f.fakeSinks.Write(ctx, p, values)
}

func (f *fakeDevices) Prime(_ *plan.Plan, values map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.primed = append(f.primed, values)
}

func (f *fakeDevices) MarkLoop(*plan.Plan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loops++
}

func (f *fakeDevices) Status(*plan.Plan) map[string]writer.DeviceStatus {
	return map[string]writer.DeviceStatus{"out": {Binding: "http"}}
}

func (f *fakeDevices) counts() (primed, loops, writes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fakeSinks.mu.Lock()
	defer f.fakeSinks.mu.Unlock()
	return len(f.primed), f.loops, len(f.history)
}

func TestWritePlanFollowsEvents(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm"},
		Sources: []plan.Source{{ID: "out", Submodel: "sm", Path: "Setpoint"}},
		Sinks:   []plan.Sink{{ID: "out", Submodel: "aid", Path: "Out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}},
	}
	sources := &fakeSources{value: 5}
	devices := &fakeDevices{fakeSinks: newSinks()}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Devices = devices
	s.WroteTo = func(submodel, path string, v any) (string, bool) {
		return "aimc#9", submodel == "sm" && path == "Setpoint" && v == 7.0
	}
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})

	// The value at the start is taken silently, and nothing is polled.
	waitFor(t, "priming", func() bool { primed, _, _ := devices.counts(); return primed == 1 })
	if devices.primed[0]["out"] != 5.0 || sources.subscribes != 0 {
		t.Fatalf("primed %v, %d subscriptions", devices.primed, sources.subscribes)
	}

	sources.mu.Lock()
	sources.value = 6
	sources.mu.Unlock()
	s.Trigger("other", "event e0") // not followed
	s.Trigger("sm", "event e1")
	waitFor(t, "the write", func() bool { return devices.get("out") == 6.0 })
	if devices.causes[0] != "event e1" || sources.readCount() != 2 {
		t.Errorf("cause %q, %d reads", devices.causes, sources.readCount())
	}

	// The same value again is no change.
	s.Trigger("sm", "event e2")
	waitFor(t, "the read", func() bool { return sources.readCount() == 3 })
	time.Sleep(50 * time.Millisecond)
	if _, _, writes := devices.counts(); writes != 1 {
		t.Fatalf("%d writes", writes)
	}

	// A value DataLink wrote to the AAS from the device the plan writes to
	// is a loop: nothing is written.
	s.Apply(context.Background(), []plan.Plan{p, feeder("aid/Out", "sm", "Setpoint")})
	sources.mu.Lock()
	sources.value = 7
	sources.mu.Unlock()
	s.Trigger("sm", "event e3")
	waitFor(t, "the loop", func() bool { _, loops, _ := devices.counts(); return loops == 1 })
	if _, _, writes := devices.counts(); writes != 1 {
		t.Fatalf("%d writes", writes)
	}
	waitFor(t, "failing", func() bool { st := s.Status(); return len(st) == 2 && st[0].State == "failing" })
	if st := s.Status()[0]; st.DeviceSinks["out"].Binding != "http" {
		t.Errorf("%+v", st)
	}

	s.Apply(context.Background(), nil)
	if len(devices.forgotten) != 1 {
		t.Errorf("forgotten %v", devices.forgotten)
	}
}

func TestWritePlanStartReads(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm"},
		Sources: []plan.Source{{ID: "out", Submodel: "sm", Path: "Setpoint"}},
		Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}},
	}
	set := func(f *fakeSources, v float64, err error) {
		f.mu.Lock()
		f.value, f.err = v, err
		f.mu.Unlock()
	}

	t.Run("a failed read at the start is tried again", func(t *testing.T) {
		sources := &fakeSources{err: errors.New("AAS server down")}
		devices := &fakeDevices{fakeSinks: newSinks()}
		s := NewSupervisor(sources, newSinks(), quiet)
		s.Devices = devices
		defer s.StopAll()
		s.Apply(context.Background(), []plan.Plan{p})
		waitFor(t, "the first read", func() bool { return sources.readCount() == 1 })
		set(sources, 5, nil)
		waitFor(t, "priming after the retry", func() bool { primed, _, _ := devices.counts(); return primed == 1 })
		set(sources, 6, nil)
		s.Trigger("sm", "event e1")
		waitFor(t, "the write", func() bool { return devices.get("out") == 6.0 })
	})

	t.Run("a value after an empty one is a change", func(t *testing.T) {
		sources := &fakeEmpty{fakeSources: &fakeSources{}}
		devices := &fakeDevices{fakeSinks: newSinks()}
		s := NewSupervisor(sources, newSinks(), quiet)
		s.Devices = devices
		defer s.StopAll()
		s.Apply(context.Background(), []plan.Plan{p})
		waitFor(t, "the first read", func() bool { return sources.readCount() == 1 })
		sources.mu.Lock()
		sources.full = true
		sources.mu.Unlock()
		set(sources.fakeSources, 5, nil)
		s.Trigger("sm", "event e1")
		waitFor(t, "the write", func() bool { return devices.get("out") == 5.0 })
		if primed, _, _ := devices.counts(); primed != 0 {
			t.Errorf("primed %d times", primed)
		}
	})
}

// fakeEmpty reads no value until full.
type fakeEmpty struct {
	*fakeSources
	full bool
}

func (f *fakeEmpty) Read(ctx context.Context, src plan.Source) (any, error) {
	v, err := f.fakeSources.Read(ctx, src)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.full {
		return nil, nil
	}
	return v, err
}

// Failed reads of many events wait for one retry, not one each.
func TestWritePlanOneRetry(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm"},
		Sources: []plan.Source{{ID: "out", Submodel: "sm", Path: "Setpoint"}},
		Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}},
	}
	defer func(lo, hi time.Duration) { retryFirst, retryLongest = lo, hi }(retryFirst, retryLongest)
	retryFirst, retryLongest = 10*time.Millisecond, 50*time.Millisecond
	sources := &fakeSources{err: errors.New("forbidden")}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Devices = &fakeDevices{fakeSinks: newSinks()}
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	for i := range 20 {
		time.Sleep(5 * time.Millisecond)
		s.Trigger("sm", fmt.Sprint("event e", i))
	}
	time.Sleep(300 * time.Millisecond)
	before := sources.readCount()
	time.Sleep(500 * time.Millisecond)
	// One retry every 50ms reads about 10 times.
	if n := sources.readCount() - before; n > 20 {
		t.Errorf("%d reads in 500ms of retries", n)
	}
}

// splitSources fails every read of submodel "bad" and counts them.
type splitSources struct {
	fakeSources
	mu    sync.Mutex
	fails int
}

func (f *splitSources) Read(_ context.Context, src plan.Source) (any, error) {
	if src.Submodel == "bad" {
		f.mu.Lock()
		f.fails++
		f.mu.Unlock()
		return nil, errors.New("forbidden")
	}
	return 1.0, nil
}

// Events for another submodel of the plan do not end the backoff of a
// failing read.
func TestWritePlanBackoffKept(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"bad", "good"},
		Sources: []plan.Source{{ID: "a", Submodel: "bad", Path: "A"}, {ID: "b", Submodel: "good", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "a", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}},
	}
	defer func(first, longest time.Duration) { retryFirst, retryLongest = first, longest }(retryFirst, retryLongest)
	retryFirst, retryLongest = 10*time.Millisecond, 320*time.Millisecond
	sources := &splitSources{}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Devices = &fakeDevices{fakeSinks: newSinks()}
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	time.Sleep(700 * time.Millisecond) // the backoff reaches 320ms
	sources.mu.Lock()
	before := sources.fails
	sources.mu.Unlock()
	for i, stop := 0, time.Now().Add(1600*time.Millisecond); time.Now().Before(stop); i++ {
		s.Trigger("good", fmt.Sprint("event e", i))
		time.Sleep(5 * time.Millisecond)
	}
	sources.mu.Lock()
	n := sources.fails - before
	sources.mu.Unlock()
	// At 320ms, 1.6s has about 5 reads of the failing source.
	if n > 10 {
		t.Errorf("%d reads of the failing source in 1.6s; the backoff was reset", n)
	}
}

// While a read keeps failing, its backoff never drops back, however often
// reads of another submodel end around the retry.
func TestWritePlanBackoffNeverResets(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"bad", "good"},
		Sources: []plan.Source{{ID: "a", Submodel: "bad", Path: "A"}, {ID: "b", Submodel: "good", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "a", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}},
	}
	var mu sync.Mutex
	var delays []time.Duration
	defer func(first, longest time.Duration, f func(time.Duration, func()) *time.Timer) {
		retryFirst, retryLongest, afterFunc = first, longest, f
	}(retryFirst, retryLongest, afterFunc)
	retryFirst, retryLongest = time.Millisecond, 4*time.Millisecond
	afterFunc = func(d time.Duration, f func()) *time.Timer {
		mu.Lock()
		delays = append(delays, d)
		mu.Unlock()
		return time.AfterFunc(d, f)
	}
	s := NewSupervisor(&splitSources{}, newSinks(), quiet)
	s.Devices = &fakeDevices{fakeSinks: newSinks()}
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	for i, stop := 0, time.Now().Add(time.Second); time.Now().Before(stop); i++ {
		s.Trigger("good", fmt.Sprint("event e", i))
		goruntime.Gosched()
	}
	mu.Lock()
	defer mu.Unlock()
	capped := false
	for i, d := range delays {
		if capped && d < retryLongest {
			t.Fatalf("delay %d of %d dropped to %v: %v", i, len(delays), d, delays[max(0, i-5):i+1])
		}
		capped = capped || d == retryLongest
	}
	if !capped {
		t.Errorf("never reached %v: %v", retryLongest, delays)
	}
}
