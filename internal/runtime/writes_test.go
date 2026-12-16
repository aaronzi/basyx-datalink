// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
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
		Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}},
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
	s.Trigger("other", "e0") // not followed
	s.Trigger("sm", "e1")
	waitFor(t, "the write", func() bool { return devices.get("out") == 6.0 })
	if devices.causes[0] != "event e1" || sources.readCount() != 2 {
		t.Errorf("cause %q, %d reads", devices.causes, sources.readCount())
	}

	// The same value again is no change.
	s.Trigger("sm", "e2")
	waitFor(t, "the read", func() bool { return sources.readCount() == 3 })
	time.Sleep(50 * time.Millisecond)
	if _, _, writes := devices.counts(); writes != 1 {
		t.Fatalf("%d writes", writes)
	}

	// A value DataLink wrote to the AAS itself is a loop: nothing is written.
	sources.mu.Lock()
	sources.value = 7
	sources.mu.Unlock()
	s.Trigger("sm", "e3")
	waitFor(t, "the loop", func() bool { _, loops, _ := devices.counts(); return loops == 1 })
	if _, _, writes := devices.counts(); writes != 1 {
		t.Fatalf("%d writes", writes)
	}
	waitFor(t, "failing", func() bool { st := s.Status(); return len(st) == 1 && st[0].State == "failing" })
	if st := s.Status()[0]; st.DeviceSinks["out"].Binding != "http" {
		t.Errorf("%+v", st)
	}

	s.Apply(context.Background(), nil)
	if len(devices.forgotten) != 1 {
		t.Errorf("forgotten %v", devices.forgotten)
	}
}
