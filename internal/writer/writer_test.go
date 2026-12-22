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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/telemetrytest"
)

type recorder struct {
	mu       sync.Mutex
	writes   []string
	attempts int
	times    []time.Time
	fail     int
	failWith error
	gate     chan struct{} // if set, each write waits for it after counting
}

func (r *recorder) patch(_ context.Context, s plan.Sink, p types.IProperty) error {
	r.mu.Lock()
	r.attempts++
	r.times = append(r.times, time.Now())
	gate := r.gate
	r.mu.Unlock()
	if gate != nil {
		<-gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail > 0 {
		r.fail--
		return r.failWith
	}
	r.writes = append(r.writes, s.Submodel+"="+*p.Value())
	return nil
}

func (r *recorder) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.writes...)
}

func newWriter(r *recorder) *Writer {
	w := New(aasclient.Repository{}, 1000, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.patch = func(ctx context.Context, s plan.Sink, p types.IProperty) (string, error) {
		var url string
		if w.endpoint != nil {
			url = w.endpoint(s.Submodel)
		}
		return url, r.patch(ctx, s, p)
	}
	w.backoff = 10 * time.Millisecond
	w.recheck = 10 * time.Millisecond
	return w
}

// write writes one value of the plan, as a plan with that one sink.
func write(w *Writer, p *plan.Plan, sink plan.Sink, value any) error {
	one := *p
	one.Sinks = []plan.Sink{sink}
	return w.Write(context.Background(), &one, map[string]any{sink.ID: value})
}

func TestWholeEvaluationOrNothing(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	whole := &plan.Plan{ID: "urn:aimc#0", Fingerprint: "fp", Sinks: []plan.Sink{
		{ID: "count", Submodel: "urn:sm", Path: "Count", IDShort: "Count", ValueType: types.DataTypeDefXSDByte},
		sink,
	}}
	if err := w.Write(context.Background(), whole, map[string]any{"count": 300.0, "power": 1.0}); err == nil {
		t.Fatal("300 fits xs:byte")
	}
	if err := w.Write(context.Background(), whole, map[string]any{"count": 3.0, "power": 2.0}); err != nil {
		t.Fatal(err)
	}
	run(t, w)
	eventually(t, r, "3", "2")
}

var (
	sink  = plan.Sink{ID: "power", Submodel: "urn:sm", Path: "Power.Total", IDShort: "Total", ValueType: types.DataTypeDefXSDDouble}
	other = plan.Sink{ID: "other", Submodel: "urn:other", Path: "Other", IDShort: "Other", ValueType: types.DataTypeDefXSDDouble}
	p     = &plan.Plan{ID: "urn:aimc#0", Fingerprint: "fp"}
)

func eventually(t *testing.T, r *recorder, want ...string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := r.got(); len(got) == len(want) {
			for i := range got {
				if got[i] != "urn:sm="+want[i] && got[i] != want[i] {
					t.Fatalf("got %v, want %v", got, want)
				}
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("got %v, want %v", r.got(), want)
}

func TestCoalesceAndSkipUnchanged(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	// Queued before Run: the newest value replaces the pending one.
	for _, v := range []float64{1, 2, 3} {
		if err := write(w, p, sink, v); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	eventually(t, r, "3")

	_ = write(w, p, sink, 3.0)           // unchanged
	_ = write(w, p, other, 9.0)          // queued after it, so written after it
	eventually(t, r, "3", "urn:other=9") // not "3", "3", …
	_ = write(w, p, sink, 4.5)
	eventually(t, r, "3", "urn:other=9", "4.5")
}

func TestDeliveryMetrics(t *testing.T) {
	telemetrytest.Start()
	synctest.Test(t, func(t *testing.T) {
		diff := func(name string) func() float64 {
			start := telemetrytest.Value(t, name)
			return func() float64 { return telemetrytest.Value(t, name) - start }
		}
		changed, same, limited := diff("datalink.sink.replaced"), diff("datalink.sink.unchanged"), diff("datalink.writes.delayed")
		r := &recorder{}
		w := newWriter(r)
		w.interval = time.Second
		for _, v := range []float64{1, 2, 3, 3} {
			if err := write(w, p, sink, v); err != nil {
				t.Fatal(err)
			}
		}
		run(t, w)
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if n, age := w.Backlog(); n != 1 || age != 500*time.Millisecond {
			t.Fatalf("waiting %d, age %v", n, age)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !slices.Equal(r.got(), []string{"urn:sm=3"}) {
			t.Fatal(r.got())
		}
		_ = write(w, p, sink, 3.0)
		if n, age := w.Backlog(); n != 0 || age != 0 {
			t.Fatalf("drained %d, age %v", n, age)
		}
		r.fail, r.failWith = 1, errors.New("down")
		_ = write(w, p, sink, 4.0)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if changed() != 2 || same() != 2 || limited() != 2 || r.attempts != 3 {
			t.Fatalf("replaced %v, unchanged %v, delayed %v, attempts %d", changed(), same(), limited(), r.attempts)
		}
		_ = write(w, p, sink, 5.0)
		synctest.Wait()
		w.Forget(p)
		if n, age := w.Backlog(); n != 0 || age != 0 {
			t.Fatalf("forgotten %d, age %v", n, age)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if r.attempts != 3 {
			t.Fatalf("sent forgotten value: %v", r.got())
		}
	})
}

func TestNewValueDuringWrite(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	run(t, w)
	_ = write(w, p, sink, 1.0)
	eventually(t, r, "1")
	r.mu.Lock()
	r.gate = make(chan struct{})
	r.mu.Unlock()
	_ = write(w, p, sink, 2.0)
	waitAttempts(t, r, 2) // 2 is being written
	_ = write(w, p, sink, 1.0)
	close(r.gate)
	eventually(t, r, "1", "2", "1")
}

func TestFailedSinkIsHeld(t *testing.T) {
	r := &recorder{fail: 1, failWith: errors.New("server down")}
	w := newWriter(r)
	w.backoff = 150 * time.Millisecond
	run(t, w)
	_ = write(w, p, sink, 7.0)
	waitAttempts(t, r, 1)
	_ = write(w, p, sink, 8.0) // newer, but the sink is held back
	eventually(t, r, "8")
	r.mu.Lock()
	defer r.mu.Unlock()
	if d := r.times[1].Sub(r.times[0]); d < w.backoff {
		t.Fatalf("written again after %v", d)
	}
}

func TestForgetDuringWrite(t *testing.T) {
	r := &recorder{fail: 1, failWith: errors.New("server down"), gate: make(chan struct{})}
	w := newWriter(r)
	run(t, w)
	_ = write(w, p, sink, 1.0)
	waitAttempts(t, r, 1)
	w.Forget(p)
	r.mu.Lock()
	gate := r.gate
	r.gate = nil
	r.mu.Unlock()
	close(gate)
	_ = write(w, &plan.Plan{ID: "urn:aimc#1", Fingerprint: "other"}, other, 2.0)
	eventually(t, r, "urn:other=2") // the failed 1 is not retried
	time.Sleep(3 * w.backoff)
	if got := r.got(); len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

// TestCancelledWrite: a stopping plan's context is cancelled before it is
// forgotten, so what it writes then is not queued.
func TestCancelledWrite(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	run(t, w)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	one := *p
	one.Sinks = []plan.Sink{sink}
	if err := w.Write(ctx, &one, map[string]any{sink.ID: 1.0}); err == nil {
		t.Error("a cancelled write was accepted")
	}
	_ = write(w, &plan.Plan{ID: "urn:aimc#1", Fingerprint: "other"}, other, 2.0)
	eventually(t, r, "urn:other=2")
}

// TestOwnedPlansOnly: values of a plan that another replica owns now are
// not sent, even those queued before it moved, but are if it comes back.
func TestOwnedPlansOnly(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	var moved atomic.Bool
	w.Owns = func(id string) bool { return id != p.ID || !moved.Load() }
	_ = write(w, p, sink, 1.0) // queued while owned
	moved.Store(true)
	run(t, w)
	mine := &plan.Plan{ID: "urn:aimc2#0", Fingerprint: "other"}
	_ = write(w, mine, other, 2.0)
	eventually(t, r, "urn:other=2")
	_ = write(w, p, sink, 3.0) // after it moved
	_ = write(w, mine, other, 4.0)
	eventually(t, r, "urn:other=2", "urn:other=4")
	moved.Store(false) // back before its plan stopped
	eventually(t, r, "urn:other=2", "urn:other=4", "3")
}

// TestOneRecheck: held-back values are checked once per recheck, however
// often their plan writes.
func TestOneRecheck(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	w.recheck = 20 * time.Millisecond
	var checks atomic.Int64
	w.Owns = func(string) bool { checks.Add(1); return false }
	run(t, w)
	for v := range 50 {
		_ = write(w, p, sink, float64(v))
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	checks.Store(0)
	time.Sleep(200 * time.Millisecond)
	if n := checks.Load(); n > 15 {
		t.Errorf("%d checks in 200ms", n)
	}
}

func run(t *testing.T, w *Writer) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.Run(ctx)
}

func TestRetry(t *testing.T) {
	r := &recorder{fail: 1, failWith: errors.New("server down")}
	w := newWriter(r)
	run(t, w)
	_ = write(w, p, sink, 7.0)
	eventually(t, r, "7")
}

// TestMetrics: each write counts once, by result.
func TestMetrics(t *testing.T) {
	count := func(result string) float64 {
		return telemetrytest.Value(t, "datalink.writes", attribute.String("result", result))
	}
	ok, failed, refused := count("ok"), count("failed"), count("refused")
	down := &recorder{fail: 1, failWith: errors.New("server down")}
	w := newWriter(down)
	run(t, w)
	_ = write(w, p, sink, 7.0) // fails, and then goes through
	forbidden := &recorder{fail: 1, failWith: fmt.Errorf("patch: %w", client.ErrForbidden)}
	w = newWriter(forbidden)
	run(t, w)
	_ = write(w, p, sink, 7.0) // is refused
	for deadline := time.Now().Add(5 * time.Second); count("ok") != ok+1 || count("failed") != failed+1 || count("refused") != refused+1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("ok %v, failed %v, refused %v", count("ok")-ok, count("failed")-failed, count("refused")-refused)
		}
	}
}

func TestSpans(t *testing.T) {
	telemetrytest.Start()
	ctx, evaluation := otel.Tracer("test").Start(context.Background(), "evaluate")
	evaluation.End()
	w := newWriter(&recorder{fail: 1, failWith: fmt.Errorf("patch: %w", client.ErrForbidden)})
	run(t, w)
	one := *p
	one.Sinks = []plan.Sink{sink}
	if err := w.Write(ctx, &one, map[string]any{sink.ID: 7.0}); err != nil {
		t.Fatal(err)
	}
	var span sdktrace.ReadOnlySpan
	for deadline := time.Now().Add(5 * time.Second); span == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no span of the write under the evaluation")
		}
		for _, s := range telemetrytest.Spans("write") {
			if s.Parent().SpanID() == evaluation.SpanContext().SpanID() {
				span = s
			}
		}
	}
	if span.SpanKind() != trace.SpanKindClient || span.Status().Code != codes.Error || !strings.HasPrefix(span.Status().Description, "refused: ") {
		t.Errorf("kind %v, status %+v", span.SpanKind(), span.Status())
	}
	for _, want := range []attribute.KeyValue{attribute.String("datalink.plan", p.ID), attribute.String("datalink.sink", sink.ID),
		attribute.String("datalink.submodel", sink.Submodel), attribute.String("datalink.path", sink.Path)} {
		if !slices.Contains(span.Attributes(), want) {
			t.Errorf("no %v in %v", want, span.Attributes())
		}
	}
}

func TestPermanentErrorIsNotRetried(t *testing.T) {
	for _, err := range []error{client.ErrForbidden, aasclient.ErrNoEndpoint, aasclient.ErrNotRegistered} {
		t.Run(err.Error(), func(t *testing.T) { testPermanent(t, err) })
	}
}

func testPermanent(t *testing.T, cause error) {
	r := &recorder{fail: 1, failWith: fmt.Errorf("patch: %w", cause)}
	w := newWriter(r)
	run(t, w)
	_ = write(w, p, sink, 7.0)
	waitAttempts(t, r, 1)
	_ = write(w, p, sink, 7.0)  // the same value is not sent again
	_ = write(w, p, other, 1.0) // the writer has handled the 7s once this is written
	eventually(t, r, "urn:other=1")
	both := *p
	both.Sinks = []plan.Sink{other, sink}
	if id, since, err := w.Failure(&both); id != sink.ID || !errors.Is(err, cause) || since.IsZero() {
		t.Fatalf("failure %q %v %v", id, err, since)
	}
	w.mu.Lock()
	_, queued := w.pending[key{p.Fingerprint, sink.ID}]
	w.mu.Unlock()
	if queued {
		t.Fatal("7 is queued again")
	}
	// A refused value is not the last written one.
	if v, _, ok := w.Written(p, sink.ID); ok {
		t.Fatalf("refused value counts as written: %s", v)
	}
	_ = write(w, p, sink, 8.0) // a new one is, after the backoff
	eventually(t, r, "urn:other=1", "8")
	if id, _, _ := w.Failure(&both); id != "" {
		t.Fatalf("still failing after a write: %s", id)
	}
	if v, at, ok := w.Written(p, sink.ID); !ok || v != "8" || at.IsZero() {
		t.Fatalf("written %q %v %v", v, at, ok)
	}
	w.Forget(p)
	if _, _, ok := w.Written(p, sink.ID); ok {
		t.Fatal("a forgotten plan has a written value")
	}
}

// TestRefusedValueIsRetried: the same refused value goes again after the
// retry time, and clears the failure once the server takes it.
func TestRefusedValueIsRetried(t *testing.T) {
	r := &recorder{fail: 1, failWith: fmt.Errorf("patch: %w", client.ErrForbidden)}
	w := newWriter(r)
	w.retry = 100 * time.Millisecond
	run(t, w)
	_ = write(w, p, sink, 7.0)
	waitAttempts(t, r, 1)
	one := *p
	one.Sinks = []plan.Sink{sink}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if id, _, _ := w.Failure(&one); id == sink.ID {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("no failure")
		}
	}
	_ = write(w, p, sink, 7.0) // not yet
	time.Sleep(150 * time.Millisecond)
	if r.got() != nil {
		t.Fatalf("sent again before the retry time: %v", r.got())
	}
	_ = write(w, p, sink, 7.0)
	eventually(t, r, "7")
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if id, _, _ := w.Failure(&one); id == "" {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("still failing at %s", id)
		}
	}
}

func waitAttempts(t *testing.T, r *recorder, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r.mu.Lock()
		got := r.attempts
		r.mu.Unlock()
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d attempts, want %d", got, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestEmptyStringIsWritten(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	run(t, w)
	_ = write(w, p, plan.Sink{ID: "s", Submodel: "urn:sm", Path: "S", IDShort: "S", ValueType: types.DataTypeDefXSDString}, "")
	eventually(t, r, "")
}

func TestPlansWithTheSameIDAreSeparate(t *testing.T) {
	// After a mapping is removed, a new plan can get the ID of one that runs.
	r := &recorder{}
	w := newWriter(r)
	old, added := &plan.Plan{ID: "urn:aimc#1", Fingerprint: "a"}, &plan.Plan{ID: "urn:aimc#1", Fingerprint: "b"}
	_ = write(w, old, sink, 1.0)
	_ = write(w, added, other, 2.0)
	w.Forget(added)
	run(t, w)
	eventually(t, r, "urn:sm=1")
}

func TestLexical(t *testing.T) {
	cases := []struct {
		value any
		vt    types.DataTypeDefXSD
		want  string
		ok    bool
	}{
		{230.4, types.DataTypeDefXSDDouble, "230.4", true},
		{1e21, types.DataTypeDefXSDDouble, "1e+21", true},
		{5.0, types.DataTypeDefXSDInt, "5", true},
		{5.5, types.DataTypeDefXSDInt, "", false},
		{300.0, types.DataTypeDefXSDByte, "", false},
		{-1.0, types.DataTypeDefXSDUnsignedInt, "", false},
		{0.0, types.DataTypeDefXSDPositiveInteger, "", false},
		{1 << 53, types.DataTypeDefXSDLong, "", false},
		{1e300, types.DataTypeDefXSDFloat, "", false},
		{"not a date", types.DataTypeDefXSDDateTime, "", false},
		{"2026-12-09T10:00:00Z", types.DataTypeDefXSDDateTime, "2026-12-09T10:00:00Z", true},
		{true, types.DataTypeDefXSDBoolean, "true", true},
		{1.0, types.DataTypeDefXSDBoolean, "", false},
		{"running", types.DataTypeDefXSDString, "running", true},
		{1e6, types.DataTypeDefXSDString, "1000000", true},
		{0.5, types.DataTypeDefXSDString, "0.5", true},
		{1e21, types.DataTypeDefXSDDecimal, "", false},
		{1e15 + 0.5, types.DataTypeDefXSDDecimal, "1000000000000000.5", true},
		{0.1, types.DataTypeDefXSDDecimal, "0.1", true},
		{map[string]any{}, types.DataTypeDefXSDString, "", false},
	}
	for _, c := range cases {
		got, err := Lexical(c.value, c.vt)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("Lexical(%v): got %q, %v", c.value, got, err)
		}
	}
}

func TestWroteTo(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	_ = write(w, p, sink, 3.0)
	eventually(t, r, "3")
	for _, v := range []any{3.0, "3"} {
		if id, ok := w.WroteTo("urn:sm", "Power.Total", v); !ok || id != "urn:aimc#0" {
			t.Errorf("%v: %s %v", v, id, ok)
		}
	}
	if _, ok := w.WroteTo("urn:sm", "Power.Total", 4.0); ok {
		t.Error("4 was not written")
	}
	w.Forget(p)
	if _, ok := w.WroteTo("urn:sm", "Power.Total", 3.0); !ok {
		t.Error("dropped by Forget, while the plan restarts")
	}
	w.Retain([]plan.Plan{{ID: p.ID, Fingerprint: "fp2", Sinks: []plan.Sink{sink}}})
	if _, ok := w.WroteTo("urn:sm", "Power.Total", 3.0); !ok {
		t.Error("dropped while a running plan writes the element")
	}
	w.Retain(nil)
	if _, ok := w.WroteTo("urn:sm", "Power.Total", 3.0); ok {
		t.Error("kept after no plan writes the element")
	}
}

// A write that lands while its plan restarts is remembered for the loop
// check.
func TestWroteToWriteDuringRestart(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	_ = write(w, p, sink, 3.0)
	eventually(t, r, "3")
	gate := make(chan struct{})
	r.mu.Lock()
	r.gate = gate
	r.mu.Unlock()
	_ = write(w, p, sink, 4.0)
	for deadline := time.Now().Add(2 * time.Second); ; {
		r.mu.Lock()
		n := r.attempts
		r.mu.Unlock()
		if n == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	w.Forget(p) // Apply: the plan restarts with a new fingerprint
	close(gate)
	eventually(t, r, "3", "4")
	time.Sleep(20 * time.Millisecond)
	w.Retain([]plan.Plan{{ID: p.ID, Fingerprint: "fp2", Sinks: []plan.Sink{sink}}}) // the restarted plan
	if id, ok := w.WroteTo("urn:sm", "Power.Total", 4.0); !ok {
		t.Errorf("4 is in the AAS, written by DataLink, but WroteTo says no (%q)", id)
	}
	if _, ok := w.WroteTo("urn:sm", "Power.Total", 3.0); ok {
		t.Errorf("3 is no longer in the AAS, but WroteTo says DataLink wrote it")
	}
}

func TestOrderedWriteWaitsForEverySink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{gate: make(chan struct{}), failWith: errors.New("temporary outage")}
		w := newWriter(r)
		w.backoff = time.Second
		go w.Run(t.Context())
		one := *p
		one.Sinks, one.QueueCapacity = []plan.Sink{sink, other}, 2
		done := make(chan error, 1)
		go func() { done <- w.Write(t.Context(), &one, map[string]any{"power": 1.0, "other": 2.0}) }()
		r.gate <- struct{}{} // Let the first sink succeed.
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if r.attempts != 2 || !slices.Equal(r.got(), []string{"urn:sm=1"}) {
			t.Fatalf("before failure: attempts %d, writes %v", r.attempts, r.got())
		}
		r.fail = 1
		close(r.gate)
		synctest.Wait()
		if id, _, err := w.Failure(&one); len(done) != 0 || id != "other" || err == nil {
			t.Fatalf("during backoff: sink %q, error %v, completions %d", id, err, len(done))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if len(done) != 1 || <-done != nil || r.attempts != 3 || !slices.Equal(r.got(), []string{"urn:sm=1", "urn:other=2"}) {
			t.Fatalf("after retry: attempts %d, writes %v", r.attempts, r.got())
		}
	})
}
