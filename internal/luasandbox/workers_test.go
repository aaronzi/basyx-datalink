// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const echo = `function aimc_main(s) return { x = s.x } end`

func newWorkers(t *testing.T, n int) (*Workers, Limits) {
	t.Helper()
	w := NewWorkers(n, 0, slog.New(slog.DiscardHandler))
	t.Cleanup(w.Close)
	l := limits
	l.Workers = w
	return w, l
}

func eval(t *testing.T, source string, l Limits, sources map[string]any) (map[string]any, error) {
	t.Helper()
	s, err := Compile(source, l)
	if err != nil {
		t.Fatal(err)
	}
	return s.Run(t.Context(), sources)
}

func TestCompileForExecution(t *testing.T) {
	const guarded = `function aimc_main(s)
  local v, r = {}, {}
  if s.enabled and s.current then v[1] = s.current / 1000 end
  if v[1] and s.voltage then r.power = v[1] * s.voltage end
  if s.temperature then r.temp = s.temperature end
  return r
end`
	const dynamic = `function aimc_main(s)
  local r = {}
  if s.key then r.temp = s[s.key] end
  return r
end`
	values := map[string]any{"enabled": true, "current": 500.0, "voltage": 238.0, "temperature": 26.0, "key": "temperature"}
	for name, w := range map[string]*Workers{"worker": workers, "local": nil} {
		t.Run(name, func(t *testing.T) {
			l := limits
			l.Workers = w
			// The parser accepts break outside a loop, but the compiler rejects it.
			for _, invalid := range []string{"function (", "break", strings.Repeat(" ", maxSource+1)} {
				if _, err := Compile(invalid, l); err == nil {
					t.Errorf("accepted %.20q at load", invalid)
				}
			}
			check := func(source string, inputs map[string][]string, want map[string]any) {
				t.Helper()
				s, err := Compile(source, l)
				if err != nil {
					t.Fatal(err)
				}
				if s.limits != l || !reflect.DeepEqual(s.Inputs, inputs) {
					t.Fatalf("got limits %+v and inputs %#v, want %+v and %#v", s.limits, s.Inputs, l, inputs)
				}
				if w != nil && (s.proto != nil || s.source != source) {
					t.Fatal("expected source and no prototype in the parent")
				}
				if w == nil && (s.proto == nil || s.source != "") {
					t.Fatal("expected prototype and no source for local execution")
				}
				if got, err := s.Run(t.Context(), values); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("got %v, %v, want %v", got, err, want)
				}
			}
			check(guarded, map[string][]string{"power": {"current", "enabled", "voltage"}, "temp": {"temperature"}},
				map[string]any{"power": 119.0, "temp": 26.0})
			check(dynamic, nil, map[string]any{"temp": 26.0})
		})
	}
}

// TestValuesReachWorkers: devices also deliver NaN, infinities and bytes
// that are not UTF-8.
func TestValuesReachWorkers(t *testing.T) {
	result, err := run(t, `function aimc_main(s)
  return { nan = s.nan ~= s.nan, inf = s.inf > math.huge, bytes = s.bytes, len = #s.bytes, deep = s.list[3].k[1], no = s.no, gap = s.list[2] == nil }
end`, map[string]any{"nan": math.NaN(), "inf": math.Inf(1), "bytes": "\xff\x00\xfe", "no": false,
		"list": []any{1.0, nil, map[string]any{"k": []any{"v"}}}})
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"nan": true, "inf": true, "bytes": "\xff\x00\xfe", "len": 3.0, "deep": "v", "no": false, "gap": true} {
		if result[k] != want {
			t.Errorf("%s: got %q, want %q", k, result[k], want)
		}
	}
	if _, err := run(t, echo, map[string]any{"x": struct{}{}}); err == nil {
		t.Error("passed a struct")
	}
}

func TestBrokenMessages(t *testing.T) {
	good, err := encodeRequest(echo, limits, map[string]any{"x": []any{1.0, "s", true, nil}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range good {
		if _, _, _, err := decodeRequest(good[:i]); err == nil {
			t.Errorf("read a request cut after %d bytes", i)
		}
	}
	for _, b := range []string{"", "\x00", "\x00m\xff\xff\xff\xff\x0f", "\x00?"} {
		if _, err := decodeReply([]byte(b), limits, 0); err == nil {
			t.Errorf("read the reply %q", b)
		}
	}
}

func TestDeadlineReply(t *testing.T) {
	reply := encodeDeadline(time.Millisecond, -1)
	for i := range reply {
		if _, err := decodeReply(reply[:i], limits, time.Second); !errors.Is(err, errMessage) {
			t.Errorf("deadline reply cut after %d bytes: %v", i, err)
		}
	}
	for cpu, want := range map[time.Duration]string{-1: "unavailable", 0: "0s", time.Microsecond: "1µs"} {
		_, err := decodeReply(encodeDeadline(time.Millisecond, cpu), limits, time.Second)
		if err == nil || !strings.Contains(err.Error(), "roundTrip=1s workerElapsed=1ms workerCPU="+want+" ") {
			t.Errorf("CPU time %s: %v", cpu, err)
		}
	}
}

func TestDeadlineReplyRacesWatchdog(t *testing.T) {
	l := limits
	l.Timeout = 100 * time.Millisecond
	var frame bytes.Buffer
	if err := writeFrame(&frame, encodeDeadline(l.Timeout, 5*time.Nanosecond)); err != nil {
		t.Fatal(err)
	}
	// A short read must not turn a missing CPU measurement into zero.
	partial, err := readFrame(bytes.NewReader(frame.Bytes()[:frame.Len()-1]), maxReply)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short read: %v", err)
	}
	complete, err := readFrame(&frame, maxReply)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		reply []byte
		want  string
	}{
		"complete": {complete, "workerElapsed=100ms workerCPU=5ns"},
		"partial":  {partial, "workerElapsed=unavailable workerCPU=unavailable"},
		"other":    {encodeReply(nil, errors.New("private")), "workerElapsed=unavailable workerCPU=unavailable"},
	} {
		got := l.watchdogError(tc.reply, 201*time.Millisecond)
		want := "lua: worker response deadline exceeded (watchdog 200ms, lua.timeout 100ms) roundTrip=201ms " + tc.want + " workerTerminated=true"
		if got.Error() != want {
			t.Errorf("%s: got %v, want %s", name, got, want)
		}
	}
}

// TestRepliesAreBounded: DataLink itself holds what a worker replies.
func TestRepliesAreBounded(t *testing.T) {
	const big = `local b = string.rep("x", 2^20) b = b .. b .. b .. b .. b `
	if _, err := run(t, big+`function aimc_main(s) return { x = b } end`, nil); err == nil || !strings.Contains(err.Error(), "returned more than") {
		t.Errorf("got %.100v", err)
	}
	_, err := run(t, big+`function aimc_main(s) error(b) end`, nil)
	if scriptErr, ok := errors.AsType[*ScriptError](err); !ok || len(scriptErr.Error()) > 2*maxError {
		t.Errorf("got %.100v", err)
	}
}

func TestExecutionDeadlineKeepsWorker(t *testing.T) {
	w, l := newWorkers(t, 1)
	l.Timeout = time.Second
	const source = `function aimc_main(s)
  if s.x then while true do end end
  return { x = "private result" }
end`
	if _, err := eval(t, source, l, nil); err != nil {
		t.Fatal(err)
	}
	p := w.idle[0]
	l.Timeout = 100 * time.Millisecond // same cached code, different limit
	_, err := eval(t, source, l, map[string]any{"x": "private value"})
	if err == nil || !strings.HasPrefix(err.Error(), "lua: execution deadline exceeded (lua.timeout 100ms, watchdog 200ms)") {
		t.Fatalf("got %v", err)
	}
	for _, field := range []string{"roundTrip=", "workerElapsed=", "workerCPU=", "workerTerminated=false"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("missing %s in %v", field, err)
		}
	}
	if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "workerElapsed=unavailable") {
		t.Errorf("got %v", err)
	}
	if processCPU() >= 0 && strings.Contains(err.Error(), "workerCPU=unavailable") {
		t.Errorf("missing worker CPU time: %v", err)
	}
	if r, err := eval(t, source, l, nil); err != nil || r["x"] != "private result" || w.idle[0] != p {
		t.Fatalf("expected recovery on the same worker, got %v, %v", r, err)
	}
}

func TestOverrunEndsWorker(t *testing.T) {
	w, l := newWorkers(t, 1)
	if _, err := eval(t, echo, l, nil); err != nil {
		t.Fatal(err)
	}
	p := w.idle[0]
	// Drop the request so the worker cannot reply or hit its own deadline.
	p.in = struct {
		io.Writer
		io.Closer
	}{io.Discard, p.in}
	short := l
	short.Timeout = 10 * time.Millisecond
	_, err := eval(t, echo, short, map[string]any{"x": "private value"})
	if err == nil || !strings.HasPrefix(err.Error(), "lua: worker response deadline exceeded (watchdog 20ms, lua.timeout 10ms)") {
		t.Fatalf("got %v", err)
	}
	for _, field := range []string{"roundTrip=", "workerElapsed=unavailable", "workerCPU=unavailable", "workerTerminated=true"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("missing %s in %v", field, err)
		}
	}
	if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "function") {
		t.Errorf("got %v", err)
	}
	if len(w.idle) != 0 || p.cmd.ProcessState == nil {
		t.Error("the worker is still in use")
	}
	if r, err := eval(t, echo, l, map[string]any{"x": 1.0}); err != nil || r["x"] != 1.0 || w.idle[0] == p {
		t.Fatalf("expected recovery on a new worker, got %v, %v", r, err)
	}
}

// TestDeadWorkerIsReplaced: the death of an idle worker fails no evaluation.
func TestDeadWorkerIsReplaced(t *testing.T) {
	w, l := newWorkers(t, 1)
	for i := range 2 {
		if r, err := eval(t, echo, l, map[string]any{"x": 1.0}); err != nil || r["x"] != 1.0 {
			t.Fatalf("evaluation %d: got %v, %v", i, r, err)
		}
		if err := w.idle[0].cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCancelEndsEvaluation(t *testing.T) {
	_, l := newWorkers(t, 1)
	l.Timeout = time.Minute
	s, err := Compile(`function aimc_main(s) while true do end end`, l)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	for range 2 { // one runs and one waits for the worker
		wg.Go(func() {
			if _, err := s.Run(ctx, nil); !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "lua.timeout") {
				t.Errorf("got %v", err)
			}
		})
	}
	wg.Wait()
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
}

// TestWorkersAreShared: more evaluations than workers wait for their turn,
// and each gets its own result; a light load uses one worker.
func TestWorkersAreShared(t *testing.T) {
	w, l := newWorkers(t, 3)
	for range 5 {
		if _, err := eval(t, echo, l, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(w.idle); n != 1 {
		t.Errorf("%d workers for one evaluation at a time", n)
	}
	s, err := Compile(echo, l)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			for range 20 {
				if r, err := s.Run(t.Context(), map[string]any{"x": float64(i)}); err != nil || r["x"] != float64(i) {
					t.Errorf("%d: got %v, %v", i, r, err)
				}
			}
		})
	}
	wg.Wait()
	if n := len(w.idle); n > 3 {
		t.Errorf("%d workers", n)
	}
}

func TestClosedWorkers(t *testing.T) {
	w := NewWorkers(1, 0, slog.New(slog.DiscardHandler))
	l := limits
	l.Workers = w
	if _, err := eval(t, echo, l, nil); err != nil {
		t.Fatal(err)
	}
	p := w.idle[0]
	w.Close()
	if p.cmd.ProcessState == nil {
		t.Error("the worker still runs")
	}
	if _, err := eval(t, echo, l, nil); err == nil {
		t.Error("evaluated after Close")
	}
}

// BenchmarkRun compares an evaluation in this process with one in a worker.
func BenchmarkRun(b *testing.B) {
	const source = `function aimc_main(s) local t = 0 for i = 1, 20 do t = t + s.a * i end return { o = t, text = string.format("%.2f kW", t) } end`
	in := limits
	in.Workers = nil
	for name, l := range map[string]Limits{"in-process": in, "worker": limits} {
		s, err := Compile(source, l)
		if err != nil {
			b.Fatal(err)
		}
		for input, sources := range map[string]map[string]any{"small": {"a": 1.5}, "1MiB": {"a": 1.5, "b": strings.Repeat("x", 1<<20)}} {
			b.Run(name+"/"+input, func(b *testing.B) {
				for b.Loop() {
					if _, err := s.Run(b.Context(), sources); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(name+"/"+input+"/parallel", func(b *testing.B) {
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						if _, err := s.Run(b.Context(), sources); err != nil {
							b.Error(err)
						}
					}
				})
			})
		}
	}
}

// TestRetryUsesNewWorker: an evaluation costs at most one used worker, so a
// transformation that exceeds the memory limit does not end all of them.
func TestRetryUsesNewWorker(t *testing.T) {
	w, l := newWorkers(t, 3)
	for range 3 {
		p, err := startWorker(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		w.idle = append(w.idle, p)
	}
	first, second := w.idle[0], w.idle[1]
	if r, err := eval(t, echo, l, map[string]any{"x": 1.0}); err != nil || r["x"] != 1.0 {
		t.Fatalf("got %v, %v", r, err)
	}
	if len(w.idle) != 3 || w.idle[0] != first || w.idle[1] != second {
		t.Errorf("%d idle workers; the evaluation used more than one of them", len(w.idle))
	}
}
