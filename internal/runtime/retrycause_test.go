// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

type stepSources struct {
	fakeSources
	mu    sync.Mutex
	steps []func() (any, error)
	n     int
}

func (f *stepSources) Read(context.Context, plan.Source) (any, error) {
	f.mu.Lock()
	step := f.steps[min(f.n, len(f.steps)-1)]
	f.n++
	f.mu.Unlock()
	return step()
}

func (f *stepSources) count() int { f.mu.Lock(); defer f.mu.Unlock(); return f.n }

func TestWritePlanRetryKeepsNewerCause(t *testing.T) {
	defer func(lo, hi time.Duration) { retryFirst, retryLongest = lo, hi }(retryFirst, retryLongest)
	retryFirst, retryLongest = 200*time.Millisecond, 200*time.Millisecond
	release := make(chan struct{})
	src := &stepSources{steps: []func() (any, error){
		func() (any, error) { return 1.0, nil },                     // start
		func() (any, error) { return nil, errors.New("forbidden") }, // e1
		func() (any, error) { <-release; return 1.0, nil },          // e2, blocks
		func() (any, error) { return 2.0, nil },                     // next pass
	}}
	p := plan.Plan{ID: "aimc#0", Fingerprint: "fp", Follows: []string{"sm"},
		Sources: []plan.Source{{ID: "out", Submodel: "sm", Path: "Setpoint"}},
		Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}}}
	devices := &fakeDevices{fakeSinks: newSinks()}
	r := start(context.Background(), p, src, newSinks(), devices, nil, quiet)
	t.Cleanup(r.Stop)
	waitFor(t, "start", func() bool { return src.count() == 1 })
	time.Sleep(50 * time.Millisecond)
	r.trigger(r.ctx, "sm", "event e1")
	waitFor(t, "e1", func() bool { return src.count() == 2 })
	time.Sleep(20 * time.Millisecond)
	r.trigger(r.ctx, "sm", "event e2")
	waitFor(t, "e2", func() bool { return src.count() == 3 })
	r.trigger(r.ctx, "sm", "event e3")
	time.Sleep(300 * time.Millisecond) // the retry fires while e2 reads
	close(release)
	waitFor(t, "write", func() bool { return devices.get("out") == 2.0 })
	devices.mu.Lock()
	defer devices.mu.Unlock()
	if len(devices.causes) == 0 || devices.causes[len(devices.causes)-1] != "event e3" {
		t.Errorf("causes %q, want the last to be event e3", devices.causes)
	}
}
