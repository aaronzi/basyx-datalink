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
	"sync"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

type recorder struct {
	mu       sync.Mutex
	writes   []string
	attempts int
	fail     int
	failWith error
}

func (r *recorder) patch(_ context.Context, s plan.Sink, p types.IProperty) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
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
	w := New(client.Server{}, 1000, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.patch = r.patch
	w.backoff = 10 * time.Millisecond
	return w
}

// write writes one value of the plan, as a plan with that one sink.
func write(w *Writer, p *plan.Plan, sink plan.Sink, value any) error {
	one := *p
	one.Sinks = []plan.Sink{sink}
	return w.Write(&one, map[string]any{sink.ID: value})
}

func TestWholeEvaluationOrNothing(t *testing.T) {
	r := &recorder{}
	w := newWriter(r)
	whole := &plan.Plan{ID: "urn:aimc#0", Fingerprint: "fp", Sinks: []plan.Sink{
		{ID: "count", Submodel: "urn:sm", Path: "Count", IDShort: "Count", ValueType: types.DataTypeDefXSDByte},
		sink,
	}}
	if err := w.Write(whole, map[string]any{"count": 300.0, "power": 1.0}); err == nil {
		t.Fatal("300 fits xs:byte")
	}
	if err := w.Write(whole, map[string]any{"count": 3.0, "power": 2.0}); err != nil {
		t.Fatal(err)
	}
	run(t, w)
	eventually(t, r, "3", "2")
}

var (
	sink = plan.Sink{ID: "power", Submodel: "urn:sm", Path: "Power.Total", IDShort: "Total", ValueType: types.DataTypeDefXSDDouble}
	p    = &plan.Plan{ID: "urn:aimc#0", Fingerprint: "fp"}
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

	_ = write(w, p, sink, 3.0) // unchanged
	_ = write(w, p, sink, 4.5)
	eventually(t, r, "3", "4.5")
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

func TestPermanentErrorIsNotRetried(t *testing.T) {
	r := &recorder{fail: 1, failWith: fmt.Errorf("patch: %w", client.ErrForbidden)}
	w := newWriter(r)
	run(t, w)
	_ = write(w, p, sink, 7.0)
	waitAttempts(t, r, 1)
	_ = write(w, p, sink, 7.0) // the same value is not sent again
	_ = write(w, p, sink, 8.0) // a new one is, after the backoff
	eventually(t, r, "8")
	waitAttempts(t, r, 2)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.attempts != 2 {
		t.Fatalf("%d attempts, want 2", r.attempts)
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
	other := sink
	other.Submodel = "urn:other"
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
