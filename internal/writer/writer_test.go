// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package writer

import (
	"context"
	"errors"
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
	mu     sync.Mutex
	writes []string
	fail   int
}

func (r *recorder) patch(_ context.Context, _ plan.Sink, p types.IProperty) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail > 0 {
		r.fail--
		return errors.New("server down")
	}
	r.writes = append(r.writes, *p.Value())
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
	return w
}

var sink = plan.Sink{ID: "power", Submodel: "urn:sm", Path: "Power.Total", IDShort: "Total", ValueType: types.DataTypeDefXSDDouble}

func eventually(t *testing.T, r *recorder, want ...string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := r.got(); len(got) == len(want) {
			for i := range got {
				if got[i] != want[i] {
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
		if err := w.Write("p", sink, v); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	eventually(t, r, "3")

	_ = w.Write("p", sink, 3.0) // unchanged
	_ = w.Write("p", sink, 4.5)
	eventually(t, r, "3", "4.5")
}

func TestRetry(t *testing.T) {
	r := &recorder{fail: 1}
	w := newWriter(r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	_ = w.Write("p", sink, 7.0)
	eventually(t, r, "7")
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
		{true, types.DataTypeDefXSDBoolean, "true", true},
		{1.0, types.DataTypeDefXSDBoolean, "", false},
		{"running", types.DataTypeDefXSDString, "running", true},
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
