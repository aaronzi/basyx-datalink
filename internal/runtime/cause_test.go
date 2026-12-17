// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// The loop error names a source that still loops.
func TestWritePlanLoopErrorOfLoopingSource(t *testing.T) {
	dev := func(x string) *aid.Property {
		return &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + x, Method: "PUT"}
	}
	p := plan.Plan{ID: "aimc#0", Fingerprint: "fp",
		Sources: []plan.Source{{ID: "a", Submodel: "sm", Path: "A"}, {ID: "b", Submodel: "sm", Path: "B"}},
		Sinks:   []plan.Sink{{ID: "a", Device: dev("a")}, {ID: "b", Device: dev("b")}}}
	wrote := func(_, _ string, v any) (string, bool) { return "aimc#9", v == 7.0 }
	r := start(context.Background(), p, &fakeSources{}, newSinks(), &fakeDevices{fakeSinks: newSinks()}, wrote, quiet)
	t.Cleanup(r.Stop)
	push := pushTo(r)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 7.0, cause: "event e1"})
	push(update{source: "b", value: 7.0, cause: "event e2"})
	push(update{source: "b", value: 1.0, cause: "e3"})
	if st := r.Status(); st.State != "failing" || !strings.Contains(st.Error, `source "a"`) {
		t.Errorf("%s: %s", st.State, st.Error)
	}
}

// A change that waits for a source is written with the event that made it.
func TestWritePlanOwedCause(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { out = s.a + s.d } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sa", Path: "A"}, {ID: "b", Submodel: "sa", Path: "B"}, {ID: "d", Device: dev}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}}}
	devices := &fakeDevices{fakeSinks: newSinks()}
	r := start(context.Background(), p, &fakeSources{}, newSinks(), devices, nil, quiet)
	t.Cleanup(r.Stop)
	push := pushTo(r)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"}, update{source: "d", value: 10.0})
	push(update{source: "d", err: errors.New("device down")})
	push(update{source: "a", value: 2.0, cause: "event e1"}, update{source: "b", value: 1.0, cause: "event e1"})
	push(update{source: "a", value: 2.0, cause: "event e2"}, update{source: "b", value: 1.0, cause: "event e2"}, update{source: "d", value: 10.0})
	devices.mu.Lock()
	defer devices.mu.Unlock()
	if devices.get("out") != 12.0 || len(devices.causes) == 0 || devices.causes[len(devices.causes)-1] != "event e1" {
		t.Errorf("wrote %v, causes %q", devices.get("out"), devices.causes)
	}
}

// While a change waits, the cause holds one entry per source, and a change
// found by a start read names its source.
func TestWritePlanCausesPerSource(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { out = s.a + s.d } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sa", Path: "A"}, {ID: "d", Device: dev}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}}}
	devices := &fakeDevices{fakeSinks: newSinks()}
	r := start(context.Background(), p, &fakeSources{}, newSinks(), devices, nil, quiet)
	t.Cleanup(r.Stop)
	push := pushTo(r)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "d", value: 10.0})
	push(update{source: "d", err: errors.New("device down")})
	for i := range 5 {
		push(update{source: "a", value: float64(i + 2), cause: fmt.Sprintf("event e%d", i)})
	}
	push(update{source: "d", value: 10.0})
	push(update{source: "a", value: 9.0, cause: "start"})
	devices.mu.Lock()
	defer devices.mu.Unlock()
	if got := devices.causes; len(got) != 2 || got[0] != "event e4" || got[1] != "source a" {
		t.Errorf("causes %q", got)
	}
}
