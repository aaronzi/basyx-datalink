// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package writer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// fakeDevice answers writes with the outcomes queued per target, written
// once they run out.
type fakeDevice struct {
	mu       sync.Mutex
	sent     []string // target=value
	outcomes map[string][]endpoint.Outcome
	block    chan struct{} // if set, each Send waits for it
	started  chan struct{} // if set, gets each Send as it starts
}

func (f *fakeDevice) Prepare(_ context.Context, d *aid.Property, v any) (*endpoint.Request, error) {
	if v == "unfit" {
		return nil, errors.New("does not fit")
	}
	r := endpoint.TargetOf(d)
	r.Payload = fmt.Sprint(v)
	return r, nil
}

func (f *fakeDevice) Send(_ context.Context, d *aid.Property, r *endpoint.Request) endpoint.Outcome {
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, d.Href+"="+r.Payload)
	if q := f.outcomes[d.Href]; len(q) > 0 {
		f.outcomes[d.Href] = q[1:]
		return q[0]
	}
	return endpoint.Outcome{Result: endpoint.Written, Reached: true}
}

func (f *fakeDevice) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

func newDevices(f *fakeDevice) *Devices {
	w := NewDevices(f, 1000, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.backoff = time.Millisecond
	return w
}

func writePlan(ordered bool, sinks ...string) *plan.Plan {
	p := &plan.Plan{ID: "aimc#0", Fingerprint: "fp", Ordered: ordered}
	for _, s := range sinks {
		p.Sinks = append(p.Sinks, plan.Sink{ID: s, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + s, Method: "PUT"}})
	}
	return p
}

// settle waits until the device got want, and checks that it got no more.
func settle(t *testing.T, f *fakeDevice, want ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.got()) < len(want) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := f.got(); !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

func TestDevicesSkipUnchanged(t *testing.T) {
	f := &fakeDevice{}
	w := newDevices(f)
	p := writePlan(false, "a", "b")
	w.Prime(p, map[string]any{"a": 1.0, "b": 2.0})
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": 3.0})
	settle(t, f, "http://device.local/b=3")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": 3.0})
	settle(t, f, "http://device.local/b=3")
	// The result is recorded after the send; under load that takes a while.
	st := w.Status(p)
	for deadline := time.Now().Add(5 * time.Second); (st["b"].Result != endpoint.Written || st["b"].Pending != nil) && time.Now().Before(deadline); st = w.Status(p) {
		time.Sleep(time.Millisecond)
	}
	if st["b"].Result != endpoint.Written || st["b"].Pending != nil || st["a"].Last == nil || st["a"].Result != "" {
		t.Fatalf("%+v", st)
	}
	if v, _, ok := w.Written(p, "b"); !ok || v != "3" {
		t.Errorf("written %v %v", v, ok)
	}
}

func TestDevicesRetries(t *testing.T) {
	failed := endpoint.Outcome{Result: endpoint.Failed, Err: errors.New("down")}
	f := &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/a": {failed, failed}}}
	w := newDevices(f)
	p := writePlan(false, "a")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	settle(t, f, "http://device.local/a=1", "http://device.local/a=1", "http://device.local/a=1")
	if sink, _, _ := w.Failure(p); sink != "" {
		t.Errorf("failing %s after a write went through", sink)
	}
}

func TestDevicesRefusedIsNotRetried(t *testing.T) {
	f := &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/a": {{Result: endpoint.Refused, Answer: "400 Bad Request", Reached: true}}}}
	w := newDevices(f)
	p := writePlan(false, "a")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	settle(t, f, "http://device.local/a=1")
	if st := w.Status(p)["a"]; st.Result != endpoint.Refused || st.Answer != "400 Bad Request" {
		t.Fatalf("%+v", st)
	}
	if sink, _, err := w.Failure(p); sink != "a" || err == nil {
		t.Errorf("failure %s %v", sink, err)
	}
	// The same value is not sent again; another one is.
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	_ = w.Write(context.Background(), p, map[string]any{"a": 2.0})
	settle(t, f, "http://device.local/a=1", "http://device.local/a=2")
	// A value DataLink can not write is refused without sending.
	_ = w.Write(context.Background(), p, map[string]any{"a": "unfit"})
	settle(t, f, "http://device.local/a=1", "http://device.local/a=2")
	if st := w.Status(p)["a"]; st.Result != endpoint.Refused || st.Error != "does not fit" {
		t.Fatalf("%+v", st)
	}
}

func TestDevicesPostIsNotRepeated(t *testing.T) {
	unclear := endpoint.Outcome{Result: endpoint.Failed, Err: errors.New("timeout"), Reached: true}
	f := &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/a": {unclear}, "http://device.local/b": {unclear}}}
	w := newDevices(f)
	p := writePlan(false, "a", "b")
	p.Sinks[0].Device.Method = "POST"
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": 1.0})
	// PUT is sent again; POST may have gone through, so its outcome is
	// unknown. The sinks are written each on its own, in any order.
	deadline := time.Now().Add(5 * time.Second)
	for len(f.got()) < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	got := f.got()
	slices.Sort(got)
	if !slices.Equal(got, []string{"http://device.local/a=1", "http://device.local/b=1", "http://device.local/b=1"}) {
		t.Fatalf("sent %q", got)
	}
	if st := w.Status(p)["a"]; st.Result != Unknown {
		t.Fatalf("%+v", st)
	}
}

func TestDevicesOrdered(t *testing.T) {
	f := &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/b": {{Result: endpoint.Refused, Reached: true}}}}
	w := newDevices(f)
	p := writePlan(true, "a", "b", "c")
	w.Prime(p, map[string]any{"a": 1.0, "b": 2.0, "c": 3.0})
	// All are written in order, unchanged ones too; a refusal ends the sequence.
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": 2.0, "c": 3.0})
	settle(t, f, "http://device.local/a=1", "http://device.local/b=2")
	if st := w.Status(p)["c"]; st.Result != "" || st.Pending != nil {
		t.Errorf("c: %+v", st)
	}
}

func TestDevicesNewestWaits(t *testing.T) {
	f := &fakeDevice{block: make(chan struct{}), started: make(chan struct{}, 10)}
	w := newDevices(f)
	p := writePlan(false, "a")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	<-f.started
	for _, v := range []float64{2, 3, 4} {
		_ = w.Write(context.Background(), p, map[string]any{"a": v})
	}
	close(f.block)
	settle(t, f, "http://device.local/a=1", "http://device.local/a=4")
}

func TestDevicesRateLimit(t *testing.T) {
	f := &fakeDevice{}
	w := NewDevices(f, 20, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p := writePlan(false, "a", "b", "c")
	// Three sinks of one endpoint: 50 ms apart.
	start := time.Now()
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": 1.0, "c": 1.0})
	// Sinks without order are written each on its own, in any order.
	deadline := time.Now().Add(5 * time.Second)
	for len(f.got()) < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := f.got(); len(got) != 3 {
		t.Fatalf("sent %q", got)
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Errorf("three writes in %v", d)
	}
}

func TestDevicesOwnerAndForget(t *testing.T) {
	f := &fakeDevice{}
	w := newDevices(f)
	w.Owns = func(string) bool { return false }
	p := writePlan(false, "a")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	settle(t, f)
	if st := w.Status(p)["a"]; st.Pending != nil {
		t.Errorf("pending %+v", st.Pending)
	}

	failed := endpoint.Outcome{Result: endpoint.Failed, Err: errors.New("down")}
	f = &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/a": slices.Repeat([]endpoint.Outcome{failed}, 1000)}}
	w = newDevices(f)
	w.backoff = 50 * time.Millisecond
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	settle(t, f, "http://device.local/a=1")
	w.Forget(p)
	time.Sleep(200 * time.Millisecond)
	if n := len(f.got()); n != 1 {
		t.Errorf("%d writes after Forget", n)
	}
	// A stopping plan queues nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.Write(ctx, p, map[string]any{"a": 2.0}); err == nil {
		t.Error("queued with ctx done")
	}
}

func TestDevicesLoop(t *testing.T) {
	w := newDevices(&fakeDevice{})
	p := writePlan(false, "a")
	w.MarkLoop(p, errors.New(`source "x" got DataLink's own write`))
	if st := w.Status(p)["a"]; st.Result != Loop {
		t.Fatalf("%+v", st)
	}
	// The runner keeps the plan failing while values are loops; the writer
	// does not, or a sink whose value does not change would stay failing.
	if sink, _, _ := w.Failure(p); sink != "" {
		t.Errorf("failure %s", sink)
	}
}

// A value equal to the one in flight is not written again.
func TestDevicesSameValueInFlight(t *testing.T) {
	f := &fakeDevice{block: make(chan struct{}), started: make(chan struct{}, 10)}
	w := newDevices(f)
	p := writePlan(false, "a", "b")
	w.Prime(p, map[string]any{"a": 1.0, "b": 6.0})
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": 7.0}) // b changed
	<-f.started                                                              // b=7 in flight
	_ = w.Write(context.Background(), p, map[string]any{"a": 2.0, "b": 7.0}) // a changed, b same
	<-f.started                                                              // a=2
	f.block <- struct{}{}
	f.block <- struct{}{}
	go func() {
		for range f.started {
			f.block <- struct{}{}
		}
	}()
	// The sinks are written each on its own, in any order; b=7 only once.
	deadline := time.Now().Add(5 * time.Second)
	for len(f.got()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	got := f.got()
	slices.Sort(got)
	if !slices.Equal(got, []string{"http://device.local/a=2", "http://device.local/b=7"}) {
		t.Fatalf("sent %q", got)
	}
}

// A sequence replaced by a newer one leaves the newer one's pending values.
func TestDevicesOrderedPendingOfNewer(t *testing.T) {
	failed := endpoint.Outcome{Result: endpoint.Failed, Err: errors.New("down")}
	f := &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/a": {failed}}, started: make(chan struct{}, 10)}
	w := newDevices(f)
	w.backoff = time.Second
	p := writePlan(true, "a", "b")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": true})
	<-f.started // a=1 fails, then waits for the retry
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	f.block = make(chan struct{})
	f.mu.Unlock()
	_ = w.Write(context.Background(), p, map[string]any{"a": 2.0, "b": true})
	<-f.started // the newer sequence writes a=2, blocked
	time.Sleep(20 * time.Millisecond)
	st := w.Status(p)["b"]
	close(f.block)
	if st.Pending == nil {
		t.Errorf("b=true waits behind a=2, but its pending value is gone")
	}
}

// A sink whose retry a newer sequence cuts short has no pending value left.
func TestDevicesOrderedRetryCutShort(t *testing.T) {
	failed := endpoint.Outcome{Result: endpoint.Failed, Err: errors.New("down")}
	f := &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/a": {failed}}, started: make(chan struct{}, 10)}
	w := newDevices(f)
	w.backoff = time.Second
	p := writePlan(true, "a", "b")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0, "b": true})
	<-f.started // a=1 fails, waits for the retry
	time.Sleep(20 * time.Millisecond)
	// The newer evaluation returns only b.
	_ = w.Write(context.Background(), p, map[string]any{"b": false})
	settle(t, f, "http://device.local/a=1", "http://device.local/b=false")
	if st := w.Status(p)["a"]; st.Pending != nil {
		t.Errorf("a shows pending %v, but nothing will write it", st.Pending.Value)
	}
}

// After a POST with an unknown outcome, the same value is not sent again.
func TestDevicesUnknownNotRepeated(t *testing.T) {
	unclear := endpoint.Outcome{Result: endpoint.Failed, Err: errors.New("timeout"), Reached: true}
	f := &fakeDevice{outcomes: map[string][]endpoint.Outcome{"http://device.local/a": {unclear}}}
	w := newDevices(f)
	p := writePlan(false, "a")
	p.Sinks[0].Device.Method = "POST"
	w.Prime(p, map[string]any{"a": 0.0})
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	settle(t, f, "http://device.local/a=1")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	settle(t, f, "http://device.local/a=1")
}

// A waiting sequence replaced by a newer one leaves no pending value of its own.
func TestDevicesReplacedOrderedJob(t *testing.T) {
	f := &fakeDevice{block: make(chan struct{}), started: make(chan struct{}, 10)}
	w := newDevices(f)
	p := writePlan(true, "setpoint", "trigger")
	_ = w.Write(context.Background(), p, map[string]any{"setpoint": 1.0, "trigger": true})
	<-f.started                                                                            // the first sequence sends setpoint
	_ = w.Write(context.Background(), p, map[string]any{"setpoint": 2.0, "trigger": true}) // waits
	_ = w.Write(context.Background(), p, map[string]any{"setpoint": 3.0})                  // replaces it
	close(f.block)
	settle(t, f, "http://device.local/setpoint=1", "http://device.local/trigger=true", "http://device.local/setpoint=3")
	if st := w.Status(p)["trigger"]; st.Pending != nil {
		t.Errorf("trigger pending %v", st.Pending.Value)
	}
}

// A value equal to the one on its way, queued after another, is not written twice.
func TestDevicesSameValueAfterReplace(t *testing.T) {
	f := &fakeDevice{block: make(chan struct{}), started: make(chan struct{}, 10)}
	w := newDevices(f)
	p := writePlan(false, "a")
	w.Prime(p, map[string]any{"a": 1.0})
	_ = w.Write(context.Background(), p, map[string]any{"a": 5.0})
	<-f.started                                                    // 5 is on its way
	_ = w.Write(context.Background(), p, map[string]any{"a": 6.0}) // waits
	_ = w.Write(context.Background(), p, map[string]any{"a": 5.0}) // replaces 6
	close(f.block)
	settle(t, f, "http://device.local/a=5")
	if st := w.Status(p)["a"]; st.Pending != nil {
		t.Errorf("pending %v", st.Pending.Value)
	}
}

// A newer value replaces one that waits for the rate limit.
func TestDevicesNewerReplacesRateLimited(t *testing.T) {
	f := &fakeDevice{}
	w := NewDevices(f, 2, slog.New(slog.NewTextHandler(io.Discard, nil))) // 500 ms apart
	p := writePlan(false, "a")
	_ = w.Write(context.Background(), p, map[string]any{"a": 1.0})
	time.Sleep(50 * time.Millisecond)
	_ = w.Write(context.Background(), p, map[string]any{"a": 2.0}) // waits for its slot
	time.Sleep(50 * time.Millisecond)
	_ = w.Write(context.Background(), p, map[string]any{"a": 3.0})
	settle(t, f, "http://device.local/a=1", "http://device.local/a=3")
}

// Values that change faster than the rate limit are still written at its
// pace, not held back until they stop changing.
func TestDevicesRateLimitKeepsPace(t *testing.T) {
	f := &fakeDevice{}
	w := NewDevices(f, 10, slog.New(slog.NewTextHandler(io.Discard, nil))) // 100 ms apart
	p := writePlan(false, "a")
	for i := range 40 {
		_ = w.Write(context.Background(), p, map[string]any{"a": float64(i)})
		time.Sleep(30 * time.Millisecond)
	}
	if n := len(f.got()); n < 6 {
		t.Errorf("%d writes in 1.2s at 10 per second", n)
	}
}

func TestRepeatable(t *testing.T) {
	for _, c := range []struct {
		name string
		d    *aid.Property
		want bool
	}{
		{"HTTP PUT", &aid.Property{Binding: aid.BindingHTTP, Method: "PUT"}, true},
		{"HTTP POST", &aid.Property{Binding: aid.BindingHTTP, Method: "POST"}, false},
		{"Modbus", &aid.Property{Binding: aid.BindingModbus}, true},
		{"CAN frame", &aid.Property{Binding: aid.BindingCAN, CAN: &aid.CAN{}}, false},
		{"EtherNet/IP write", &aid.Property{Binding: aid.BindingENIP, ENIP: &aid.ENIP{}}, false},
		{"S7 write", &aid.Property{Binding: aid.BindingS7, S7: &aid.S7{}}, false},
		{"BACnet WriteProperty", &aid.Property{Binding: aid.BindingBACnet, BACnet: &aid.BACnet{}}, false},
		{"IO-Link process data", &aid.Property{Binding: aid.BindingIOLink, Method: "POST", IOLink: &aid.IOLink{}}, true},
		{"IO-Link setting", &aid.Property{Binding: aid.BindingIOLink, Method: "POST", IOLink: &aid.IOLink{Parameter: true}}, true},
		{"IO-Link command", &aid.Property{Binding: aid.BindingIOLink, Method: "POST", IOLink: &aid.IOLink{Parameter: true, Command: true}}, false},
	} {
		if got := repeatable(c.d); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestDeviceObservations(t *testing.T) {
	f := &fakeDevice{started: make(chan struct{}, 2), block: make(chan struct{})}
	defer close(f.block)
	w := newDevices(f)
	p := writePlan(false, "a")
	defer w.Forget(p)
	for i := 1; i <= 2; i++ {
		ctx := WithObservations(t.Context(), map[string]*Observation{"a": {Sequence: uint64(i)}})
		if err := w.Write(ctx, p, map[string]any{"a": i}); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			select {
			case <-f.started:
			case <-time.After(time.Second):
				t.Fatal("first send")
			}
		}
	}
	if d := w.Delivery(p, "a"); d.Active == nil || d.Active.Sequence != 1 || d.Pending == nil || d.Pending.Sequence != 2 || d.Written != nil {
		t.Fatal(d)
	}
	f.block <- struct{}{}
	select {
	case <-f.started:
	case <-time.After(time.Second):
		t.Fatal("second send")
	}
	if d := w.Status(p)["a"].Delivery; d.Active == nil || d.Active.Sequence != 2 || d.Pending != nil || d.Written == nil || d.Written.Sequence != 1 || d.Value != "1" {
		t.Fatal(d)
	}
}
