// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// A first value that comes with another source's change is taken silently.
func TestWritePlanFirstValueWithChange(t *testing.T) {
	dev := func() *aid.Property {
		return &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Sources: []plan.Source{{ID: "a", Submodel: "sa", Path: "A"}, {ID: "b", Submodel: "sb", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "a", Device: dev()}, {ID: "b", Device: dev()}},
	}
	devices := &fakeDevices{fakeSinks: newSinks()}
	r := start(context.Background(), p, &fakeSources{}, newSinks(), devices, nil, quiet)
	defer r.Stop()
	r.send(update{source: "a", value: 1.0})
	waitFor(t, "prime", func() bool { n, _, _ := devices.counts(); return n == 1 })
	r.mu.Lock()
	r.latest["a"] = update{source: "a", value: 2.0, at: time.Now()}
	r.latest["b"] = update{source: "b", value: 5.0, at: time.Now(), cause: "start"}
	r.mu.Unlock()
	r.wake <- struct{}{}
	waitFor(t, "write", func() bool { _, _, w := devices.counts(); return w >= 1 })
	if len(devices.primed) < 2 || devices.primed[1]["b"] != 5.0 {
		t.Errorf("the start value of b was not primed: %v", devices.primed)
	}
}

// After a loop in the start read, the next value is a change and is written.
func TestWritePlanLoopAtStart(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm"},
		Sources: []plan.Source{{ID: "out", Submodel: "sm", Path: "Setpoint"}},
		Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}},
	}
	sources := &fakeSources{value: 7}
	devices := &fakeDevices{fakeSinks: newSinks()}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Devices = devices
	s.WroteTo = func(_, _ string, v any) (string, bool) { return "aimc#9", v == 7.0 }
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "the loop", func() bool { _, loops, _ := devices.counts(); return loops == 1 })
	sources.mu.Lock()
	sources.value = 8
	sources.mu.Unlock()
	s.Trigger("sm", "e1")
	waitFor(t, "the read", func() bool { return sources.readCount() == 2 })
	time.Sleep(100 * time.Millisecond)
	_, _, writes := devices.counts()
	if writes != 1 {
		t.Fatalf("the change 7 -> 8 was not written")
	}
}

// A change made while another source has no value is written once it has one.
func TestWritePlanChangeWhileSourceFails(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { out = s.a + s.d } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sa", Path: "A"}, {ID: "d", Device: dev}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}},
	}
	devices := &fakeDevices{fakeSinks: newSinks()}
	r := start(context.Background(), p, &fakeSources{}, newSinks(), devices, nil, quiet)
	defer r.Stop()
	push := func(u update) {
		r.mu.Lock()
		u.at = time.Now()
		r.latest[u.source] = u
		r.mu.Unlock()
		r.wake <- struct{}{}
		time.Sleep(50 * time.Millisecond)
	}
	push(update{source: "a", value: 1.0, cause: "start"})
	push(update{source: "d", value: 10.0})
	push(update{source: "d", err: errors.New("device down")})
	push(update{source: "a", value: 2.0, cause: "e1"}) // the operator's change
	push(update{source: "d", value: 10.0})             // the device is back, same value
	time.Sleep(100 * time.Millisecond)
	_, _, writes := devices.counts()
	if writes == 0 {
		t.Fatal("the change of a to 2 was never written")
	}
}

// loopBatches runs a plan of two sources in one submodel, whose source A
// holds DataLink's own write when it is 7, and gives a function that hands
// the runner one batch.
func loopBatches(t *testing.T, devices Devices) (*Runner, func(...update)) {
	t.Helper()
	dev := func(x string) *aid.Property {
		return &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + x, Method: "PUT"}
	}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Sources: []plan.Source{{ID: "a", Submodel: "sm", Path: "A"}, {ID: "b", Submodel: "sm", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "a", Device: dev("a")}, {ID: "b", Device: dev("b")}},
	}
	wrote := func(_, path string, v any) (string, bool) { return "aimc#9", path == "A" && v == 7.0 }
	r := start(context.Background(), p, &fakeSources{}, newSinks(), devices, wrote, quiet)
	t.Cleanup(r.Stop)
	return r, func(us ...update) {
		r.mu.Lock()
		for _, u := range us {
			u.at = time.Now()
			r.latest[u.source] = u
		}
		r.mu.Unlock()
		r.wake <- struct{}{}
		time.Sleep(50 * time.Millisecond)
	}
}

// A change of another source in a batch with a loop is written later.
func TestWritePlanChangeWithLoop(t *testing.T) {
	devices := &fakeDevices{fakeSinks: newSinks()}
	_, push := loopBatches(t, devices)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 7.0, cause: "e1"}, update{source: "b", value: 2.0, cause: "e1"})
	push(update{source: "a", value: 1.0, cause: "e2"}, update{source: "b", value: 2.0, cause: "e2"})
	if v := devices.get("b"); v != 2.0 {
		t.Errorf("b got %v", v)
	}
}

// A start value in a batch with a loop is primed, not sent.
func TestWritePlanStartValueWithLoop(t *testing.T) {
	sender := &recordingSender{}
	_, push := loopBatches(t, writer.NewDevices(sender, 1000, quiet))
	push(update{source: "a", value: 7.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 3.0, cause: "e1"})
	time.Sleep(100 * time.Millisecond)
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if !slices.Equal(sender.sent, []string{"http://device.local/a=3"}) {
		t.Errorf("sent %q", sender.sent)
	}
}

// recordingSender writes every request and keeps what it sent.
type recordingSender struct {
	mu   sync.Mutex
	sent []string
}

func (s *recordingSender) Prepare(_ context.Context, d *aid.Property, v any) (*endpoint.Request, error) {
	r := endpoint.TargetOf(d)
	r.Payload = fmt.Sprint(v)
	return r, nil
}

func (s *recordingSender) Send(_ context.Context, d *aid.Property, r *endpoint.Request) endpoint.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, d.Href+"="+r.Payload)
	return endpoint.Outcome{Result: endpoint.Written, Reached: true}
}

// A change made before another source's first value is written once that
// value comes, with the device writer that skips unchanged values.
func TestWritePlanChangeBeforeFirstValue(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { out = s.a + s.d } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sa", Path: "A"}, {ID: "d", Device: dev}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}},
	}
	sender := &recordingSender{}
	r := start(context.Background(), p, &fakeSources{}, newSinks(), writer.NewDevices(sender, 1000, quiet), nil, quiet)
	defer r.Stop()
	push := func(u update) {
		r.mu.Lock()
		u.at = time.Now()
		r.latest[u.source] = u
		r.mu.Unlock()
		r.wake <- struct{}{}
		time.Sleep(50 * time.Millisecond)
	}
	push(update{source: "a", value: 1.0, cause: "start"})
	push(update{source: "a", value: 2.0, cause: "e1"}) // the operator's change, d has no value yet
	push(update{source: "d", value: 10.0})
	time.Sleep(100 * time.Millisecond)
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if !slices.Equal(sender.sent, []string{"http://device.local/x=12"}) {
		t.Errorf("sent %q", sender.sent)
	}
}

// After a loop, a source set back to its value from before ends it, though
// there is nothing to write.
func TestWritePlanLoopClears(t *testing.T) {
	r, push := loopBatches(t, &fakeDevices{fakeSinks: newSinks()})
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 7.0, cause: "e1"})
	if st := r.Status(); st.State != "failing" {
		t.Fatalf("after the loop: %+v", st)
	}
	push(update{source: "a", value: 1.0, cause: "e2"})
	if st := r.Status(); st.State != "running" {
		t.Errorf("%s: %s", st.State, st.Error)
	}
}
