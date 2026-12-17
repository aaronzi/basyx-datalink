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
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

func pushTo(r *Runner) func(...update) {
	return func(us ...update) {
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

// An evaluation error stays after a loop in between ends.
func TestWritePlanErrorAfterLoop(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) if s.b == 5 then error("b may not be 5") end return { out = s.a + s.b } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sm", Path: "A"}, {ID: "b", Submodel: "sm", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}},
	}
	wrote := func(_, path string, v any) (string, bool) { return "aimc#9", path == "A" && v == 7.0 }
	r := start(context.Background(), p, &fakeSources{}, newSinks(), &fakeDevices{fakeSinks: newSinks()}, wrote, quiet)
	t.Cleanup(r.Stop)
	push := pushTo(r)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 1.0, cause: "e1"}, update{source: "b", value: 5.0, cause: "e1"})
	push(update{source: "a", value: 7.0, cause: "e2"}, update{source: "b", value: 5.0, cause: "e2"})
	push(update{source: "a", value: 1.0, cause: "e3"}, update{source: "b", value: 5.0, cause: "e3"})
	if st := r.Status(); st.State != "failing" {
		t.Errorf("b=5 still fails the mapping, yet the plan is %s", st.State)
	}
}

// A loop shows while another source is stale.
func TestWritePlanLoopWithStaleSource(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { out = s.a + (s.d or 0) } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sm", Path: "A"}, {ID: "d", Device: dev}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}},
	}
	wrote := func(_, path string, v any) (string, bool) { return "aimc#9", path == "A" && v == 7.0 }
	r := start(context.Background(), p, &fakeSources{}, newSinks(), &fakeDevices{fakeSinks: newSinks()}, wrote, quiet)
	t.Cleanup(r.Stop)
	push := pushTo(r)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "d", value: 1.0})
	push(update{source: "d", err: errors.New("device down")})
	push(update{source: "a", value: 7.0, cause: "e1"})
	if st := r.Status(); st.State != "failing" {
		t.Errorf("a holds DataLink's own write, yet the plan is %s: %s", st.State, st.Error)
	}
}

// A sink written past a loop does not show the loop with the next event.
func TestWritePlanLoopKeepsWrittenResult(t *testing.T) {
	sender := &recordingSender{}
	devices := writer.NewDevices(sender, 1000, quiet)
	r, push := loopBatches(t, devices)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 7.0, cause: "e1"}, update{source: "b", value: 2.0, cause: "e1"})
	time.Sleep(50 * time.Millisecond)
	push(update{source: "a", value: 7.0, cause: "e2"}, update{source: "b", value: 2.0, cause: "e2"})
	st := devices.Status(&r.plan)["b"]
	if st.Result != "written" {
		t.Errorf("b was written with 2, yet its result is %q: %s", st.Result, st.Error)
	}
}

// A loop ends when its source loses its value.
func TestWritePlanLoopEndsWhenEmptied(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { out = (s.a or 0) + s.b } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sm", Path: "A"}, {ID: "b", Submodel: "sm", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}}}
	wrote := func(_, path string, v any) (string, bool) { return "aimc#9", path == "A" && v == 7.0 }
	r := start(context.Background(), p, &fakeSources{}, newSinks(), &fakeDevices{fakeSinks: newSinks()}, wrote, quiet)
	t.Cleanup(r.Stop)
	push := pushTo(r)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 7.0, cause: "e1"}, update{source: "b", value: 1.0, cause: "e1"})
	push(update{source: "a", cause: "e2"}, update{source: "b", value: 2.0, cause: "e2"})
	if st := r.Status(); st.State != "running" {
		t.Errorf("%s: %s", st.State, st.Error)
	}
}
