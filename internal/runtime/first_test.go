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
