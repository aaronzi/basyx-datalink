// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/telemetrytest"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// TestMain lets the test binary serve as a Lua worker.
func TestMain(m *testing.M) {
	luasandbox.ServeWorker()
	os.Exit(m.Run())
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeSources struct {
	mu            sync.Mutex
	value         float64
	err           error
	subscribeErr  error
	subscribes    int
	reads         int
	deliver       endpoint.Deliver
	stopped       bool
	unsubscribe   chan struct{} // if set, stopping a subscription waits for it
	unsubscribing int           // stops waiting for unsubscribe
}

func (f *fakeSources) Read(context.Context, plan.Source) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.value, f.err
}

func (f *fakeSources) Poll(src plan.Source, deliver endpoint.Deliver) func() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(src.Interval)
		defer ticker.Stop()
		for {
			f.mu.Lock()
			f.reads++
			v, err := f.value, f.err
			f.mu.Unlock()
			deliver(v, endpoint.Metadata{}, err)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

func (f *fakeSources) SubscribeSamples(_ context.Context, _ plan.Source, deliver endpoint.Deliver) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subscribes++
	if f.subscribeErr != nil {
		return nil, f.subscribeErr
	}
	f.deliver = deliver
	wait := f.unsubscribe
	return func() {
		if wait != nil {
			f.mu.Lock()
			f.unsubscribing++
			f.mu.Unlock()
			<-wait
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stopped = true
	}, nil
}

func (f *fakeSources) push(v any) {
	f.mu.Lock()
	deliver := f.deliver
	f.mu.Unlock()
	deliver(v, endpoint.Metadata{}, nil)
}

func (f *fakeSources) subscribed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deliver != nil
}

func (f *fakeSources) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

type fakeSinks struct {
	mu        sync.Mutex
	written   map[string]any
	history   []any
	failFor   string            // a sink whose writes fail
	failing   string            // a sink whose writes fail later, in the writer
	span      trace.SpanContext // of the last write's context
	gate      chan struct{}     // if set, each write waits for it
	forgotten []string
}

func newSinks() *fakeSinks { return &fakeSinks{written: map[string]any{}} }

func (f *fakeSinks) Write(ctx context.Context, _ *plan.Plan, values map[string]any) error {
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.span = trace.SpanContextFromContext(ctx)
	if _, ok := values[f.failFor]; ok {
		return errors.New("does not fit") // the writer queues none of them
	}
	for id, v := range values {
		f.written[id] = v
		f.history = append(f.history, v)
	}
	return nil
}

func (f *fakeSinks) Failure(*plan.Plan) (string, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failing == "" {
		return "", time.Time{}, nil
	}
	return f.failing, time.Now(), errors.New("401 Unauthorized")
}

func (f *fakeSinks) Delivery(_ *plan.Plan, sink string) writer.Delivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.written[sink]
	if !ok {
		return writer.Delivery{}
	}
	return writer.Delivery{Value: fmt.Sprint(v), WrittenAt: time.Now()}
}

func (f *fakeSinks) Forget(p *plan.Plan) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgotten = append(f.forgotten, p.Fingerprint)
}

func (f *fakeSinks) get(id string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.written[id]
}

func (f *fakeSinks) wrote(v any) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.history, v)
}

func compile(t *testing.T, source string) *luasandbox.Script {
	t.Helper()
	script, err := luasandbox.Compile(source, luasandbox.Limits{Timeout: time.Second, CallStackSize: 64, RegistryMaxSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	return script
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunnerWithTransformation(t *testing.T) {
	workers := luasandbox.NewWorkers(1, 0, quiet)
	t.Cleanup(workers.Close)
	// As Studio's block editor writes it: each output when its sources have
	// a value.
	script, err := luasandbox.Compile(`function aimc_main(s)
  local r = {}
  if s.polled ~= nil and s.pushed ~= nil then r.sum = s.polled + s.pushed end
  if s.pushed ~= nil then r.double = s.pushed * 2 end
  return r
end`, luasandbox.Limits{Workers: workers, Timeout: time.Second, CallStackSize: 64, RegistryMaxSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Script: script,
		Sources: []plan.Source{{ID: "polled", Interval: 10 * time.Millisecond}, {ID: "pushed"}},
		Sinks:   []plan.Sink{{ID: "sum"}, {ID: "double"}, {ID: "unused"}},
	}
	sources := &fakeSources{value: 1}
	sinks := newSinks()
	s := NewSupervisor(sources, sinks, quiet)
	s.Apply(t.Context(), []plan.Plan{p})
	t.Cleanup(s.StopAll)

	outputs := s.Status()[0].Outputs
	if out := outputs["double"]; out.Dependencies != "verified" || !slices.Equal(out.Inputs, []string{"pushed"}) {
		t.Fatal(out)
	}
	if out := outputs["unused"]; out.Dependencies != "verified" || len(out.Inputs) != 0 || out.Reason != "noResult" {
		t.Fatal(out)
	}
	waitFor(t, "subscription", sources.subscribed)
	if sinks.get("sum") != nil {
		t.Fatal("evaluated before every source had a value")
	}
	// Studio's arithmetic must still see the scalar, including for a
	// delayed measurement with native metadata.
	meta := endpoint.Metadata{ReceivedAt: time.Now().UTC(), OPCUAMetadata: &endpoint.OPCUAMetadata{
		SourceTimestamp: time.Now().UTC().Add(-time.Hour), Severity: "Good",
	}}
	sources.deliver(2.0, meta, nil)
	waitFor(t, "sum 3", func() bool { return sinks.get("sum") == 3.0 })
	if v := s.Status()[0].SourceValues["pushed"]; v.Value != 2.0 || v.Metadata != meta {
		t.Fatalf("transformation input: %+v", v)
	}
	sources.push(5.0)
	waitFor(t, "sum 6", func() bool { return sinks.get("sum") == 6.0 })

	// A failing source is left out until it recovers: with the stale polled
	// value 1 the sum would be 11, but the output without it is written.
	sources.mu.Lock()
	sources.err = errors.New("unreachable")
	reads := sources.reads
	sources.mu.Unlock()
	waitFor(t, "a failed read", func() bool { return sources.readCount() >= reads+2 })
	sources.push(10.0)
	waitFor(t, "double 20", func() bool { return sinks.get("double") == 20.0 })
	sources.mu.Lock()
	sources.err, sources.value = nil, 100
	sources.mu.Unlock()
	waitFor(t, "sum 110", func() bool { return sinks.get("sum") == 110.0 })
	if sinks.wrote(11.0) {
		t.Fatal("evaluated with a stale source")
	}

	// The same fingerprint keeps the runner; an empty set stops it.
	r := s.runners["fp"]
	s.Apply(context.Background(), []plan.Plan{p})
	if s.runners["fp"] != r {
		t.Fatal("an unchanged plan was restarted")
	}
	s.StopAll()
	if !sources.stopped || len(s.runners) != 0 || !slices.Equal(sinks.forgotten, []string{"fp"}) {
		t.Fatal("the runner did not stop")
	}
}

func TestLuaTimeoutDiagnostics(t *testing.T) {
	telemetrytest.Start()
	var log logBuffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	workers := luasandbox.NewWorkers(1, 0, logger)
	defer workers.Close()
	script, err := luasandbox.Compile(`function aimc_main(s)
  if s.x then while true do end end
  return { out = "private result" }
end`, luasandbox.Limits{Workers: workers, Timeout: 100 * time.Millisecond, CallStackSize: 64, RegistryMaxSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{ID: "timeout#0", Fingerprint: "timeout", Script: script,
		Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "out"}}}
	sources, sinks := &fakeSources{}, newSinks()
	s := NewSupervisor(sources, sinks, logger)
	defer s.StopAll()
	s.Apply(t.Context(), []plan.Plan{p})
	waitFor(t, "subscription", sources.subscribed)
	sources.push("private input")
	waitFor(t, "timeout", func() bool { return s.Status()[0].State == "failing" })
	message := s.Status()[0].Error
	if !strings.Contains(message, "execution deadline exceeded") || !strings.Contains(message, "roundTrip=") {
		t.Fatalf("got %q", message)
	}
	sources.push(false)
	waitFor(t, "recovery", func() bool { return s.Status()[0].State == "running" && sinks.get("out") == "private result" })
	var found bool
	for line := range strings.Lines(log.String()) {
		var record struct{ Plan, Error string }
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.Plan == p.ID && record.Error == message {
			found = true
		}
	}
	if !found || strings.Contains(log.String(), "private") {
		t.Errorf("log: %s", log.String())
	}
	if !slices.ContainsFunc(telemetrytest.Spans("evaluate"), func(span sdktrace.ReadOnlySpan) bool {
		return slices.Contains(span.Attributes(), attribute.String("datalink.plan", p.ID)) && span.Status().Description == message
	}) {
		t.Errorf("no evaluation span for %s with %q", p.ID, message)
	}
}

func TestRunnerPairsByID(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#1", Fingerprint: "fp",
		Sources: []plan.Source{{ID: "power"}},
		Sinks:   []plan.Sink{{ID: "power"}},
	}
	sources := &fakeSources{}
	sinks := newSinks()
	s := NewSupervisor(sources, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "subscription", sources.subscribed)
	sources.push(1830.5)
	waitFor(t, "power", func() bool { return sinks.get("power") == 1830.5 })
}

func TestUnguardedTransformationWaits(t *testing.T) {
	// As the transformations of Studio's demo: no check for nil.
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp", Script: compile(t, `function aimc_main(s) return { sum = s.polled + s.pushed } end`),
		Sources: []plan.Source{{ID: "polled", Interval: 10 * time.Millisecond}, {ID: "pushed"}},
		Sinks:   []plan.Sink{{ID: "sum"}},
	}
	var log logBuffer
	sources := &fakeSources{value: 1}
	sinks := newSinks()
	s := NewSupervisor(sources, sinks, slog.New(slog.NewTextHandler(&log, nil)))
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "a poll", func() bool { return sources.readCount() >= 3 })
	waitFor(t, "the first evaluation", func() bool {
		return !s.Status()[0].Outputs["sum"].EvaluatedAt.IsZero()
	})
	if o := s.Status()[0].Outputs["sum"]; o.Reason != "waiting" || o.LastUsable != nil {
		t.Fatal(o)
	}
	sources.push(2.0)
	waitFor(t, "sum 3", func() bool { return sinks.get("sum") == 3.0 })
	if strings.Contains(log.String(), "failing") {
		t.Fatal("waiting for a source was reported as failing")
	}
}

type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestErrorsWhileWaiting(t *testing.T) {
	// Only an error of the script itself may come from a missing source.
	for name, p := range map[string]plan.Plan{
		"no transformation": {Sinks: []plan.Sink{{ID: "polled"}, {ID: "pushed"}}},
		"no SinkId":         {Script: compile(t, `function aimc_main(s) return { nope = s.polled } end`), Sinks: []plan.Sink{{ID: "polled"}}},
		"time limit":        {Script: compile(t, `function aimc_main(s) while true do end end`), Sinks: []plan.Sink{{ID: "polled"}}},
	} {
		t.Run(name, func(t *testing.T) {
			p.ID, p.Fingerprint = "aimc#0", "fp"
			p.Sources = []plan.Source{{ID: "polled", Interval: 10 * time.Millisecond}, {ID: "pushed"}}
			var log logBuffer
			sinks := newSinks()
			sinks.failFor = "polled"
			s := NewSupervisor(&fakeSources{value: 1}, sinks, slog.New(slog.NewTextHandler(&log, nil)))
			defer s.StopAll()
			s.Apply(context.Background(), []plan.Plan{p})
			waitFor(t, "failing", func() bool { return strings.Contains(log.String(), "plan failing") })
		})
	}
}

func TestPropertyWithoutValueIsMissing(t *testing.T) {
	// An AAS Property without a value reads as nil: the source has none, so
	// the error of an unguarded transformation is not a failure.
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) return { sum = s.polled + s.pushed } end`),
		Sources: []plan.Source{{ID: "polled", Interval: 10 * time.Millisecond}, {ID: "pushed"}},
		Sinks:   []plan.Sink{{ID: "sum"}},
	}
	var log logBuffer
	sources := &fakeSources{value: 1}
	sinks := newSinks()
	s := NewSupervisor(sources, sinks, slog.New(slog.NewTextHandler(&log, nil)))
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "a subscription", sources.subscribed)
	sources.push(nil)
	reads := sources.readCount()
	waitFor(t, "more polls", func() bool { return sources.readCount() >= reads+5 })
	if strings.Contains(log.String(), "failing") {
		t.Fatal("a source without a value was reported as failing")
	}
}

func TestPairsAreIndependent(t *testing.T) {
	// The pushed source never delivers, as an MQTT topic without a retained
	// message; the polled pair is still written.
	p := plan.Plan{
		ID: "aimc#1", Fingerprint: "fp",
		Sources: []plan.Source{{ID: "polled", Interval: 10 * time.Millisecond}, {ID: "pushed"}},
		Sinks:   []plan.Sink{{ID: "polled"}, {ID: "pushed"}},
	}
	sources := &fakeSources{value: 7}
	sinks := newSinks()
	sinks.failFor = "pushed" // nor does a value that does not fit hold back the other
	s := NewSupervisor(sources, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "polled 7", func() bool { return sinks.get("polled") == 7.0 })
	sources.push(1.0)
	sources.mu.Lock()
	sources.value = 8
	sources.mu.Unlock()
	waitFor(t, "polled 8", func() bool { return sinks.get("polled") == 8.0 })
}

func TestRunnerRecoversFromFailures(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script: compile(t, `function aimc_main(s)
  if s.x < 0 then error("negative") end
  if s.x == 1 then return { nope = 1 } end
  if s.x == 2 then return { broken = 2, out = 2 } end
  return { out = s.x }
end`),
		Sources: []plan.Source{{ID: "x"}},
		// The failing sink comes first: no later sink may depend on the order.
		Sinks: []plan.Sink{{ID: "broken"}, {ID: "out"}},
	}
	sources := &fakeSources{}
	sinks := newSinks()
	sinks.failFor = "broken"
	s := NewSupervisor(sources, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "subscription", sources.subscribed)

	r := s.runners["fp"]
	// Each value is evaluated on its own: the runner takes it before the next.
	push := func(v float64) {
		sources.push(v)
		waitFor(t, "the runner to take the value", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return len(r.latest) == 0
		})
	}
	push(-1) // a Lua error
	push(1)  // a result that is no SinkId
	push(2)  // a value that does not fit: nothing is written
	push(3)
	waitFor(t, "out 3", func() bool { return sinks.get("out") == 3.0 })
	if sinks.wrote(1.0) || sinks.wrote(-1.0) || sinks.wrote(2.0) {
		t.Fatal("a failed evaluation was written")
	}
}

func TestSubscribeIsRetried(t *testing.T) {
	subscribeRetry = 5 * time.Millisecond
	t.Cleanup(func() { subscribeRetry = time.Second })
	// Such as a secret file that is not mounted yet.
	sources := &fakeSources{subscribeErr: errors.New("secret missing")}
	sinks := newSinks()
	s := NewSupervisor(sources, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{{
		ID: "aimc#0", Fingerprint: "fp",
		Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x"}},
	}})
	waitFor(t, "a second attempt", func() bool { sources.mu.Lock(); defer sources.mu.Unlock(); return sources.subscribes >= 2 })
	sources.mu.Lock()
	sources.subscribeErr = nil
	sources.mu.Unlock()
	waitFor(t, "subscription", sources.subscribed)
	sources.push(4.0)
	waitFor(t, "x 4", func() bool { return sinks.get("x") == 4.0 })
}

type pausedRepository struct {
	aasclient.Submodels
	gate     chan struct{}
	attempts []string
}

func (a *pausedRepository) Patch(ctx context.Context, _, _ string, e types.ISubmodelElement) error {
	a.attempts = append(a.attempts, *e.(types.IProperty).Value())
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.gate:
	}
	if *e.(types.IProperty).Value() == "7" {
		return client.ErrForbidden
	}
	if len(a.attempts) == 1 {
		return errors.New("temporary outage")
	}
	return nil
}

func TestOrderedDelivery(t *testing.T) {
	telemetrytest.Start()
	synctest.Test(t, func(t *testing.T) {
		before := telemetrytest.Value(t, "datalink.queue.overflows")
		repo := &pausedRepository{gate: make(chan struct{})}
		w := writer.New(repo, 50, quiet)
		go w.Run(t.Context())
		src := &fakeSources{}
		p := plan.Plan{ID: "urn:aimc#0", Fingerprint: "fp", QueueCapacity: 3, Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x", ValueType: types.DataTypeDefXSDDouble}}}
		s := NewSupervisor(src, w, quiet)
		s.Apply(t.Context(), []plan.Plan{p})
		r := s.runners[p.Fingerprint]
		synctest.Wait()
		src.push(1.0)
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		admitted := time.Now()
		for _, v := range []float64{2, 3, 4} {
			src.deliver(v, endpoint.Metadata{ReceivedAt: admitted.Add(-time.Duration(v) * time.Second)}, nil)
		}
		synctest.Wait()
		if st := r.Status(); st.Queued != 3 || time.Since(st.Oldest) != 100*time.Millisecond || len(repo.attempts) != 1 {
			t.Fatalf("paused: %+v, attempts %v", st, repo.attempts)
		}
		if n := telemetrytest.Value(t, "datalink.queue.overflows") - before; n != 1 {
			t.Fatalf("overflow %v", n)
		}
		close(repo.gate)
		synctest.Wait()
		if st := s.Status()[0]; st.State != "failing" || st.Sink != "x" || st.Error != "temporary outage" {
			t.Fatalf("first retry %+v", st)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if !slices.Equal(repo.attempts, []string{"1", "1", "2", "3"}) || r.Status().Queued != 0 {
			t.Fatalf("after drain: %+v, attempts %v", r.Status(), repo.attempts)
		}
		// The rejected fourth update and the two-second retry must not
		// change either timestamp of the last admitted reading.
		if v := r.Status().SourceValues["x"]; v.Value != 3.0 || v.At != admitted || v.ReceivedAt != admitted.Add(-3*time.Second).UTC() {
			t.Fatalf("drained ordered queue: %+v", v)
		}
		src.push(7.0)
		src.push(8.0)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if st := s.Status()[0]; st.State != "running" || st.Queued != 0 || st.SinkValues["x"].Value != "8" || !slices.Equal(repo.attempts, []string{"1", "1", "2", "3", "7", "8"}) {
			t.Fatalf("after refusal: %+v, attempts %v", st, repo.attempts)
		}
		repo.gate = make(chan struct{})
		src.push(5.0)
		src.push(6.0)
		synctest.Wait()
		r.Stop()
		w.Forget(&p)
		close(repo.gate)
		time.Sleep(time.Second)
		synctest.Wait()
		if n, _ := w.Backlog(); n != 0 || slices.Contains(repo.attempts, "6") {
			t.Fatalf("stopped: %d pending, attempts %v", n, repo.attempts)
		}
	})
}

func TestOrderedRetryAfterConversionError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &pausedRepository{gate: make(chan struct{})}
		close(repo.gate)
		w := writer.New(repo, 50, quiet)
		go w.Run(t.Context())
		src := &fakeSources{}
		s := NewSupervisor(src, w, quiet)
		defer s.StopAll()
		s.Apply(t.Context(), []plan.Plan{{ID: "urn:aimc#0", Fingerprint: "fp", QueueCapacity: 1, Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x", ValueType: types.DataTypeDefXSDByte}}}})
		synctest.Wait()
		src.push(300.0)
		synctest.Wait()
		if st := s.Status()[0]; st.State != "failing" || !strings.Contains(st.Error, "does not fit") {
			t.Fatal(st)
		}
		src.push(1.0)
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		if st := s.Status()[0]; st.Sink != "x" || st.Error != "temporary outage" {
			t.Fatal(st)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if st := s.Status()[0]; st.State != "running" || st.Error != "" {
			t.Fatal(st)
		}
	})
}

func TestSourceFailureTimeUTC(t *testing.T) {
	at := time.Date(2026, 12, 1, 8, 0, 0, 123, time.FixedZone("CET", 3600))
	st := Status{SourceValues: map[string]Value{}}
	values, stale := map[string]any{}, map[string]error{}
	apply(update{source: "x", at: at, value: 1.0}, values, stale, &st)
	apply(update{source: "x", at: at.Add(time.Minute), err: errors.New("offline")}, values, stale, &st)
	if st.SourceValues["x"].At != at || st.SourceFailures["x"].At != at.Add(time.Minute).UTC() {
		t.Fatalf("last value %v, failure %v", st.SourceValues["x"].At, st.SourceFailures["x"].At)
	}
}

func TestOverflowInvalidatesSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sinks := newSinks()
		sinks.gate = make(chan struct{})
		p := plan.Plan{QueueCapacity: 1, Sources: []plan.Source{{ID: "a"}, {ID: "b"}}, Sinks: []plan.Sink{{ID: "a"}, {ID: "b"}}}
		r := Start(t.Context(), p, &fakeSources{}, sinks, quiet)
		r.send(update{source: "a", value: 1.0})
		synctest.Wait()
		failed := endpoint.Metadata{ReceivedAt: time.Now().UTC(), OPCUAMetadata: &endpoint.OPCUAMetadata{
			StatusCode: 0x80000000, Severity: "Bad",
		}}
		r.send(update{source: "a", meta: failed, err: errors.New("offline")})
		close(sinks.gate)
		synctest.Wait()
		r.send(update{source: "b", value: 2.0})
		synctest.Wait()
		r.Stop()
		if st := r.Status(); st.SourceFailures["a"].Metadata != failed || st.SourceValues["a"].OPCUAMetadata != nil ||
			st.State != "degraded" || st.Source != "a" || !slices.Equal(sinks.history, []any{1.0, 2.0}) {
			t.Fatalf("%+v, writes %v", st, sinks.history)
		}
	})
}

func TestReplacedBeforeEvaluation(t *testing.T) {
	telemetrytest.Start()
	synctest.Test(t, func(t *testing.T) {
		before := telemetrytest.Value(t, "datalink.source.replaced")
		sources, sinks := &fakeSources{}, newSinks()
		p := plan.Plan{Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x"}}}
		r := Start(t.Context(), p, sources, sinks, quiet)
		synctest.Wait()
		// One lock holds the runner until all three deliveries are in.
		latest := endpoint.Metadata{ReceivedAt: time.Now().Add(-time.Minute).UTC(), OPCUAMetadata: &endpoint.OPCUAMetadata{
			SourceTimestamp: time.Now().Add(-time.Hour), Severity: "Good",
		}}
		r.send(update{source: "x", value: 1.0}, update{source: "x", value: 2.0}, update{source: "x", value: 3.0, meta: latest})
		synctest.Wait()
		r.wake <- struct{}{} // another delivery woke the runner before it took the batch
		synctest.Wait()
		r.Stop()
		if v := r.Status().SourceValues["x"]; v.Value != 3.0 || v.Metadata != latest || !v.At.After(latest.ReceivedAt) {
			t.Fatalf("coalesced: %+v", v)
		}
		if got := telemetrytest.Value(t, "datalink.source.replaced") - before; got != 2 || !slices.Equal(sinks.history, []any{3.0}) {
			t.Fatalf("replacements %v, evaluations %v", got, sinks.history)
		}
	})
}

func TestSlowPlanDoesNotBlockDelivery(t *testing.T) {
	// MQTT delivers from one goroutine per broker, so delivery must not wait
	// for a plan that is busy.
	p := plan.Plan{ID: "aimc#0", Fingerprint: "fp", Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x"}}}
	sources := &fakeSources{}
	sinks := newSinks()
	sinks.gate = make(chan struct{})
	s := NewSupervisor(sources, sinks, quiet)
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "subscription", sources.subscribed)

	sources.push(0.0) // the runner now waits in Write
	for i := range 1000 {
		sources.push(float64(i + 1))
	}
	close(sinks.gate)
	waitFor(t, "the newest value", func() bool { return sinks.get("x") == 1000.0 })
	s.StopAll()
}

func TestChangedPlanRestarts(t *testing.T) {
	a := plan.Plan{ID: "aimc#0", Fingerprint: "a", Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x"}}}
	b := a
	b.Fingerprint = "b"
	sinks := newSinks()
	s := NewSupervisor(&fakeSources{}, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{a})
	s.Apply(context.Background(), []plan.Plan{b})
	if _, ok := s.runners["b"]; !ok || len(s.runners) != 1 || !slices.Equal(sinks.forgotten, []string{"a"}) {
		t.Fatalf("runners %v, forgotten %v", s.runners, sinks.forgotten)
	}
}

func TestInvalidPlansDoNotRun(t *testing.T) {
	s := NewSupervisor(&fakeSources{}, newSinks(), quiet)
	s.Apply(context.Background(), []plan.Plan{{ID: "aimc#2", Fingerprint: "bad", Findings: []string{"broken"}}})
	if len(s.runners) != 0 {
		t.Fatal("an invalid plan runs")
	}
}

// TestStatus: the status follows the plan from starting to running,
// failing and degraded, and lists invalid plans with their findings.
func TestStatus(t *testing.T) {
	p := plan.Plan{
		ID: "aimc#0", Fingerprint: "fp",
		Script:  compile(t, `function aimc_main(s) if s.x < 0 then error("negative") end return { out = s.x } end`),
		Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "out"}},
	}
	sources, sinks := &fakeSources{}, newSinks()
	s := NewSupervisor(sources, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p, {ID: "aimc#1", Fingerprint: "bad", Findings: []string{"broken"}, Sinks: []plan.Sink{{ID: "y"}}}})
	state := func(want, wantErr string) func() bool {
		return func() bool {
			st := s.Status()
			return len(st) == 2 && st[0].ID == "aimc#0" && st[0].State == want && strings.Contains(st[0].Error, wantErr)
		}
	}
	waitFor(t, "starting", state("starting", ""))
	if st := s.Status(); st[1].State != "invalid" || st[1].Findings[0] != "broken" || st[1].Sinks != 1 || st[0].Sources != 1 {
		t.Fatalf("status %+v", st)
	}
	waitFor(t, "subscription", sources.subscribed)
	sources.push(1.0)
	waitFor(t, "running", state("running", ""))
	if st := s.Status()[0]; st.SourceValues["x"].Value != 1.0 || st.SourceValues["x"].At.IsZero() || st.SinkValues["out"].Value != "1" {
		t.Fatalf("values %+v %+v", st.SourceValues, st.SinkValues)
	}
	if st := s.Status()[1]; st.SourceValues != nil || st.SinkValues != nil {
		t.Fatalf("an invalid plan has values: %+v", st)
	}
	// A write that fails in the writer.
	sinks.mu.Lock()
	sinks.failing = "out"
	sinks.mu.Unlock()
	if st := s.Status()[0]; st.State != "failing" || st.Sink != "out" || st.Error != "401 Unauthorized" {
		t.Fatalf("write failure: %+v", st)
	}
	sinks.mu.Lock()
	sinks.failing = ""
	sinks.mu.Unlock()
	since := s.Status()[0].Since
	sources.push(-1.0)
	waitFor(t, "failing", state("failing", "negative"))
	if !s.Status()[0].Since.After(since) {
		t.Error("the state's time did not change")
	}
	sources.deliver(nil, endpoint.Metadata{}, errors.New("device gone"))
	waitFor(t, "degraded", func() bool {
		st := s.Status()[0]
		return st.State == "degraded" && st.Source == "x" && st.Error == "device gone"
	})
	// A failing source keeps its last value; one without a value has none.
	if v := s.Status()[0].SourceValues["x"].Value; v != -1.0 {
		t.Fatalf("value of the failing source: %v", v)
	}
	// NaN, which JSON can not carry, is shown as text.
	sources.push(math.NaN())
	waitFor(t, "NaN", func() bool { return s.Status()[0].SourceValues["x"].Value == "NaN" })
	if _, err := json.Marshal(s.Status()); err != nil {
		t.Fatal(err)
	}
	sources.push(nil)
	waitFor(t, "no value", func() bool { _, ok := s.Status()[0].SourceValues["x"]; return !ok })
}

// TestStatusWhileStopping: the status is readable while plans stop, which
// waits for their subscriptions to end, and lists them until they have.
func TestStatusWhileStopping(t *testing.T) {
	p := plan.Plan{ID: "aimc#0", Fingerprint: "fp", Script: compile(t, `function aimc_main(s) return { out = s.x } end`),
		Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "out"}}}
	sources := &fakeSources{unsubscribe: make(chan struct{})}
	s := NewSupervisor(sources, newSinks(), quiet)
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "subscription", sources.subscribed)
	done := make(chan struct{})
	go func() { s.Apply(context.Background(), nil); close(done) }()
	waitFor(t, "stopping", func() bool {
		sources.mu.Lock()
		defer sources.mu.Unlock()
		return sources.unsubscribing == 1
	})
	st := make(chan []Status, 1)
	go func() { st <- s.Status() }()
	select {
	case st := <-st:
		if len(st) != 1 || st[0].ID != "aimc#0" {
			t.Errorf("status while stopping: %+v", st)
		}
	case <-time.After(time.Second):
		t.Fatal("the status blocks while a plan stops")
	}
	select {
	case <-done:
		t.Fatal("the plan stopped before its subscription ended")
	default:
	}
	close(sources.unsubscribe)
	<-done
	if st := s.Status(); len(st) != 0 {
		t.Errorf("status after stopping: %+v", st)
	}
}

// TestPlansStopTogether: every stopping plan is cancelled and forgotten
// before Apply waits for any, so one that is slow to unsubscribe holds up
// no other.
func TestPlansStopTogether(t *testing.T) {
	sources, sinks := &fakeSources{unsubscribe: make(chan struct{})}, newSinks()
	s := NewSupervisor(sources, sinks, quiet)
	var plans []plan.Plan
	for _, fp := range []string{"a", "b"} {
		plans = append(plans, plan.Plan{ID: "aimc#" + fp, Fingerprint: fp, Script: compile(t, `function aimc_main(s) return { out = s.x } end`),
			Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "out"}}})
	}
	s.Apply(context.Background(), plans)
	waitFor(t, "subscriptions", func() bool {
		sources.mu.Lock()
		defer sources.mu.Unlock()
		return sources.subscribes == 2
	})
	done := make(chan struct{})
	go func() { s.Apply(context.Background(), nil); close(done) }()
	waitFor(t, "both stopping", func() bool {
		sources.mu.Lock()
		defer sources.mu.Unlock()
		return sources.unsubscribing == 2
	})
	sinks.mu.Lock()
	forgotten := slices.Sorted(slices.Values(sinks.forgotten))
	sinks.mu.Unlock()
	if !slices.Equal(forgotten, []string{"a", "b"}) {
		t.Errorf("forgotten while stopping: %v", forgotten)
	}
	close(sources.unsubscribe)
	<-done
}

// TestTelemetry: a plan counts what its sources delivered, its evaluations and
// the errors of its transformation.
func TestTelemetry(t *testing.T) {
	telemetrytest.Start()
	value := func(name string, attrs ...attribute.KeyValue) float64 { return telemetrytest.Value(t, name, attrs...) }
	ok, failed := attribute.String("result", "ok"), attribute.String("result", "error")
	device := attribute.String("endpoint", "http://pm-200.local:8080")
	readsOK, readsFailed := value("datalink.reads", device, ok), value("datalink.reads", device, failed)
	evaluationsOK, luaErrors := value("datalink.evaluation.duration", ok), value("datalink.lua.errors")
	started := time.Now() // spans add up over the test binary

	p := plan.Plan{ID: "telemetry#0", Fingerprint: "metrics",
		Script: compile(t, `function aimc_main(s)
			if s.x < 0 then error("negative") end
			if s.x > 100 then return 1 end
			return { out = s.x }
		end`),
		Sources: []plan.Source{{ID: "x", Device: &aid.Property{Base: "http://PM-200.local:8080/api/"}}}, Sinks: []plan.Sink{{ID: "out"}}}
	sources, sinks := &fakeSources{}, newSinks()
	s := NewSupervisor(sources, sinks, quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "subscription", sources.subscribed)
	sources.push(1.0)
	waitFor(t, "an evaluation", func() bool { return value("datalink.evaluation.duration", ok) == evaluationsOK+1 })
	sinks.mu.Lock()
	written := sinks.span
	sinks.mu.Unlock()
	sources.push(-1.0)
	waitFor(t, "a Lua error", func() bool { return value("datalink.lua.errors") == luaErrors+1 })
	sources.push(200.0) // a result that is no table, which is no error raised in Lua
	waitFor(t, "a result that is no table", func() bool { return value("datalink.lua.errors") == luaErrors+2 })
	sinks.mu.Lock()
	sinks.failFor = "out" // a result that does not fit the sink
	sinks.mu.Unlock()
	sources.push(2.0)
	waitFor(t, "a result that does not fit", func() bool { return value("datalink.lua.errors") == luaErrors+3 })
	sinks.mu.Lock()
	sinks.failFor = ""
	sinks.mu.Unlock()
	sources.mu.Lock()
	deliver := sources.deliver
	sources.mu.Unlock()
	deliver(nil, endpoint.Metadata{}, errors.New("unreachable"))
	waitFor(t, "a failed read", func() bool { return value("datalink.reads", device, failed) == readsFailed+1 })
	if n := value("datalink.reads", device, ok); n != readsOK+4 {
		t.Errorf("%v reads, want %v", n, readsOK+4)
	}
	if n := value("datalink.evaluation.duration", failed); n < 1 {
		t.Errorf("%v failed evaluations", n)
	}
	// The runner took the failed read in a wake-up of its own before the
	// next value.
	waitFor(t, "a degraded plan", func() bool { return s.Status()[0].State == "degraded" })
	sources.push(3.0)

	// A span per evaluation, none for the failed read alone.
	var spans []sdktrace.ReadOnlySpan
	waitFor(t, "the span of the last evaluation", func() bool {
		spans = nil
		for _, s := range telemetrytest.Spans("evaluate") {
			if slices.Contains(s.Attributes(), attribute.String("datalink.plan", p.ID)) && s.StartTime().After(started) {
				spans = append(spans, s)
			}
		}
		if len(spans) < 5 {
			return false
		}
		events := spans[len(spans)-1].Events()
		return len(events) == 1 && !slices.ContainsFunc(events[0].Attributes, func(a attribute.KeyValue) bool { return a.Key == "datalink.error" })
	})
	if len(spans) != 5 {
		t.Fatalf("%d spans, want 5", len(spans))
	}
	first, raised := spans[0], spans[1]
	if !slices.Contains(first.Attributes(), attribute.String("datalink.result", "ok")) || first.Status().Code != codes.Unset {
		t.Errorf("first evaluation: %v, %+v", first.Attributes(), first.Status())
	}
	if first.SpanContext().SpanID() != written.SpanID() {
		t.Error("the write did not get the evaluation's span")
	}
	if events := first.Events(); len(events) != 1 || events[0].Name != "read" ||
		!slices.Contains(events[0].Attributes, attribute.String("datalink.source", "x")) || !slices.Contains(events[0].Attributes, device) {
		t.Errorf("events %+v", events)
	}
	if !slices.Contains(raised.Attributes(), attribute.String("datalink.result", "error")) ||
		raised.Status().Code != codes.Error || !strings.Contains(raised.Status().Description, "negative") {
		t.Errorf("failed evaluation: %v, %+v", raised.Attributes(), raised.Status())
	}
}

// twoSources delivers the values of two subscribed sources apart.
type twoSources struct {
	mu      sync.Mutex
	deliver map[string]endpoint.Deliver
}

func (f *twoSources) Poll(plan.Source, endpoint.Deliver) func() { return func() {} }

func (f *twoSources) Read(context.Context, plan.Source) (any, error) { return nil, nil }

func (f *twoSources) SubscribeSamples(_ context.Context, src plan.Source, deliver endpoint.Deliver) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deliver[src.ID] = deliver
	return func() {}, nil
}

func (f *twoSources) send(source string, v any, err error) {
	f.mu.Lock()
	deliver := f.deliver[source]
	f.mu.Unlock()
	deliver(v, endpoint.Metadata{}, err)
}

// TestReadEvents: an evaluation's span has the last value or error of each
// source since the evaluation before, also those of wake-ups without one.
func TestReadEvents(t *testing.T) {
	telemetrytest.Start()
	started := time.Now()
	p := plan.Plan{ID: "reads#0", Fingerprint: "reads",
		Script:  compile(t, `function aimc_main(s) return { out = (s.a or 0) + (s.b or 0) } end`),
		Sources: []plan.Source{{ID: "a"}, {ID: "b"}}, Sinks: []plan.Sink{{ID: "out"}}}
	sources := &twoSources{deliver: map[string]endpoint.Deliver{}}
	s := NewSupervisor(sources, newSinks(), quiet)
	defer s.StopAll()
	s.Apply(context.Background(), []plan.Plan{p})
	waitFor(t, "subscriptions", func() bool {
		sources.mu.Lock()
		defer sources.mu.Unlock()
		return len(sources.deliver) == 2
	})
	sources.send("b", nil, errors.New("b is down"))
	sources.send("a", nil, errors.New("a is down")) // no source has a value, so no evaluation
	time.Sleep(50 * time.Millisecond)               // for the runner to take both errors apart
	sources.send("b", 2.0, nil)
	var span sdktrace.ReadOnlySpan
	waitFor(t, "a span", func() bool {
		for _, s := range telemetrytest.Spans("evaluate") {
			if slices.Contains(s.Attributes(), attribute.String("datalink.plan", p.ID)) && s.StartTime().After(started) {
				span = s
			}
		}
		return span != nil
	})
	got := map[string]string{}
	for _, e := range span.Events() {
		source, err := "", ""
		for _, a := range e.Attributes {
			switch a.Key {
			case "datalink.source":
				source = a.Value.AsString()
			case "datalink.error":
				err = a.Value.AsString()
			}
		}
		got[source] = err
	}
	if want := map[string]string{"a": "a is down", "b": ""}; !maps.Equal(got, want) {
		t.Errorf("read events %v, want %v", got, want)
	}
}

func TestSourceReplacementSeries(t *testing.T) {
	telemetrytest.Start()
	InitMetrics(t.Context())
	const name = "datalink.source.replaced"
	before := telemetrytest.UnlabelledCounter(t, name)
	for i := range 1000 {
		id := fmt.Sprintf("urn:aimc#%d", i)
		p := plan.Plan{ID: id, Fingerprint: id, Sources: []plan.Source{{ID: id, Device: &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://broker:1883", Href: id}}}, Sinks: []plan.Sink{{ID: id, Path: id}}}
		r := Start(t.Context(), p, &fakeSources{}, newSinks(), quiet)
		r.send(update{source: id, value: id}, update{source: id, value: "new" + id})
		r.Stop()
	}
	if got := telemetrytest.UnlabelledCounter(t, name) - before; got != 1000 {
		t.Fatalf("got %d replacements", got)
	}
}
