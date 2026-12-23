// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package writer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Results of device writes besides endpoint's: unknown after an unclear
// failure of a write that is not repeated, loop for a value that came from
// DataLink's own write to the AAS and that the plan's device sinks lead
// back to.
const (
	Unknown = "unknown"
	Loop    = "loop"
)

// Sender prepares and sends device writes (the endpoint pool).
type Sender interface {
	Prepare(ctx context.Context, d *aid.Property, value any) (*endpoint.Request, error)
	Send(ctx context.Context, d *aid.Property, r *endpoint.Request) endpoint.Outcome
}

var deviceWrites, _ = otel.Meter("github.com/eclipse-basyx/basyx-datalink/internal/writer").Int64Counter("datalink.device.writes",
	metric.WithDescription("Writes to devices by the origin of the device's endpoint and result: written, sent, refused, failed or unknown"))

// Devices writes the values of device sinks: per sink, or per plan for
// ordered sinks, one write at a time and the newest value waiting, at most
// maxPerSecond per device endpoint. Failures before the request reached the
// device are retried, and those after it only for writes that may be
// repeated. Refused writes are not retried.
type Devices struct {
	send     Sender
	interval time.Duration
	backoff  time.Duration // the first delay before a retry; doubles up to 30s
	log      *slog.Logger
	// Owns tells whether this replica still owns a plan, by its ID; writes of
	// others are dropped. All if nil.
	Owns func(planID string) bool

	mu     sync.Mutex
	plans  map[string]*devicePlan // by fingerprint
	queues map[string]*queue      // by fingerprint, and SinkId unless ordered
	next   map[string]time.Time   // per endpoint, the earliest time of its next write
}

type devicePlan struct {
	ctx    context.Context // done once the plan is forgotten
	cancel context.CancelFunc
	sinks  map[string]*sinkState
}

type sinkState struct {
	success, failed, active *Observation
	blocked                 *Observation // last command dropped with its ordered sequence
	last                    string       // the value last written, or taken at the plan's start
	silent                  string       // a later silent result, until the output changes
	written                 *Timed       // the value last written, and when
	status                  DeviceStatus
	failing                 time.Time // since when its writes fail
	pending                 *job      // the job of status.Pending
	running                 *job      // outstanding step in the running ordered sequence
}

// DeviceStatus is the state of a device sink, for the admin API.
type DeviceStatus struct {
	Delivery Delivery `json:"-"`
	Binding  string   `json:"binding"`
	Target   string   `json:"target"`
	Node     string   `json:"node,omitempty"`
	Topic    string   `json:"topic,omitempty"`
	// Last is the last value handed to the writer, Pending one that waits
	// for the rate limit or a retry.
	Last     *Timed    `json:"last,omitempty"`
	Pending  *Timed    `json:"pending,omitempty"`
	Result   string    `json:"result,omitempty"`
	ResultAt time.Time `json:"resultAt,omitzero"`
	Answer   string    `json:"answer,omitempty"` // of the device, for a refused write
	Error    string    `json:"error,omitempty"`
}

// Timed is a value and when it came.
type Timed struct {
	Value any       `json:"value"`
	At    time.Time `json:"at"`
}

type queue struct {
	running bool
	waiting *job
	newer   chan struct{} // a job waits
}

type job struct {
	at           time.Time
	observations map[string]*Observation
	fresh        func(string) bool
	plan         *plan.Plan
	state        *devicePlan
	writes       []plan.Sink
	values       map[string]any
	cause        string
	span         trace.SpanContext
}

type freshnessKey struct{}

// WithFreshness checks the inputs of a queued device command by SinkId
// before each attempt and after waiting for a rate-limit slot.
func WithFreshness(ctx context.Context, fresh func(string) bool) context.Context {
	return context.WithValue(ctx, freshnessKey{}, fresh)
}

type causeKey struct{}

// WithCause gives a context whose device writes are logged as caused by
// cause, such as an event or a source.
func WithCause(ctx context.Context, cause string) context.Context {
	return context.WithValue(ctx, causeKey{}, cause)
}

// CauseOf gives the cause WithCause put in the context.
func CauseOf(ctx context.Context) string {
	cause, _ := ctx.Value(causeKey{}).(string)
	return cause
}

// NewDevices creates a device writer.
func NewDevices(send Sender, maxPerSecond float64, log *slog.Logger) *Devices {
	return &Devices{
		send:     send,
		interval: time.Duration(float64(time.Second) / maxPerSecond),
		backoff:  time.Second,
		log:      log,
		plans:    map[string]*devicePlan{},
		queues:   map[string]*queue{},
		next:     map[string]time.Time{},
	}
}

// state gives the plan's state, creating it. The caller holds w.mu.
func (w *Devices) state(p *plan.Plan) *devicePlan {
	s := w.plans[p.Fingerprint]
	if s == nil {
		ctx, cancel := context.WithCancel(context.Background())
		s = &devicePlan{ctx: ctx, cancel: cancel, sinks: map[string]*sinkState{}}
		for _, sink := range p.Sinks {
			t := endpoint.TargetOf(sink.Device)
			s.sinks[sink.ID] = &sinkState{status: DeviceStatus{Binding: t.Binding, Target: t.Target, Node: t.Node, Topic: t.Topic}}
		}
		w.plans[p.Fingerprint] = s
	}
	return s
}

// Canonical gives a value's form for comparing it with the last one.
func Canonical(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// Prime takes the values as the last written ones without sending them,
// for the silent evaluation at a plan's start.
func (w *Devices) Prime(p *plan.Plan, values map[string]any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.state(p)
	for id, v := range values {
		if st := s.sinks[id]; st != nil {
			if !p.Ordered && st.status.Last != nil {
				// A first reading can produce other Lua outputs too. An expired
				// command may be among them. Keep the last actual write intact.
				st.silent = Canonical(v)
				// A command already queued still needs delivery, even if a
				// fresh input change replaces it with the same result.
				if pending := st.status.Pending; pending != nil && Canonical(pending.Value) == st.silent {
					st.silent = ""
				}
			} else {
				st.last = Canonical(v)
			}
		}
	}
}

// Write queues the values of the plan's sinks, keyed by SinkId. Without
// order, each sink is written on its own and a value equal to the last one
// is skipped. With order, the values are written in the order of the sinks,
// all of them. With ctx done, as for a stopping plan, it queues nothing.
func (w *Devices) Write(ctx context.Context, p *plan.Plan, values map[string]any) error {
	cause := CauseOf(ctx)
	fresh, _ := ctx.Value(freshnessKey{}).(func(string) bool)
	span := trace.SpanContextFromContext(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s := w.state(p)
	now := time.Now()
	ordered := &job{at: now, observations: observations(ctx), fresh: fresh, plan: p, state: s, values: values, cause: cause, span: span}
	for _, sink := range p.Sinks {
		v, ok := values[sink.ID]
		if !ok {
			continue
		}
		st := s.sinks[sink.ID]
		st.status.Last = &Timed{v, now}
		if st.silent != "" {
			if st.silent == Canonical(v) {
				continue
			}
			st.silent = ""
		}
		// The value to compare with is the one on its way, if there is one.
		last := st.last
		if st.status.Pending != nil {
			last = Canonical(st.status.Pending.Value)
		}
		if !p.Ordered && last == Canonical(v) {
			// An invalidated job cannot deliver this value anymore.
			if st.pending == nil || st.pending.fresh == nil || st.pending.fresh(sink.ID) {
				continue
			}
		}
		j := ordered
		if !p.Ordered {
			j = &job{observations: observations(ctx), fresh: fresh, plan: p, state: s, writes: []plan.Sink{sink}, values: values, cause: cause, span: span}
			w.enqueue(p.Fingerprint+"\x00"+sink.ID, j)
		} else {
			ordered.writes = append(ordered.writes, sink)
		}
		st.status.Pending, st.pending = &Timed{v, now}, j
	}
	if p.Ordered && len(ordered.writes) > 0 {
		w.enqueue(p.Fingerprint, ordered)
	}
	return nil
}

// enqueue runs the job, or lets it wait for the running one of its queue,
// replacing a waiting one. The caller holds w.mu.
func (w *Devices) enqueue(key string, j *job) {
	q := w.queues[key]
	if q == nil {
		q = &queue{newer: make(chan struct{}, 1)}
		w.queues[key] = q
	}
	if q.running {
		// A replaced job's pending values that no newer job took are gone.
		if old := q.waiting; old != nil {
			for _, sink := range old.writes {
				if st := old.state.sinks[sink.ID]; st != nil && st.pending == old {
					st.status.Pending, st.pending = nil, st.running
					if running := st.running; running != nil {
						st.status.Pending = &Timed{running.values[sink.ID], running.at}
					}
				}
			}
		}
		q.waiting = j
		select {
		case q.newer <- struct{}{}:
		default:
		}
		return
	}
	q.running = true
	j.markRunning()
	go w.run(key, q, j)
}

// A newer waiting job can hide a step in the running sequence. Keep
// that job until the step finishes, in case the newer job is replaced.
func (j *job) markRunning() {
	if j.plan.Ordered {
		for _, sink := range j.writes {
			j.state.sinks[sink.ID].running = j
		}
	}
}

func (w *Devices) run(key string, q *queue, j *job) {
	for j != nil {
		w.process(q, j)
		w.mu.Lock()
		j, q.waiting = q.waiting, nil
		select {
		case <-q.newer:
		default:
		}
		if j != nil {
			j.markRunning()
		} else {
			q.running = false
			if w.queues[key] == q {
				delete(w.queues, key)
			}
		}
		w.mu.Unlock()
	}
}

// process writes the job's sinks in order. A write that is refused, or
// whose outcome is unknown, ends it, and the rest are not written.
func (w *Devices) process(q *queue, j *job) {
	for i, sink := range j.writes {
		if j.state.ctx.Err() != nil {
			return
		}
		if w.Owns != nil && !w.Owns(j.plan.ID) {
			w.log.Debug("another replica owns the plan now; device writes dropped", "plan", j.plan.ID)
			w.dropPending(j, j.writes[i:])
			return
		}
		if !w.write(q, j, sink) {
			// Also the sink itself, whose retry a newer job may have cut short.
			w.dropPending(j, j.writes[i:])
			return
		}
	}
}

// write writes one sink, with retries. It tells whether the sequence goes
// on.
func (w *Devices) write(q *queue, j *job, sink plan.Sink) bool {
	d := sink.Device
	value := j.values[sink.ID]
	// A value that the write before this one, still on its way when the
	// job was queued, already wrote is not written again.
	if !j.plan.Ordered {
		w.mu.Lock()
		st := j.state.sinks[sink.ID]
		same := st != nil && st.last == Canonical(value)
		if same && st.pending == j {
			st.status.Pending, st.pending = nil, nil
		}
		w.mu.Unlock()
		if same {
			return true
		}
	}
	for attempt := 1; ; attempt++ {
		if j.fresh != nil && !j.fresh(sink.ID) {
			return false
		}
		ctx, cancel := context.WithTimeout(j.state.ctx, 15*time.Second)
		req, err := w.send.Prepare(ctx, d, value)
		var out endpoint.Outcome
		switch {
		case err != nil && endpoint.NotSent(err):
			out = endpoint.Outcome{Result: endpoint.Failed, Err: err}
		case err != nil:
			// DataLink refuses a value that does not fit before sending it.
			out = endpoint.Outcome{Result: endpoint.Refused, Err: err}
		default:
			// A newer value replaces one that waits for its slot, unless
			// it belongs to a sequence.
			var newer chan struct{}
			if !j.plan.Ordered {
				newer = q.newer
			}
			if !w.wait(j, sink, newer) {
				cancel()
				return false
			}
			// The write itself is not cut short by a stopping plan.
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			out = w.sendSpan(sctx, j, sink, req)
			scancel()
		}
		cancel()
		if out.Result == endpoint.Failed && out.Reached && !repeatable(d) {
			out.Result = Unknown
		}
		w.record(j, sink, req, value, out)
		switch out.Result {
		case endpoint.Written, endpoint.Sent:
			return true
		case endpoint.Refused, Unknown:
			return false
		}
		delay := min(30*time.Second, w.backoff<<min(attempt-1, 5))
		delay = delay/2 + rand.N(delay/2+1)
		select {
		case <-time.After(delay):
		case <-q.newer:
			// A newer value replaces this one; the running sequence ends.
			select {
			case q.newer <- struct{}{}:
			default:
			}
			return false
		case <-j.state.ctx.Done():
			return false
		}
	}
}

// repeatable tells whether a write may be sent again after an unclear
// failure: all but HTTP POST and PATCH, CAN, BACnet, EtherNet/IP and S7 writes and IO-Link commands.
func repeatable(d *aid.Property) bool {
	switch {
	case d.CAN != nil || d.BACnet != nil || d.S7 != nil || d.ENIP != nil:
		return false
	case d.IOLink != nil:
		return !d.IOLink.Command
	case d.Binding == aid.BindingHTTP:
		return d.Method == "PUT"
	}
	return true
}

func modbusUnit(d *aid.Property) string {
	if d.Modbus != nil {
		return fmt.Sprintf("/%d", d.Modbus.Unit)
	}
	return ""
}

// wait waits for the endpoint's next slot of the rate limit. It tells
// false if the plan stops, a newer value arrives or the command expires.
func (w *Devices) wait(j *job, sink plan.Sink, newer chan struct{}) bool {
	ctx := j.state.ctx
	endpointKey := plan.DeviceOrigin(sink.Device) + modbusUnit(sink.Device)
	// A slot is taken only when the write goes out, so that a wait that
	// a newer value ends leaves the slot to it.
	for {
		w.mu.Lock()
		now, next := time.Now(), w.next[endpointKey]
		if !next.After(now) {
			if j.fresh != nil && !j.fresh(sink.ID) {
				w.mu.Unlock()
				return false
			}
			j.state.sinks[sink.ID].active = j.observations[sink.ID]
			w.next[endpointKey] = time.Now().Add(w.interval)
			w.mu.Unlock()
			return true
		}
		w.mu.Unlock()
		select {
		case <-time.After(next.Sub(now)):
		case <-newer:
			select {
			case newer <- struct{}{}:
			default:
			}
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (w *Devices) sendSpan(ctx context.Context, j *job, sink plan.Sink, req *endpoint.Request) endpoint.Outcome {
	ctx, span := tracer.Start(trace.ContextWithSpanContext(ctx, j.span), "write", trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("datalink.plan", j.plan.ID), attribute.String("datalink.sink", sink.ID),
			attribute.String("datalink.target", "device"), attribute.String("datalink.endpoint", plan.TelemetryOrigin(sink.Device))))
	defer span.End()
	out := w.send.Send(ctx, sink.Device, req)
	span.SetAttributes(attribute.String("datalink.result", out.Result))
	if out.Err != nil {
		span.SetStatus(codes.Error, out.Err.Error())
	}
	return out
}

// dropPending clears the pending values of sinks that the job will not
// write, unless a newer job put its value there.
func (w *Devices) dropPending(j *job, sinks []plan.Sink) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, sink := range sinks {
		st := j.state.sinks[sink.ID]
		if st.running == j {
			st.running = nil
		}
		if st.pending == j {
			if j.plan.Ordered {
				st.blocked = j.observations[sink.ID]
			}
			st.status.Pending, st.pending = nil, nil
		}
	}
}

// record keeps the outcome for the status, counts and logs it.
func (w *Devices) record(j *job, sink plan.Sink, req *endpoint.Request, value any, out endpoint.Outcome) {
	// As for reads, so that both name a device the same way.
	origin := plan.TelemetryOrigin(sink.Device)
	deviceWrites.Add(context.Background(), 1, metric.WithAttributeSet(attribute.NewSet(
		attribute.String("endpoint", origin), attribute.String("result", out.Result))))
	now := time.Now()
	errText := ""
	if out.Err != nil {
		errText = short(out.Err.Error())
	}
	target := endpoint.TargetOf(sink.Device)
	if req != nil {
		target = req
	}
	// A record of what DataLink sent to which device, with the value.
	w.log.Info("device write", "plan", j.plan.ID, "sink", sink.ID, "endpoint", origin, "target", target.Target,
		"node", target.Node, "topic", target.Topic, "value", short(Canonical(value)), "result", out.Result,
		"answer", out.Answer, "error", errText, "cause", j.cause)

	w.mu.Lock()
	defer w.mu.Unlock()
	st := j.state.sinks[sink.ID]
	if st == nil || j.state.ctx.Err() != nil {
		return
	}
	st.active = nil
	st.status.Result, st.status.ResultAt, st.status.Answer, st.status.Error = out.Result, now, out.Answer, errText
	switch out.Result {
	case endpoint.Written, endpoint.Sent:
		st.success, st.failed = j.observations[sink.ID], nil
		st.last, st.failing, st.written = Canonical(value), time.Time{}, &Timed{value, now}
	case endpoint.Refused, Unknown:
		// Sent again only for another value: most refusals are for good,
		// and a write that may have arrived must not be repeated.
		st.last = Canonical(value)
	default:
		st.last = ""
	}
	if out.Result != endpoint.Written && out.Result != endpoint.Sent {
		st.failed = j.observations[sink.ID]
		if st.failing.IsZero() {
			st.failing = now
		}
	}
	if out.Result != endpoint.Failed {
		st.running = nil
		if st.pending == j {
			st.status.Pending, st.pending = nil, nil
		}
	}
}

// short cuts a text to 1 KiB.
func short(s string) string {
	if len(s) > 1<<10 {
		return s[:1<<10] + fmt.Sprintf("… (%d bytes)", len(s))
	}
	return s
}

// MarkLoop marks the plan's sinks with a loop: a source's value came from
// DataLink's own write to the AAS, and the sinks lead back to it, so that
// value is not written. A sink
// whose write failed keeps its failure.
func (w *Devices) MarkLoop(p *plan.Plan, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.state(p)
	now := time.Now()
	for _, st := range s.sinks {
		if !st.failing.IsZero() {
			continue
		}
		// The runner keeps the plan failing until a value is no loop.
		st.status.Result, st.status.ResultAt, st.status.Error, st.status.Answer = Loop, now, short(err.Error()), ""
	}
}

// Forget drops what the writer holds for a stopped plan; its queued writes
// are dropped and a running one is not retried.
func (w *Devices) Forget(p *plan.Plan) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s := w.plans[p.Fingerprint]; s != nil {
		s.cancel()
		delete(w.plans, p.Fingerprint)
	}
}

// Failure gives the first sink of the plan whose last write did not go
// through, why, and since when.
func (w *Devices) Failure(p *plan.Plan) (sink string, since time.Time, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.plans[p.Fingerprint]
	if s == nil {
		return "", time.Time{}, nil
	}
	for _, sk := range p.Sinks {
		if st := s.sinks[sk.ID]; st != nil && !st.failing.IsZero() {
			msg := st.status.Result
			if st.status.Error != "" {
				msg += ": " + st.status.Error
			}
			return sk.ID, st.failing, fmt.Errorf("%s", msg)
		}
	}
	return "", time.Time{}, nil
}

// Written gives the last value written to the plan's sink and when, if any.
func (w *Devices) Written(p *plan.Plan, sink string) (string, time.Time, bool) {
	d := w.Delivery(p, sink)
	return d.Value, d.WrittenAt, !d.WrittenAt.IsZero()
}

// Status gives the state of the plan's device sinks, by SinkId.
func (w *Devices) Status(p *plan.Plan) map[string]DeviceStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.plans[p.Fingerprint]
	out := map[string]DeviceStatus{}
	for _, sink := range p.Sinks {
		var st DeviceStatus
		if s != nil && s.sinks[sink.ID] != nil {
			st = s.sinks[sink.ID].status
			st.Delivery = s.sinks[sink.ID].delivery(sink.ID)
		} else {
			t := endpoint.TargetOf(sink.Device)
			st = DeviceStatus{Binding: t.Binding, Target: t.Target, Node: t.Node, Topic: t.Topic}
		}
		// JSON has no NaN or infinity, which a device source can deliver;
		// one of them would fail the whole answer.
		st.Last, st.Pending = encodable(st.Last), encodable(st.Pending)
		out[sink.ID] = st
	}
	return out
}

// encodable gives the value as JSON can encode it.
func encodable(v *Timed) *Timed {
	if v == nil {
		return nil
	}
	return &Timed{endpoint.JSONValue(v.Value), v.At}
}
