// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// An event reads every source of its submodel, so a source that stays a
// loop comes with each change of the others, which are still written.
func TestWritePlanLoopKeepsOtherChanges(t *testing.T) {
	devices := &fakeDevices{fakeSinks: newSinks()}
	r, push := loopBatches(t, devices)
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"})
	push(update{source: "a", value: 7.0, cause: "e1"}, update{source: "b", value: 1.0, cause: "e1"})
	push(update{source: "a", value: 7.0, cause: "e2"}, update{source: "b", value: 2.0, cause: "e2"})
	push(update{source: "a", value: 7.0, cause: "e3"}, update{source: "b", value: 3.0, cause: "e3"})
	if v := devices.get("b"); v != 3.0 {
		t.Errorf("b got %v; state %+v", v, r.Status())
	}
}

// A loop ends when its source is set back, also while the mapping waits
// for a source.
func TestWritePlanLoopClearsWhileWaiting(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { out = s.a + s.b + s.c } end`),
		Sources: []plan.Source{{ID: "a", Submodel: "sm1", Path: "A"}, {ID: "b", Submodel: "sm2", Path: "B"}, {ID: "c", Submodel: "sm3", Path: "C"}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}},
	}
	wrote := func(_, path string, v any) (string, bool) { return "aimc#9", path == "A" && v == 7.0 }
	r := start(context.Background(), p, &fakeSources{}, newSinks(), &fakeDevices{fakeSinks: newSinks()}, wrote, quiet)
	t.Cleanup(r.Stop)
	push := func(us ...update) {
		r.mu.Lock()
		for _, u := range us {
			u.at = time.Now()
			r.latest[u.source] = u
		}
		r.mu.Unlock()
		r.wake <- struct{}{}
		time.Sleep(50 * time.Millisecond)
	}
	push(update{source: "a", value: 1.0, cause: "start"}, update{source: "b", value: 1.0, cause: "start"}, update{source: "c", cause: "start"})
	push(update{source: "a", value: 7.0, cause: "e1"})
	push(update{source: "b", value: 2.0, cause: "e2"})
	push(update{source: "a", value: 1.0, cause: "e3"})
	if st := r.Status(); st.State == "failing" {
		t.Errorf("a is set back, yet %s: %s", st.State, st.Error)
	}
}
