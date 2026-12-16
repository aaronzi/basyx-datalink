// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package runtime runs plans: one runner per plan that reads its sources,
// evaluates the mapping whenever a value arrives, with the sources that have
// a fresh value, and hands the results to the writer; and a supervisor that starts and stops runners by fingerprint.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// Sources reads the sources of plans (the endpoint pool).
type Sources interface {
	// Poll reads the source every src.Interval until stop is called.
	Poll(src plan.Source, deliver func(any, error)) (stop func())
	Subscribe(ctx context.Context, src plan.Source, deliver func(any, error)) (func(), error)
}

// Sinks writes the results of plans (the writer).
type Sinks interface {
	// Write queues the values, keyed by SinkId, all or none of them.
	Write(ctx context.Context, p *plan.Plan, values map[string]any) error
	Forget(p *plan.Plan)
	// Failure gives the first sink whose last write failed, why, and since
	// when; an empty sink if none.
	Failure(p *plan.Plan) (sink string, since time.Time, err error)
	// Written gives the last value written to the sink and when, if any.
	Written(p *plan.Plan, sink string) (value string, at time.Time, ok bool)
}

// subscribeRetry is the first delay before a failed subscription is tried
// again; it doubles up to a maximum of 30 seconds.
var subscribeRetry = time.Second

// The instruments go to the global meter provider, which main sets when
// metrics are served.
var (
	meter          = otel.Meter("github.com/eclipse-basyx/basyx-datalink/internal/runtime")
	evaluations, _ = meter.Float64Histogram("datalink.evaluation.duration", metric.WithUnit("s"),
		metric.WithDescription("Evaluations of a plan by result: ok, error, or waiting for sources a transformation needs"),
		metric.WithExplicitBucketBoundaries(0.0005, 0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1))
	luaErrors, _ = meter.Int64Counter("datalink.lua.errors", metric.WithDescription("Evaluations that failed with an error of the transformation"))
	reads, _     = meter.Int64Counter("datalink.reads", metric.WithDescription("Values and errors that sources delivered, by endpoint origin, or aas for AAS sources, and result"))
)

var tracer = otel.Tracer("github.com/eclipse-basyx/basyx-datalink/internal/runtime")

// source is a source's endpoint, for its reads' metrics and span events.
type source struct {
	endpoint   attribute.KeyValue
	ok, failed metric.AddOption
}

func result(r string) metric.MeasurementOption {
	return metric.WithAttributeSet(attribute.NewSet(attribute.String("result", r)))
}

var (
	resultOK      = result("ok")
	resultError   = result("error")
	resultWaiting = result("waiting")
)

type update struct {
	source string
	value  any
	err    error
	at     time.Time
}

// Runner runs one plan.
type Runner struct {
	plan    plan.Plan
	sources Sources
	sinks   Sinks
	log     *slog.Logger
	cancel  context.CancelFunc
	done    chan struct{}

	// Sources deliver into latest without blocking, so a slow plan does not
	// hold up an MQTT connection that other plans share.
	mu     sync.Mutex
	latest map[string]update
	wake   chan struct{}
	status Status

	endpoints map[string]source // by SourceId
}

// Status is the state of a plan, for the admin API.
type Status struct {
	ID    string    `json:"id"`
	State string    `json:"state"` // starting, running, degraded, failing or invalid
	Since time.Time `json:"since,omitzero"`
	// Error is why the plan is failing, or why its source is degraded.
	Error    string   `json:"error,omitempty"`
	Source   string   `json:"source,omitempty"` // the stale source of a degraded plan
	Sink     string   `json:"sink,omitempty"`   // the sink whose writes fail
	Findings []string `json:"findings,omitempty"`
	Sources  int      `json:"sources"`
	Sinks    int      `json:"sinks"`
	// The last value of each source, by SourceId, and the last value
	// written to each sink, by SinkId.
	SourceValues map[string]Value `json:"sourceValues,omitempty"`
	SinkValues   map[string]Value `json:"sinkValues,omitempty"`
}

// Value is a value and when it arrived or was written.
type Value struct {
	Value any       `json:"value"`
	At    time.Time `json:"at"`
}

// Status gives the runner's state.
func (r *Runner) Status() Status {
	r.mu.Lock()
	st := r.status
	st.SourceValues = maps.Clone(st.SourceValues)
	r.mu.Unlock()
	// Outside the lock, which the sources need to deliver. JSON has no NaN
	// or infinity, which a device can send as a float without a type in the
	// AID; one of them would fail the whole answer.
	for id, v := range st.SourceValues {
		if _, err := json.Marshal(v.Value); err != nil {
			v.Value = fmt.Sprint(v.Value)
			st.SourceValues[id] = v
		}
	}
	return st
}

// Start starts a runner for the plan.
func Start(parent context.Context, p plan.Plan, sources Sources, sinks Sinks, log *slog.Logger) *Runner {
	ctx, cancel := context.WithCancel(parent)
	r := &Runner{
		plan: p, sources: sources, sinks: sinks,
		log:       log.With("plan", p.ID),
		cancel:    cancel,
		done:      make(chan struct{}),
		latest:    map[string]update{},
		wake:      make(chan struct{}, 1),
		status:    Status{ID: p.ID, State: "starting", Since: time.Now(), Sources: len(p.Sources), Sinks: len(p.Sinks), SourceValues: map[string]Value{}},
		endpoints: map[string]source{},
	}
	for _, src := range p.Sources {
		endpoint := "aas"
		if src.Device != nil {
			endpoint = secrets.Origin(src.Device.Base)
		}
		e := attribute.String("endpoint", endpoint)
		r.endpoints[src.ID] = source{
			endpoint: e,
			ok:       metric.WithAttributeSet(attribute.NewSet(e, attribute.String("result", "ok"))),
			failed:   metric.WithAttributeSet(attribute.NewSet(e, attribute.String("result", "error"))),
		}
	}
	go r.run(ctx)
	return r
}

// Stop stops the runner and waits for it. The supervisor makes the sinks
// forget the plan.
func (r *Runner) Stop() {
	r.cancel()
	<-r.done
}

// send keeps the newest update per source and wakes the runner.
func (r *Runner) send(u update) {
	u.at = time.Now()
	if src, ok := r.endpoints[u.source]; ok {
		opt := src.ok
		if u.err != nil {
			opt = src.failed
		}
		reads.Add(context.Background(), 1, opt)
	}
	r.mu.Lock()
	r.latest[u.source] = u
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Runner) run(ctx context.Context) {
	defer close(r.done)
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, src := range r.plan.Sources {
		if src.Interval > 0 {
			wg.Go(func() { r.poll(ctx, src) })
		} else {
			wg.Go(func() { r.subscribe(ctx, src) })
		}
	}

	r.log.Info("plan started", "sources", len(r.plan.Sources), "sinks", len(r.plan.Sinks))
	values := map[string]any{}
	stale := map[string]error{}
	state := ""
	setState := func(s string, args ...any) {
		if s != state {
			state = s
			r.log.Info("plan "+s, args...)
		}
		// The error and source may change in the same state.
		r.mu.Lock()
		if r.status.State != s {
			r.status.State, r.status.Since = s, time.Now()
		}
		r.status.Error, r.status.Source = "", ""
		for i := 0; i+1 < len(args); i += 2 {
			switch args[i] {
			case "error":
				r.status.Error, _ = args[i+1].(string)
			case "source":
				r.status.Source, _ = args[i+1].(string)
			}
		}
		r.mu.Unlock()
	}
	reads := map[string]update{} // since the evaluation before, for its span
	for {
		select {
		case <-ctx.Done():
			r.log.Info("plan stopped")
			return
		case <-r.wake:
		}
		// Values that arrived meanwhile fold into one evaluation.
		r.mu.Lock()
		for _, u := range r.latest {
			apply(u, values, stale, r.status.SourceValues)
			reads[u.source] = u
		}
		r.latest = map[string]update{}
		r.mu.Unlock()
		// Sources without a value yet, or failing ones, are left out, so the
		// other outputs of the mapping are still written.
		fresh := maps.Clone(values)
		for id := range stale {
			delete(fresh, id)
		}
		var err error
		span := trace.SpanFromContext(ctx)
		start := time.Now()
		if len(fresh) > 0 {
			var evalCtx context.Context
			evalCtx, span = tracer.Start(ctx, "evaluate", trace.WithAttributes(attribute.String("datalink.plan", r.plan.ID)))
			r.readEvents(span, reads)
			clear(reads)
			err = r.evaluate(evalCtx, fresh)
		}
		took, outcome, result := time.Since(start).Seconds(), resultOK, "ok"
		var scriptErr *luasandbox.ScriptError
		switch {
		case err != nil && len(fresh) < len(r.plan.Sources) && errors.As(err, &scriptErr):
			// Most likely a transformation that reads a source without a fresh
			// value, as the demo's do: nothing is written until it has one.
			r.log.Debug("waiting for sources", "error", short(err))
			degraded(stale, setState)
			outcome, result = resultWaiting, "waiting"
		case err != nil:
			setState("failing", "error", short(err))
			outcome, result = resultError, "error"
			span.SetStatus(codes.Error, short(err))
			var transformErr *transformError
			if errors.As(err, &transformErr) && ctx.Err() == nil {
				luaErrors.Add(ctx, 1)
			}
		default:
			if !degraded(stale, setState) {
				setState("running")
			}
		}
		if len(fresh) > 0 {
			evaluations.Record(ctx, took, outcome)
			span.SetAttributes(attribute.String("datalink.result", result))
			span.End()
		}
	}
}

// readEvents adds an event to the evaluation's span for the last value or
// error of each source since the evaluation before, at the time it came.
// Values are not recorded, as they are not logged above debug level.
func (r *Runner) readEvents(span trace.Span, reads map[string]update) {
	if !span.IsRecording() {
		return
	}
	for _, u := range reads {
		attrs := []attribute.KeyValue{attribute.String("datalink.source", u.source), r.endpoints[u.source].endpoint}
		if u.err != nil {
			attrs = append(attrs, attribute.String("datalink.error", short(u.err)))
		}
		span.AddEvent("read", trace.WithTimestamp(u.at), trace.WithAttributes(attrs...))
	}
}

// short gives the error's text cut to 1 KiB: a transformation can raise an
// error with a string of any size.
func short(err error) string {
	s := err.Error()
	if len(s) > 1<<10 {
		s = s[:1<<10] + fmt.Sprintf("… (%d bytes)", len(s))
	}
	return s
}

// degraded reports the first stale source, if there is one.
func degraded(stale map[string]error, setState func(string, ...any)) bool {
	for id, err := range stale {
		setState("degraded", "source", id, "error", short(err))
		return true
	}
	return false
}

// apply folds the update into the values, the stale sources and the
// status's last values. A failing source keeps its last value, which the
// degraded state marks stale.
func apply(u update, values map[string]any, stale map[string]error, last map[string]Value) {
	switch {
	case u.err != nil:
		stale[u.source] = u.err
	case u.value == nil:
		// A Property without a value: the source has none yet.
		delete(stale, u.source)
		delete(values, u.source)
		delete(last, u.source)
	default:
		delete(stale, u.source)
		values[u.source] = u.value
		last[u.source] = Value{u.value, u.at}
	}
}

// subscribe subscribes the source until the context ends, and tries again
// with backoff while subscribing fails, such as before a secret is mounted.
func (r *Runner) subscribe(ctx context.Context, src plan.Source) {
	delay := subscribeRetry
	for {
		stop, err := r.sources.Subscribe(ctx, src, func(v any, err error) {
			r.send(update{source: src.ID, value: v, err: err})
		})
		if err == nil {
			<-ctx.Done()
			stop()
			return
		}
		r.send(update{source: src.ID, err: err})
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (r *Runner) poll(ctx context.Context, src plan.Source) {
	stop := r.sources.Poll(src, func(v any, err error) {
		r.send(update{source: src.ID, value: v, err: err})
	})
	<-ctx.Done()
	stop()
}

// transformError is an error of the transformation, such as an error it
// raised, its time limit, a result that is no table, or a result that does
// not fit its sink's type.
type transformError struct{ error }

func (e *transformError) Unwrap() error { return e.error }

// evaluate runs the mapping on the values of the sources that have a fresh
// one and queues the results.
func (r *Runner) evaluate(ctx context.Context, values map[string]any) error {
	writes, err := Evaluate(ctx, &r.plan, values)
	if err != nil {
		return &transformError{err}
	}
	if r.plan.Script != nil {
		// The writer refuses only values that do not fit their sink, which
		// here are the transformation's results.
		if err := r.sinks.Write(ctx, &r.plan, writes); err != nil {
			return &transformError{err}
		}
		return nil
	}
	// Without a transformation the pairs are independent.
	var errs []error
	for _, sink := range r.plan.Sinks {
		if v, ok := writes[sink.ID]; ok {
			errs = append(errs, r.sinks.Write(ctx, &r.plan, map[string]any{sink.ID: v}))
		}
	}
	return errors.Join(errs...)
}

// Evaluate runs the plan's mapping on the values of the sources and gives
// the value of each sink that gets one, by SinkId.
func Evaluate(ctx context.Context, p *plan.Plan, values map[string]any) (map[string]any, error) {
	results := values
	if p.Script != nil {
		var err error
		if results, err = p.Script.Run(ctx, maps.Clone(values)); err != nil {
			return nil, err
		}
		for id := range results {
			if !slices.ContainsFunc(p.Sinks, func(s plan.Sink) bool { return s.ID == id }) {
				return nil, fmt.Errorf("aimc_main returned %q, which is no SinkId", id)
			}
		}
	}
	// A sink without a result is not written in this evaluation.
	writes := map[string]any{}
	for _, sink := range p.Sinks {
		if v, ok := results[sink.ID]; ok {
			writes[sink.ID] = v
		}
	}
	return writes, nil
}

// Supervisor keeps one runner per valid plan.
type Supervisor struct {
	sources Sources
	sinks   Sinks
	log     *slog.Logger

	mu      sync.Mutex         // for the status while Apply runs
	runners map[string]*Runner // by fingerprint
	invalid map[string]Status  // the invalid plans already reported, by fingerprint
}

// NewSupervisor creates a supervisor.
func NewSupervisor(sources Sources, sinks Sinks, log *slog.Logger) *Supervisor {
	return &Supervisor{sources: sources, sinks: sinks, log: log, runners: map[string]*Runner{}, invalid: map[string]Status{}}
}

// Status gives the state of every plan, valid or not, sorted by ID.
func (s *Supervisor) Status() []Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Collect(maps.Values(s.invalid))
	for _, r := range s.runners {
		st := r.Status()
		for _, sink := range r.plan.Sinks {
			if v, at, ok := s.sinks.Written(&r.plan, sink.ID); ok {
				if st.SinkValues == nil {
					st.SinkValues = map[string]Value{}
				}
				st.SinkValues[sink.ID] = Value{v, at}
			}
		}
		// Writes fail apart from the evaluation, in the writer.
		if st.State == "running" || st.State == "degraded" {
			if sink, since, err := s.sinks.Failure(&r.plan); sink != "" {
				st.State, st.Since, st.Error, st.Source, st.Sink = "failing", since, short(err), "", sink
			}
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b Status) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Apply makes the running plans the valid ones of plans: plans with an
// unchanged fingerprint keep running, others start or stop.
func (s *Supervisor) Apply(ctx context.Context, plans []plan.Plan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := map[string]plan.Plan{}
	invalid := map[string]Status{}
	for _, p := range plans {
		if len(p.Findings) > 0 {
			st, ok := s.invalid[p.Fingerprint]
			if !ok {
				s.log.Warn("plan is invalid and does not run", "plan", p.ID, "findings", p.Findings)
				st = Status{ID: p.ID, State: "invalid", Since: time.Now(), Findings: p.Findings, Sources: len(p.Sources), Sinks: len(p.Sinks)}
			}
			invalid[p.Fingerprint] = st
			continue
		}
		want[p.Fingerprint] = p
	}
	s.invalid = invalid
	stop := map[string]*Runner{}
	for fp, r := range s.runners {
		if _, ok := want[fp]; !ok {
			stop[fp] = r
		}
	}
	// Stopping waits for the sources to unsubscribe, which can take
	// seconds per device, so the status stays readable meanwhile, with
	// the stopping plans in their last state. Plans stop before their
	// successors start. All are cancelled and their queued writes dropped
	// first, so none keeps writing while another unsubscribes, such as
	// after another replica took them.
	s.mu.Unlock()
	for _, r := range stop {
		r.cancel()
		s.sinks.Forget(&r.plan)
	}
	for _, r := range stop {
		r.Stop()
	}
	s.mu.Lock()
	for fp := range stop {
		delete(s.runners, fp)
	}
	for fp, p := range want {
		if _, ok := s.runners[fp]; !ok {
			s.runners[fp] = Start(ctx, p, s.sources, s.sinks, s.log)
		}
	}
}

// StopAll stops every runner.
func (s *Supervisor) StopAll() {
	s.Apply(context.Background(), nil)
}
