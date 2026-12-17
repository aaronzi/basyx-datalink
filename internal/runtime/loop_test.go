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
)

type byPath struct {
	*fakeSources
	m      sync.Mutex
	values map[string]float64
}

func (b *byPath) Read(_ context.Context, src plan.Source) (any, error) {
	b.m.Lock()
	defer b.m.Unlock()
	return b.values[src.Path], nil
}

func (b *byPath) set(path string, v float64) {
	b.m.Lock()
	b.values[path] = v
	b.m.Unlock()
}

// A value from DataLink's own write is not written with a change of another source either.
func TestWritePlanLoopValueStaysOut(t *testing.T) {
	dev := func(x string) *aid.Property {
		return &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + x, Method: "PUT"}
	}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm", "sm2"},
		Sources: []plan.Source{{ID: "a", Submodel: "sm", Path: "A"}, {ID: "b", Submodel: "sm2", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "a", Device: dev("a")}, {ID: "b", Device: dev("b")}},
	}
	sources := &byPath{fakeSources: &fakeSources{}, values: map[string]float64{"A": 1, "B": 1}}
	devices := &fakeDevices{fakeSinks: newSinks()}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Devices = devices
	s.WroteTo = func(_, path string, v any) (string, bool) {
		return "aimc#9", path == "A" && v == 7.0 // DataLink's read plan wrote 7 to A
	}
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p, feeder("http://device.local/a", "sm", "A")})
	waitFor(t, "priming", func() bool { primed, _, _ := devices.counts(); return primed >= 1 })
	time.Sleep(50 * time.Millisecond)

	sources.set("A", 7) // from DataLink's own AAS write
	s.Trigger("sm", "event e1")
	waitFor(t, "the loop", func() bool { _, loops, _ := devices.counts(); return loops == 1 })

	sources.set("B", 2) // a person changes B
	s.Trigger("sm2", "event e2")
	waitFor(t, "the write of b", func() bool { return devices.get("b") == 2.0 })
	time.Sleep(20 * time.Millisecond)
	// The fake records every value; the real writer skips the unchanged 1.
	if v := devices.get("a"); v == 7.0 {
		t.Errorf("sink a got %v, the value DataLink wrote to A itself", v)
	}
}

// feeder is DataLink's read plan aimc#9: it reads the device node, an HTTP
// URL, and writes the value to the AAS element.
func feeder(node, submodel, path string) plan.Plan {
	return plan.Plan{
		ID: "aimc#9", Fingerprint: "fp9",
		Sources: []plan.Source{{ID: "in", Device: &aid.Property{AIDSubmodelID: "aid", Interface: node, Binding: aid.BindingHTTP, Href: node}, Node: node}},
		Sinks:   []plan.Sink{{ID: "in", Submodel: submodel, Path: path}},
	}
}

// A value another AIMC wrote to the AAS from a device the plan does not
// write to is passed on: a chain, no loop.
func TestWritePlanPassesOnChain(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm"},
		Sources: []plan.Source{{ID: "speed", Submodel: "sm", Path: "Temperature"}},
		Sinks:   []plan.Sink{{ID: "speed", Device: &aid.Property{AIDSubmodelID: "aid", Interface: "Fan", Binding: aid.BindingHTTP, Href: "http://fan.local/speed", Method: "PUT"}}},
	}
	sources := &byPath{fakeSources: &fakeSources{}, values: map[string]float64{"Temperature": 20}}
	devices := &fakeDevices{fakeSinks: newSinks()}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Devices = devices
	s.WroteTo = func(_, path string, v any) (string, bool) {
		return "aimc#9", path == "Temperature" && v == 25.0 // aimc#9 wrote the sensor's 25
	}
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p, feeder("http://sensor.local/temperature", "sm", "Temperature")})
	waitFor(t, "priming", func() bool { primed, _, _ := devices.counts(); return primed >= 1 })

	sources.set("Temperature", 25)
	s.Trigger("sm", "event e1")
	waitFor(t, "the write", func() bool { return devices.get("speed") == 25.0 })
	if _, loops, _ := devices.counts(); loops != 0 {
		t.Errorf("%d loops", loops)
	}
}
