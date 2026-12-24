// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package runtime runs plans: one runner per plan that reads its sources,
// evaluates the mapping whenever a value arrives, with the sources that have
// a fresh value, and hands the results to the writer; and a supervisor that starts and stops runners by fingerprint.
// A plan that writes to devices reads its AAS sources on events, evaluates
// only when a source changed, and takes the first values silently.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"

	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// Sources reads the sources of plans (the endpoint pool).
type Sources interface {
	// Poll reads the source every src.Interval until stop is called.
	Poll(src plan.Source, deliver endpoint.Deliver) (stop func())
	SubscribeSamples(ctx context.Context, src plan.Source, deliver endpoint.Deliver) (func(), error)
	// Read reads a source once: the AAS sources of plans that write to
	// devices, on events.
	Read(ctx context.Context, src plan.Source) (any, error)
}

// Devices writes the results of plans that write to devices (the device
// writer).
type Devices interface {
	Sinks
	// Prime takes the values as written without sending them.
	Prime(p *plan.Plan, values map[string]any)
	// MarkLoop marks the plan's sinks as fed by DataLink's own AAS writes.
	MarkLoop(p *plan.Plan, err error)
	Status(p *plan.Plan) map[string]writer.DeviceStatus
}

// Sinks writes the results of plans (the writer).
type Sinks interface {
	// Write queues the values, keyed by SinkId, all or none of them.
	Write(ctx context.Context, p *plan.Plan, values map[string]any) error
	Forget(p *plan.Plan)
	// Failure gives the first sink whose last write failed, why, and since
	// when; an empty sink if none.
	Failure(p *plan.Plan) (sink string, since time.Time, err error)
	Delivery(p *plan.Plan, sink string) writer.Delivery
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
	overflows, _ = meter.Int64Counter("datalink.queue.overflows", metric.WithDescription("Source updates dropped at queue capacity"))
	replaced, _  = meter.Int64Counter("datalink.source.replaced", metric.WithDescription("Source updates superseded before evaluation"))
	reads, _     = meter.Int64Counter("datalink.reads", metric.WithDescription("Values and errors that sources delivered, by endpoint origin, or aas for AAS sources, and result"))
)

// InitMetrics exposes zero counters before the first overload.
func InitMetrics(ctx context.Context) {
	replaced.Add(ctx, 0)
	overflows.Add(ctx, 0)
	staleSources.Add(ctx, 0)
	transitions.Add(ctx, 0, becameStale)
	transitions.Add(ctx, 0, recovered)
}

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
	meta   endpoint.Metadata
	err    error
	at     time.Time
	cause  string // the event that caused the read of an AAS source
}

type queuedUpdate struct {
	update
	// An overflow must not leave a failed or empty source fresh. Invalidate
	// after the admitted tail and before any later evaluation.
	invalidate map[string]update
}

// Runner runs one plan.
type Runner struct {
	publications []*publication
	plan         plan.Plan
	sources      Sources
	sinks        Sinks
	log          *slog.Logger
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}

	// Sources deliver into latest without blocking, so a slow plan does not
	// hold up an MQTT connection that other plans share.
	mu       sync.Mutex
	queue    []queuedUpdate // includes the update being evaluated, until its writes finish
	latest   map[string]update
	wake     chan struct{}
	status   Status
	sequence uint64
	stale    map[string]error
	watches  map[string]*watch
	timer    *time.Timer
	next     time.Time

	endpoints map[string]source // by SourceId

	// For a plan that writes to devices: the device writer, the AAS
	// writer's loop check, and the submodels whose AAS sources wait for a
	// read, with the event that asked for it.
	deferred map[string]deferredChange // causes waiting for a missing input, guarded by mu
	devices  Devices
	wrote    func(submodel, path string, value any) (planID string, ok bool)
	dirty    map[string]string
	reading  bool
	retry    time.Duration     // before the next read of a submodel whose read failed
	failed   map[string]string // submodels to read again when the retry fires, with their causes
}

// Status is the state of a plan, for the admin API.
type Status struct {
	Queued int       `json:"queued,omitempty"`
	Oldest time.Time `json:"oldest,omitzero"`
	ID     string    `json:"id"`
	State  string    `json:"state"` // starting, running, degraded, failing or invalid
	Since  time.Time `json:"since,omitzero"`
	// Error is why the plan is failing, or why its source is degraded.
	Error    string   `json:"error,omitempty"`
	Source   string   `json:"source,omitempty"` // the stale source of a degraded plan
	Sink     string   `json:"sink,omitempty"`   // the sink whose writes fail
	Findings []string `json:"findings,omitempty"`
	Sources  int      `json:"sources"`
	Sinks    int      `json:"sinks"`
	// The last value of each source, by SourceId, and the last value
	// written to each sink, by SinkId.
	SourceValues    map[string]Value           `json:"sourceValues,omitempty"`
	SourceFailures  map[string]SourceFailure   `json:"sourceFailures,omitempty"`
	SourceFreshness map[string]SourceFreshness `json:"sourceFreshness,omitempty"`
	Outputs         map[string]Output          `json:"outputs,omitempty"`
	SinkValues      map[string]Value           `json:"sinkValues,omitempty"`
	// DeviceSinks is the state of each device sink, by SinkId.
	DeviceSinks map[string]writer.DeviceStatus `json:"deviceSinks,omitempty"`
}

// Value is a value and when it arrived or was written.
type Value struct {
	endpoint.Metadata
	Value any       `json:"value"`
	At    time.Time `json:"at"`
}

// SourceFailure describes the latest failed observation until recovery.
// Its timestamps never replace those of the last usable value.
type SourceFailure struct {
	endpoint.Metadata
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

// Status gives the runner's state.
func (r *Runner) Status() Status {
	// Writers take r.mu to recheck commands. Read them first so delivery
	// cannot be newer than the evaluation visible in this snapshot.
	var devices map[string]writer.DeviceStatus
	deliveries := make(map[string]writer.Delivery, len(r.plan.Sinks))
	if r.plan.Writes() {
		devices = r.devices.Status(&r.plan)
		for id, d := range devices {
			deliveries[id] = d.Delivery
		}
	} else {
		for _, sink := range r.plan.Sinks {
			deliveries[sink.ID] = r.sinks.Delivery(&r.plan, sink.ID)
		}
	}
	r.mu.Lock()
	st := r.status
	if len(r.queue) > 0 {
		st.Queued, st.Oldest = len(r.queue), r.queue[0].at
	}
	st.Outputs = maps.Clone(st.Outputs)
	st.SourceValues = maps.Clone(st.SourceValues)
	st.SourceFailures = maps.Clone(st.SourceFailures)
	if r.watches != nil {
		now := time.Now()
		for id, w := range r.watches {
			if !w.since.IsZero() {
				if st.SourceFreshness == nil {
					st.SourceFreshness = map[string]SourceFreshness{}
				}
				st.SourceFreshness[id] = w.status(now)
			}
		}
	}
	r.mu.Unlock()
	st.DeviceSinks = devices
	for id, d := range deliveries {
		out, ok := st.Outputs[id]
		if !ok {
			continue
		}
		out.Delivery = d
		// A late cancellation belongs only to the decision that queued it.
		if d.Blocked != nil && d.Blocked == out.lastQueued && out.Reason == "" {
			out.Reason = "sequenceBlocked"
		}
		st.Outputs[id] = out
		if !d.WrittenAt.IsZero() {
			if st.SinkValues == nil {
				st.SinkValues = map[string]Value{}
			}
			st.SinkValues[id] = Value{Value: d.Value, At: d.WrittenAt}
		}
	}
	// Outside the lock, which the sources need to deliver. JSON has no NaN
	// or infinity, which a device can send as a float without a type in the
	// AID; one of them would fail the whole answer.
	for id, v := range st.SourceValues {
		v.Value = endpoint.JSONValue(v.Value)
		st.SourceValues[id] = v
	}
	return st
}

// Start starts a runner for the plan.
func Start(parent context.Context, p plan.Plan, sources Sources, sinks Sinks, log *slog.Logger) *Runner {
	return start(parent, p, sources, sinks, nil, nil, log)
}

func start(parent context.Context, p plan.Plan, sources Sources, sinks Sinks, devices Devices,
	wrote func(string, string, any) (string, bool), log *slog.Logger) *Runner {
	ctx, cancel := context.WithCancel(parent)
	if p.Writes() {
		sinks = devices
	}
	r := &Runner{
		devices: devices, wrote: wrote, dirty: map[string]string{},
		plan: p, sources: sources, sinks: sinks,
		log:       log.With("plan", p.ID),
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
		latest:    map[string]update{},
		stale:     map[string]error{},
		wake:      make(chan struct{}, 1),
		status:    Status{ID: p.ID, State: "starting", Since: time.Now(), Sources: len(p.Sources), Sinks: len(p.Sinks), SourceValues: map[string]Value{}},
		endpoints: map[string]source{},
	}
	for _, src := range p.Sources {
		endpoint := "aas"
		if src.Device != nil {
			endpoint = plan.TelemetryOrigin(src.Device)
		}
		e := attribute.String("endpoint", endpoint)
		r.endpoints[src.ID] = source{
			endpoint: e,
			ok:       metric.WithAttributeSet(attribute.NewSet(e, attribute.String("result", "ok"))),
			failed:   metric.WithAttributeSet(attribute.NewSet(e, attribute.String("result", "error"))),
		}
	}
	for _, sink := range p.Sinks {
		if o := sink.Device; o != nil && o.OPCUA != nil && o.OPCUA.Policy == "" {
			r.log.Warn("this plan writes over an OPC UA channel without security; anyone on the network path can change the writes",
				"sink", sink.ID, "endpoint", o.OPCUA.Endpoint)
		}
		if o := sink.Device; o != nil && o.SNMP != nil {
			r.log.Warn("this plan writes over SNMPv1 or SNMPv2c, which send the community in clear text; anyone on the network path can read it and change the writes",
				"sink", sink.ID, "agent", o.SNMP.Host)
		}
	}
	r.mu.Lock()
	r.watchSources()
	r.initOutputs()
	r.mu.Unlock()
	go r.run(ctx)
	if p.Writes() {
		// The values at the start, which are taken silently.
		for _, sm := range p.Follows {
			r.trigger(ctx, sm, "start")
		}
	}
	return r
}

// The backoff of failed AAS reads of write plans; tests shorten it and
// watch the delays.
var (
	retryFirst, retryLongest = time.Second, 30 * time.Second
	afterFunc                = time.AfterFunc
)

// trigger reads the plan's AAS sources in the submodel, after the read
// running now if there is one.
func (r *Runner) trigger(ctx context.Context, submodel, cause string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dirty[submodel] = cause
	if !r.reading {
		r.reading = true
		go r.readAAS(ctx)
	}
}

func (r *Runner) readAAS(ctx context.Context) {
	for {
		r.mu.Lock()
		dirty := r.dirty
		r.dirty = map[string]string{}
		if len(dirty) == 0 || ctx.Err() != nil {
			r.reading = false
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		failed := map[string]string{}
		// The reads of one pass go to the runner together, so that one
		// event is evaluated once, with all its values.
		var got []update
		for _, src := range r.plan.Sources {
			cause, ok := dirty[src.Submodel]
			if src.Device != nil || !ok {
				continue
			}
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			v, err := r.sources.Read(rctx, src)
			cancel()
			if ctx.Err() != nil {
				continue
			}
			if err != nil {
				failed[src.Submodel] = cause
			}
			u := update{source: src.ID, value: v, err: err, cause: cause}
			// Later reads in the same event batch can delay delivery.
			u.meta.ReceivedAt = time.Now()
			got = append(got, u)
		}
		r.send(got...)
		// A failed read is tried again, from 1s doubling up to 30s, so
		// that a change is not left until the next event. One retry waits
		// at a time, for all failed submodels.
		r.mu.Lock()
		switch {
		case len(failed) == 0:
			// A read of another submodel does not end the backoff of a
			// failed one that waits for its retry.
			if r.failed == nil && len(r.dirty) == 0 {
				r.retry = 0
			}
		case r.failed != nil:
			maps.Copy(r.failed, failed)
		default:
			r.failed = failed
			r.retry = min(retryLongest, max(retryFirst, 2*r.retry))
			afterFunc(r.retry, func() {
				// Under one lock, so that a read ending meanwhile sees the
				// retry as dirty and keeps the backoff.
				r.mu.Lock()
				defer r.mu.Unlock()
				for sm, cause := range r.failed {
					// A newer event that waits keeps its cause.
					if _, ok := r.dirty[sm]; !ok {
						r.dirty[sm] = cause
					}
				}
				r.failed = nil
				if !r.reading && len(r.dirty) > 0 && ctx.Err() == nil {
					r.reading = true
					go r.readAAS(ctx)
				}
			})
		}
		r.mu.Unlock()
	}
}

// Stop stops the runner and waits for it. The supervisor makes the sinks
// forget the plan.
func (r *Runner) Stop() {
	r.cancel()
	<-r.done
}

// send admits updates without waiting for evaluation or a PATCH.
func (r *Runner) send(us ...update) {
	r.mu.Lock()
	for _, u := range us {
		u.at = time.Now()
		if u.meta.ReceivedAt.IsZero() && u.value != nil {
			u.meta.ReceivedAt = u.at
		}
		if q := quality(u.meta); u.err == nil && (q == "Bad" || q == "Uncertain") {
			u.err = fmt.Errorf("rejected %s measurement", q)
		}
		if r.plan.Writes() {
			r.invalidateCommands(u)
		}
		if src, ok := r.endpoints[u.source]; ok {
			opt := src.ok
			if u.err != nil {
				opt = src.failed
			}
			reads.Add(context.Background(), 1, opt)
		}
		if capacity := r.plan.QueueCapacity; capacity > 0 {
			if len(r.queue) == capacity {
				overflows.Add(context.Background(), 1)
				if u.err != nil || u.value == nil {
					tail := &r.queue[len(r.queue)-1]
					if tail.invalidate == nil {
						tail.invalidate = map[string]update{}
					}
					tail.invalidate[u.source] = u
				}
			} else {
				r.queue = append(r.queue, queuedUpdate{update: u})
			}
			continue
		}
		if _, exists := r.latest[u.source]; exists {
			replaced.Add(context.Background(), 1)
		}
		r.latest[u.source] = u
	}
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
	if r.watches != nil {
		defer r.stopWatching()
	}
	writes := r.plan.Writes()
	for _, src := range r.plan.Sources {
		switch {
		case writes && src.Device == nil: // read on events
		case src.Interval > 0:
			wg.Go(func() { r.poll(ctx, src) })
		default:
			wg.Go(func() { r.subscribe(ctx, src) })
		}
	}

	r.log.Info("plan started", "sources", len(r.plan.Sources), "sinks", len(r.plan.Sinks))
	values := map[string]any{}
	stale := r.stale
	state := ""
	evalErr := ""                  // the last evaluation's error, until one succeeds
	looping := map[string]string{} // sources whose last value came from DataLink's own write, with the error
	// settle sets the state from what holds, in this order: an evaluation
	// error, a loop, a stale source.
	settle := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch {
		case evalErr != "":
			r.setState("failing", "", evalErr)
		case len(looping) > 0:
			r.setState("failing", "", looping[slices.Min(slices.Collect(maps.Keys(looping)))])
		default:
			r.setSourceState(false)
		}
		state = r.status.State
	}
	reads := map[string]update{} // since the evaluation before, for its span
	seen := map[string]bool{}    // sources that delivered a value since the start
	var owedBefore baseline      // before a deferred change, for priming
	for {
		select {
		case <-ctx.Done():
			r.log.Info("plan stopped")
			return
		case <-r.wake:
		}
		// Ordered plans evaluate only the head. Other plans fold updates together.
		var changed, first []string
		var loop error
		newLoop := false              // a source that was no loop is one now
		causes := map[string]string{} // the cause of each changed source
		var before baseline           // observations before this batch, for priming
		r.mu.Lock()
		if writes && len(seen) < len(r.plan.Sources) {
			before = r.baseline()
		}
		// A second wake can arrive before the first takes all updates.
		if r.plan.QueueCapacity > 0 && len(r.queue) > 0 {
			u := r.queue[0].update
			r.latest[u.source] = u
		}
		if len(r.latest) == 0 {
			r.mu.Unlock()
			continue
		}
		for _, u := range r.latest {
			// A value from DataLink's own write is left out of the values,
			// so that a change of another source does not send it either.
			if writes && u.err == nil && u.value != nil {
				if err := r.loopCheck(u); err != nil {
					_, was := looping[u.source]
					loop, newLoop = err, newLoop || !was
					looping[u.source] = short(err)
					seen[u.source] = true
					reads[u.source] = u
					continue
				}
			}
			if r.watches != nil {
				u.err = r.observe(u, time.Now())
			}
			// A read without a value counts as seen: the value that comes
			// next is a change.
			if writes && u.err == nil {
				delete(looping, u.source)
				old, had := values[u.source]
				switch {
				case !r.required(u.source):
					// Keep the source diagnostics without starting a command.
				case !seen[u.source]:
					if u.value != nil {
						first = append(first, u.source)
					}
				case u.value != nil && (!had || writer.Canonical(old) != writer.Canonical(u.value)):
					changed = append(changed, u.source)
					if w := r.watches[u.source]; w != nil && r.plan.Ordered {
						// Finish the running sequence within the old value's deadline.
						w.orderedUntil = nil
					}
					// The cause of a write is what changed a source.
					if u.cause == "" || u.cause == "start" {
						causes[u.source] = "source " + u.source
					} else {
						causes[u.source] = u.cause
					}
				}
				seen[u.source] = true
			}
			r.applyUpdate(u, values)
			reads[u.source] = u
		}
		clear(r.latest)
		if r.watches != nil {
			r.expire(time.Now())
			// Publish recovery with the reading, before a write can block.
			if r.status.State == "degraded" && r.watches[r.status.Source] != nil {
				r.setSourceState(r.plan.Script != nil && r.missingInput(values))
			}
			stale = nil
			if len(r.stale) > 0 {
				stale = maps.Clone(r.stale)
			}
		}
		var check func(string) bool
		var targets map[string]bool
		owed := len(r.deferred) != 0
		if owed {
			before = owedBefore
		}
		unchanged := writes && len(changed) == 0 && len(first) == 0 && !owed
		r.refreshOutputs(!unchanged, nil)
		if writes && (len(changed) > 0 || owed) {
			check = r.writeCheck(values, causes)
			targets = r.commandTargets(causes, r.missingInput(values) || len(stale) > 0)
		}
		for _, id := range first {
			before.samples[id] = r.status.SourceValues[id]
			delete(before.until, id)
			if w := r.watches[id]; w != nil {
				before.until[id] = w.deadline
			}
		}
		r.mu.Unlock()
		// primeFirst takes the batch's first values silently, with the values
		// from before the batch, so that a change or a loop in the same
		// batch does not send them.
		primeFirst := func() {
			if len(first) == 0 {
				return
			}
			if err := r.prime(ctx, before, stale, first); err != nil {
				r.log.Debug("priming the first values failed", "error", short(err))
			}
		}
		// The loop's value is left out of the values, so the other sources'
		// changes are still written: an event reads all sources of its
		// submodel, and one that stays a loop must not hold them back.
		if newLoop {
			r.devices.MarkLoop(&r.plan, loop)
		}
		silent := false
		if writes {
			switch {
			case unchanged:
				// Nothing new, such as an event for another element. A loop
				// ends when no source's last value is one, such as when a
				// source is set back to its value from before.
				settle()
				continue
			case len(changed) == 0 && !owed:
				silent = true
			case len(first) > 0:
				primeFirst()
			}
		}
		// Sources without a value yet, or failing ones, are left out, so the
		// other outputs of the mapping are still written.
		fresh := values
		if len(stale) != 0 {
			fresh = maps.Clone(values)
			for id := range stale {
				delete(fresh, id)
			}
		}
		var err error
		span := trace.SpanFromContext(ctx)
		start := time.Now()
		if len(fresh) > 0 {
			var evalCtx context.Context
			evalCtx, span = tracer.Start(ctx, "evaluate")
			r.readEvents(span, reads)
			clear(reads)
			switch {
			case silent:
				err = r.calculate(evalCtx, fresh, first, nil)
			case writes:
				cause := strings.Join(slices.Compact(slices.Sorted(maps.Values(causes))), ", ")
				err = r.calculate(writer.WithFreshness(writer.WithCause(evalCtx, cause), check), fresh, first, targets)
			default:
				err = r.evaluate(evalCtx, fresh)
			}
		}
		took, outcome, result := time.Since(start).Seconds(), resultOK, "ok"
		waiting := r.waitingForInput(err, fresh)
		if writes && !silent {
			if waiting {
				owedBefore = before
			} else {
				owedBefore = baseline{}
				r.mu.Lock()
				r.deferred = nil
				r.mu.Unlock()
			}
		}
		switch {
		case waiting:
			// Most likely a transformation that reads a source without a fresh
			// value, as the demo's do: nothing is written until it has one.
			r.log.Debug("waiting for sources", "error", short(err))
			// As for read-only plans before writes, a stale source replaces
			// an earlier error, and waiting keeps the state otherwise.
			if len(stale) > 0 {
				evalErr = ""
			}
			if len(stale) > 0 || writes && (state != "" || len(looping) > 0) {
				settle()
			}
			outcome, result = resultWaiting, "waiting"
		case err != nil:
			evalErr = short(err)
			settle()
			outcome, result = resultError, "error"
			span.SetStatus(codes.Error, short(err))
			var transformErr *transformError
			if errors.As(err, &transformErr) && ctx.Err() == nil {
				luaErrors.Add(ctx, 1)
			}
		default:
			evalErr = ""
			settle()
		}
		if len(fresh) > 0 {
			evaluations.Record(ctx, took, outcome)
			if span.IsRecording() {
				span.SetAttributes(attribute.String("datalink.plan", r.plan.ID), attribute.String("datalink.result", result))
			}
			span.End()
		}
		if r.plan.QueueCapacity > 0 {
			r.mu.Lock()
			invalid := r.queue[0].invalidate
			for _, u := range invalid {
				r.applyUpdate(u, values)
			}
			if len(invalid) > 0 {
				r.refreshOutputs(false, invalid)
			}
			r.queue[0] = queuedUpdate{}
			if len(r.queue) == 1 {
				// Reuse the slot when delivery keeps up with the source.
				r.queue = r.queue[:0]
			} else {
				r.queue = r.queue[1:]
			}
			if len(r.queue) > 0 {
				select {
				case r.wake <- struct{}{}:
				default:
				}
			}
			r.mu.Unlock()
			if len(invalid) > 0 {
				settle()
			}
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

// setSourceState reports any remaining stale source after a batch.
func (r *Runner) setSourceState(waiting bool) {
	for id, err := range r.stale {
		r.setState("degraded", id, short(err))
		return
	}
	if waiting {
		r.setState("starting", "", "")
	} else {
		r.setState("running", "", "")
	}
}

// setState runs under r.mu, including when a deadline fires during an evaluation.
func (r *Runner) setState(state, source, message string) {
	if r.status.State != state {
		r.status.State, r.status.Since = state, time.Now()
		switch state {
		case "degraded":
			r.log.Info("plan degraded", "source", source, "error", message)
		case "failing":
			r.log.Info("plan failing", "error", message)
		default:
			r.log.Info("plan " + state)
		}
	}
	r.status.Source, r.status.Error = source, message
}

func (r *Runner) applyUpdate(u update, values map[string]any) {
	// Clearing a Property removes the input without triggering Lua. Its
	// previous decision cannot describe a guard or default until it runs.
	if r.plan.Script != nil && u.err == nil && u.value == nil && values[u.source] != nil {
		for id, out := range r.status.Outputs {
			if slices.Contains(out.Inputs, u.source) {
				out.calculationReason = "waiting"
				r.status.Outputs[id] = out
			}
		}
	}
	if w := r.watches[u.source]; w != nil {
		if u.err != nil || u.value == nil {
			w.generation++
		} else if w.orderedUntil != nil {
			*w.orderedUntil = w.deadline
		}
		// An empty Property clears the value but cannot recover an expired source.
		if u.err == nil && u.value == nil && !w.since.IsZero() {
			delete(values, u.source)
			delete(r.status.SourceValues, u.source)
			return
		}
	}
	apply(u, values, r.stale, &r.status)
}

// apply folds the update into the values, the stale sources and the
// status's last values. A failing source keeps its last value, which the
// degraded state marks stale.
func apply(u update, values map[string]any, stale map[string]error, status *Status) {
	// Keep the monotonic receipt clock through freshness checks. UTC strips it.
	u.meta.ReceivedAt = u.meta.ReceivedAt.UTC()
	if u.err != nil {
		stale[u.source] = u.err
		if status.SourceFailures == nil {
			status.SourceFailures = map[string]SourceFailure{}
		}
		status.SourceFailures[u.source] = SourceFailure{Metadata: u.meta, At: u.at.UTC(), Error: short(u.err)}
		return
	}
	delete(status.SourceFailures, u.source)
	delete(stale, u.source)
	if u.value == nil {
		// A Property without a value: the source has none yet.
		delete(values, u.source)
		delete(status.SourceValues, u.source)
		return
	}
	values[u.source] = u.value
	status.SourceValues[u.source] = Value{Value: u.value, At: u.at, Metadata: u.meta}
}

// subscribe subscribes the source until the context ends, and tries again
// with backoff while subscribing fails, such as before a secret is mounted.
func (r *Runner) subscribe(ctx context.Context, src plan.Source) {
	delay := subscribeRetry
	for {
		stop, err := r.sources.SubscribeSamples(ctx, src, func(v any, meta endpoint.Metadata, err error) {
			r.send(update{source: src.ID, value: v, meta: meta, err: err})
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
	stop := r.sources.Poll(src, func(v any, meta endpoint.Metadata, err error) {
		r.send(update{source: src.ID, value: v, meta: meta, err: err})
	})
	<-ctx.Done()
	stop()
}

// loopCheck tells whether the value of an AAS source is the one DataLink
// last wrote to the element, so it came from DataLink and not from a
// change, and the plan's device sinks lead back to the element.
func (r *Runner) loopCheck(u update) error {
	if r.wrote == nil {
		return nil
	}
	for _, src := range r.plan.Sources {
		if src.ID != u.source || src.Device != nil {
			continue
		}
		if planID, ok := r.wrote(src.Submodel, src.Path, u.value); ok {
			return fmt.Errorf("source %q: the value of %s %s came from DataLink's write of plan %s, and this plan's device sinks, or the datapoints of their AID, lead back to the element; DataLink does not pass its own AAS writes back to a device",
				src.ID, src.Submodel, src.Path, planID)
		}
	}
	return nil
}

// A simultaneous change can renew the watch or clear a failure. Neither
// makes the earlier observation usable for a silent startup calculation.
type baseline struct {
	samples map[string]Value
	until   map[string]time.Time // absent for unmonitored inputs, zero for failed inputs
}

func (r *Runner) baseline() baseline {
	b := baseline{samples: maps.Clone(r.status.SourceValues), until: make(map[string]time.Time)}
	for id, w := range r.watches {
		if _, ok := b.samples[id]; ok {
			b.until[id] = w.deadline
		}
	}
	for id := range r.stale {
		b.until[id] = time.Time{}
	}
	return b
}

func (b baseline) expired(id string, now time.Time) bool {
	until, limited := b.until[id]
	return limited && !now.Before(until)
}

// prime evaluates silently: the results become the last written values of
// the device sinks, and nothing is sent.
func (r *Runner) prime(ctx context.Context, before baseline, stale map[string]error, first []string) error {
	values := make(map[string]any, len(before.samples))
	now := time.Now()
	for id, sample := range before.samples {
		if stale[id] == nil && !before.expired(id, now) {
			values[id] = sample.Value
		}
	}
	writes, err := Evaluate(ctx, &r.plan, values)
	if err != nil {
		return &transformError{err}
	}
	// The silent baseline must pass policy with its own observations,
	// including any older inputs used in place of simultaneous changes.
	r.mu.Lock()
	now = time.Now()
	r.expire(now)
	for _, sink := range r.plan.Sinks {
		id := sink.ID
		inputs := r.status.Outputs[id].Inputs
		_, reason := r.assess(before.samples, inputs, sink)
		if reason != "" || slices.ContainsFunc(inputs, func(src string) bool { return before.expired(src, now) }) ||
			!r.status.Outputs[id].usesFirst(first) {
			delete(writes, id)
		}
	}
	r.mu.Unlock()
	r.devices.Prime(&r.plan, writes)
	return nil
}

// transformError is an error of the transformation, such as an error it
// raised, its time limit, a result that is no table, or a result that does
// not fit its sink's type.
type transformError struct{ error }

func (e *transformError) Unwrap() error { return e.error }

// evaluate runs the mapping on the values of the sources that have a fresh
// one and queues the results.
func (r *Runner) evaluate(ctx context.Context, values map[string]any) error {
	return r.calculate(ctx, values, nil, nil)
}

// Only an error raised by the script itself may be a wait for a source.
// The plan state, metrics and output diagnostics use the same test.
func (r *Runner) waitingForInput(err error, values map[string]any) bool {
	var scriptErr *luasandbox.ScriptError
	if err == nil || !errors.As(err, &scriptErr) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.missingInput(values)
}

// The caller holds r.mu. An unused source cannot explain a Lua error.
func (r *Runner) missingInput(values map[string]any) bool {
	if len(values) >= len(r.plan.Sources) {
		return false
	}
	return slices.ContainsFunc(r.plan.Sources, func(src plan.Source) bool {
		_, present := values[src.ID]
		return !present && r.required(src.ID)
	})
}

func (r *Runner) calculate(ctx context.Context, values map[string]any, first []string, targets map[string]bool) error {
	if !r.plan.Writes() && r.plan.Script == nil {
		if len(values) > 1 {
			ctx = writer.WithInitialDeadline(ctx)
		}
		var errs []error
		for _, sink := range r.plan.Sinks {
			if v, ok := values[sink.ID]; ok {
				if err := r.submit(ctx, map[string]any{sink.ID: v}, sink.ID, nil, nil); err != nil {
					errs = append(errs, err)
				}
			}
		}
		return errors.Join(errs...)
	}
	writes, err := Evaluate(ctx, &r.plan, values)
	if err != nil {
		r.evaluationFailed(first, r.waitingForInput(err, values))
		return &transformError{err}
	}
	err = r.submit(ctx, writes, "", first, targets)
	if err != nil && !r.plan.Writes() {
		return &transformError{err}
	}
	return err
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
	publications []*publication
	sources      Sources
	sinks        Sinks
	log          *slog.Logger
	// Devices writes the plans that write to devices, and WroteTo is the
	// AAS writer's loop check. Set them before Apply.
	Devices Devices
	WroteTo func(submodel, path string, value any) (planID string, ok bool)
	// Retain keeps WroteTo's answers for the elements the running plans
	// write to and drops the rest.
	Retain func(running []plan.Plan)

	mu      sync.Mutex                 // for the status while Apply runs
	runners map[string]*Runner         // by fingerprint
	graph   atomic.Pointer[plan.Graph] // of the running plans, for the loop check
	invalid map[string]Status          // the invalid plans already reported, by fingerprint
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
		sinks := r.sinks
		st := r.Status()
		// Writes fail apart from the evaluation, in the writer.
		if st.State == "running" || st.State == "degraded" || st.Queued > 0 {
			if sink, since, err := sinks.Failure(&r.plan); sink != "" {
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
		if r.plan.Writes() {
			s.Devices.Forget(&r.plan)
		} else {
			s.sinks.Forget(&r.plan)
		}
	}
	for _, r := range stop {
		r.Stop()
	}
	s.mu.Lock()
	for fp := range stop {
		delete(s.runners, fp)
	}
	running := slices.Collect(maps.Values(want))
	if s.Retain != nil {
		s.Retain(running)
	}
	g := plan.NewGraph(running)
	s.graph.Store(&g)
	for fp, p := range want {
		if _, ok := s.runners[fp]; !ok {
			s.runners[fp] = start(ctx, p, s.sources, s.sinks, s.Devices, s.wroteTo(p), s.log)
		}
	}
	s.indexPublications()
}

// wroteTo is the loop check of a plan that writes to devices: a value
// DataLink wrote to an AAS element is a loop only if the plan's device sinks
// lead to that element through the running plans. Values that other mappings,
// of any AIMC, derived from other devices are passed on.
func (s *Supervisor) wroteTo(p plan.Plan) func(string, string, any) (string, bool) {
	if s.WroteTo == nil {
		return nil
	}
	return func(submodel, path string, value any) (string, bool) {
		planID, ok := s.WroteTo(submodel, path, value)
		return planID, ok && s.graph.Load().Leads(&p, submodel, path)
	}
}

// Trigger makes the plans that write to devices and follow the submodel
// read their AAS sources in it, after an update event. The cause, such as
// "event <id>", is logged with the writes it leads to.
func (s *Supervisor) Trigger(submodel, cause string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runners {
		for _, sm := range r.plan.Follows {
			if submodel == "" || sm == submodel {
				r.trigger(r.ctx, sm, cause)
			}
		}
	}
}

// StopAll stops every runner.
func (s *Supervisor) StopAll() {
	s.Apply(context.Background(), nil)
}
