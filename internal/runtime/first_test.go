// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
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
