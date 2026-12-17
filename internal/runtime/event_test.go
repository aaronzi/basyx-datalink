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
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// slowByPath reads like an AAS server: a few ms per GET.
type slowByPath struct{ *byPath }

func (s slowByPath) Read(ctx context.Context, src plan.Source) (any, error) {
	time.Sleep(5 * time.Millisecond)
	return s.byPath.Read(ctx, src)
}

// One event that changes two sources of one submodel is evaluated once,
// with both new values.
func TestWritePlanOneEventOneEvaluation(t *testing.T) {
	dev := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/target", Method: "PUT"}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm"},
		Script:  compile(t, `function aimc_main(s) return { out = s.position + s.offset } end`),
		Sources: []plan.Source{{ID: "position", Submodel: "sm", Path: "Position"}, {ID: "offset", Submodel: "sm", Path: "Offset"}},
		Sinks:   []plan.Sink{{ID: "out", Device: dev}},
	}
	sources := slowByPath{&byPath{fakeSources: &fakeSources{}, values: map[string]float64{"Position": 100, "Offset": 0}}}
	sender := &recordingSender{}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Devices = writer.NewDevices(sender, 1000, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	time.Sleep(100 * time.Millisecond) // primed with 100
	// One PUT of the submodel: position 200, offset -100; the target stays 100.
	sources.set("Position", 200)
	sources.set("Offset", -100)
	s.Trigger("sm", "event e1")
	time.Sleep(200 * time.Millisecond)
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.sent) != 0 {
		t.Errorf("the device got %q for one change that keeps the target at 100", sender.sent)
	}
}
