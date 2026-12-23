// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// readOnly runs a read-only plan of the sources a and b, whose values the
// test sends.
func readOnly(t *testing.T, script string) (*Runner, func(id string, v any, err error)) {
	p := plan.Plan{ID: "ro#0", Fingerprint: "ro", Script: compile(t, script),
		Sources: []plan.Source{{ID: "a"}, {ID: "b"}}, Sinks: []plan.Sink{{ID: "out"}}}
	src := &twoSources{deliver: map[string]endpoint.Deliver{}}
	r := Start(context.Background(), p, src, newSinks(), quiet)
	t.Cleanup(r.Stop)
	waitFor(t, "subscriptions", func() bool { src.mu.Lock(); defer src.mu.Unlock(); return len(src.deliver) == 2 })
	return r, func(id string, v any, err error) {
		src.send(id, v, err)
		time.Sleep(60 * time.Millisecond)
	}
}

// As before writes, a stale source replaces an earlier error of a
// read-only plan, and waiting for a source keeps the state.
func TestReadOnlyStates(t *testing.T) {
	r, send := readOnly(t, `function aimc_main(s) if s.a == 5 then error("a may not be 5") end return { out = s.a + s.b } end`)
	send("b", 1.0, nil)
	send("a", 5.0, nil)
	if st := r.Status(); st.State != "failing" {
		t.Fatalf("a=5: %+v", st)
	}
	send("b", nil, errors.New("b is down"))
	send("a", 6.0, nil)
	if st := r.Status(); st.State != "degraded" || st.Source != "b" {
		t.Errorf("b down: %s %s %s", st.State, st.Source, st.Error)
	}

	r, send = readOnly(t, `function aimc_main(s) return { out = s.a + s.b } end`)
	send("a", 1.0, nil)
	send("a", nil, errors.New("a is down"))
	send("a", 2.0, nil)
	if st := r.Status(); st.State != "degraded" {
		t.Errorf("waiting for b: %s %s", st.State, st.Error)
	}
	send("b", 1.0, nil)
	if st := r.Status(); st.State != "running" {
		t.Errorf("b=1: %s %s", st.State, st.Error)
	}
}
