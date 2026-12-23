// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package writer writes the values of sinks to the AAS: one PATCH …/$value
// per sink, at most one pending value per sink, unchanged values skipped,
// rate-limited, and held back per sink with backoff after a failure.
package writer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-aascw/aas-core3.2-golang/verification"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// key is a sink of a running plan. Plans are keyed by fingerprint, which,
// unlike the plan ID, no two runners share.
type key struct{ plan, sink string }

type targetValue struct {
	lexical  string
	endpoint string // resolved registry URL at the time of the request
}

type item struct {
	observation *Observation
	targetValue
	previous *item         // earlier attempt to the same target, checked before selection
	accepted bool          // PATCH succeeded, even if its plan stopped meanwhile
	done     chan struct{} // ordered runner waits through retries
	queued   time.Time
	delayed  bool
	planID   string // for logs
	sink     plan.Sink
	span     trace.SpanContext // of the evaluation, the parent of the write's span
}

// Writer writes sink values. Run must be running for writes to happen.
type Writer struct {
	endpoint func(string) string // nil for a fixed repository
	interval time.Duration
	backoff  time.Duration // the first delay after a failure; doubles up to 30s
	log      *slog.Logger
	patch    func(ctx context.Context, sink plan.Sink, p types.IProperty) (string, error)
	// Owns tells whether this replica still owns a plan, by its ID; values
	// of others are held back, even while their plans stop. All if nil.
	Owns func(planID string) bool
	// CheckInitial, when set, reads the current Property on first use
	// after a replica acquires a plan. Never used for device commands.
	CheckInitial bool
	initialValue func(context.Context, string, string) (types.JsonValue, string, error)

	mu        sync.Mutex
	active    *item // selected, including time waiting for a tick and the PATCH
	activeKey key
	inFlight  *item // a PATCH can outlive Forget
	pending   map[key]*item
	order     []key
	live      map[key]bool
	last      map[key]targetValue // last value observed, written or refused
	converted map[key]written     // latest converted result before deduplication, for DataQuality only
	written   map[key]written     // last value written, for the status
	failures  map[key]int         // failed writes since the last success
	held      map[key]time.Time   // no write before this time, after a failure
	failed    map[key]failure     // since the last success, for the status
	refused   map[key]time.Time   // when the server refused the last value
	retry     time.Duration       // after which a refused value is sent again
	recheck   time.Duration       // after which held-back values are checked again
	waiting   bool                // a recheck is due
	wake      chan struct{}
	// elements are the last values written to each element, by submodel
	// and path, for the loop check of plans that write to devices.
	elements map[string]elementWrite
}

type elementWrite struct {
	planID, lexical string
	valueType       types.DataTypeDefXSD
}

type written struct {
	observation *Observation
	value       string
	at          time.Time
}

type failure struct {
	observation *Observation
	err         error
	since       time.Time
}

// New creates a writer that sends at most maxPerSecond writes per second.
func New(aas aasclient.Submodels, maxPerSecond float64, log *slog.Logger) *Writer {
	w := &Writer{
		interval: time.Duration(float64(time.Second) / maxPerSecond),
		backoff:  time.Second,
		log:      log,
		pending:  map[key]*item{},
		live:     map[key]bool{},
		last:     map[key]targetValue{},
		written:  map[key]written{},
		failures: map[key]int{},
		held:     map[key]time.Time{},
		failed:   map[key]failure{},
		refused:  map[key]time.Time{},
		retry:    30 * time.Second,
		recheck:  time.Second,
		wake:     make(chan struct{}, 1),
		elements: map[string]elementWrite{},
	}
	if registry, ok := aas.(*aasclient.Registries); ok {
		w.endpoint = registry.Endpoint
		w.initialValue = registry.ValueAt
		w.patch = func(ctx context.Context, sink plan.Sink, p types.IProperty) (string, error) {
			return registry.PatchAt(ctx, sink.Submodel, sink.Path, p)
		}
	} else {
		w.initialValue = func(ctx context.Context, id, path string) (types.JsonValue, string, error) {
			v, err := aas.Value(ctx, id, path)
			return v, "", err
		}
		w.patch = func(ctx context.Context, sink plan.Sink, p types.IProperty) (string, error) {
			return "", aas.Patch(ctx, sink.Submodel, sink.Path, p)
		}
	}
	return w
}

// Write queues the values of the plan's sinks, keyed by SinkId, replacing
// values still pending for them. If a value does not fit its sink, it queues
// none and returns an error, so an evaluation is written whole or not at all.
// With ctx done, as for a stopping plan, it queues nothing.
func (w *Writer) Write(ctx context.Context, p *plan.Plan, values map[string]any) error {
	span := trace.SpanContextFromContext(ctx)
	items := make([]*item, 0, min(len(values), len(p.Sinks)))
	var errs []error
	for _, sink := range p.Sinks {
		value, ok := values[sink.ID]
		if !ok {
			continue
		}
		lexical, err := Lexical(value, sink.ValueType)
		if err != nil {
			errs = append(errs, fmt.Errorf("sink %s: %w", sink.ID, err))
			continue
		}
		it := &item{observation: observations(ctx)[sink.ID], planID: p.ID, sink: sink, span: span}
		it.lexical = lexical
		if w.endpoint != nil {
			it.endpoint = w.endpoint(sink.Submodel)
		}
		items = append(items, it)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if w.CheckInitial {
		w.initialize(ctx, p, items)
	}
	w.mu.Lock()
	// Under the lock: a plan is cancelled before it is forgotten, so nothing
	// it writes after Forget stays queued.
	if err := ctx.Err(); err != nil {
		w.mu.Unlock()
		return err
	}
	for _, it := range items {
		k := key{p.Fingerprint, it.sink.ID}
		if it.sink.Entry != "" {
			if w.converted == nil {
				w.converted = map[key]written{}
			}
			w.converted[k] = written{observation: it.observation, value: it.lexical}
		}
		prev, pending := w.pending[k]
		// A refused value goes again after retry, in case the server's
		// access rules or model changed meanwhile.
		at, refused := w.refused[k]
		if last, ok := w.last[k]; ok && !pending && last == it.targetValue &&
			(refused && time.Since(at) < w.retry || !refused && w.current(it)) {
			unchanged.Add(ctx, 1)
			continue
		}
		it.queued = time.Now()
		switch {
		case !pending:
			w.order = append(w.order, k)
		case prev.lexical == it.lexical:
			unchanged.Add(ctx, 1)
			continue
		default:
			replaced.Add(ctx, 1)
		}
		// A repeated poll may have arrived while its PATCH was pending
		// or on the wire. Keep the dependency through latest replacements.
		if w.active != nil && w.activeKey == k && !sharedTarget(p, it.sink) {
			it.previous = w.active
		} else if pending {
			it.previous = prev.previous
		}
		if p.QueueCapacity > 0 {
			it.done = make(chan struct{})
		}
		w.live[k] = true
		w.pending[k] = it
	}
	w.mu.Unlock()
	w.signal()
	// One runner per plan. Its next evaluation cannot replace this one.
	if p.QueueCapacity > 0 {
		for _, it := range items {
			if it.done != nil {
				select {
				case <-it.done:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
	}
	return nil
}

func sharedTarget(p *plan.Plan, sink plan.Sink) bool {
	for _, other := range p.Sinks {
		if other.ID != sink.ID && other.Submodel == sink.Submodel && other.Path == sink.Path {
			return true
		}
	}
	return false
}

// A descriptor can move even while a request to its old URL is in flight.
func (w *Writer) current(it *item) bool {
	return w.endpoint == nil || it.endpoint != "" && it.endpoint == w.endpoint(it.sink.Submodel)
}

type initialDeadlineKey struct{}

const initialTimeout = 2 * time.Second

// WithInitialDeadline shares the initial read budget across direct pairs
// written separately by one evaluation. It never limits the PATCH itself.
func WithInitialDeadline(ctx context.Context) context.Context {
	return context.WithValue(ctx, initialDeadlineKey{}, time.Now().Add(initialTimeout))
}

// initialize runs in the plan's single evaluator. Wait for the repository
// outside the writer lock so unrelated mappings continue to drain. Share
// one deadline across the first values of a multi-output evaluation.
func (w *Writer) initialize(ctx context.Context, p *plan.Plan, items []*item) {
	var read context.Context
	for _, it := range items {
		k := key{p.Fingerprint, it.sink.ID}
		w.mu.Lock()
		live := w.live[k]
		old := w.inFlight
		w.mu.Unlock()
		// An older plan may still change this target after the GET.
		// Queue the new value behind its PATCH even if a read would match.
		// Different sink IDs may change the same Property in this evaluation.
		if live || sharedTarget(p, it.sink) {
			continue
		}
		if old != nil && old.sink.Submodel == it.sink.Submodel && old.sink.Path == it.sink.Path {
			it.previous = old
			continue
		}
		if ctx.Err() != nil || w.Owns != nil && !w.Owns(p.ID) {
			return
		}
		if read == nil {
			var cancel context.CancelFunc
			deadline, ok := ctx.Value(initialDeadlineKey{}).(time.Time)
			if !ok {
				deadline = time.Now().Add(initialTimeout)
			}
			read, cancel = context.WithDeadline(ctx, deadline)
			defer cancel()
		}
		if read.Err() != nil {
			return
		}
		value, endpoint, err := w.initialValue(read, it.sink.Submodel, it.sink.Path)
		it.endpoint = endpoint
		if read.Err() != nil {
			return
		}
		// Unknown or different targets use the normal PATCH and retry path.
		if err != nil || !matches(value, it.lexical, it.sink.ValueType) {
			continue
		}
		w.mu.Lock()
		if !w.live[k] && w.current(it) && read.Err() == nil && (w.Owns == nil || w.Owns(p.ID)) {
			// Suppress the unchanged value without recording a successful PATCH.
			w.live[k] = true
			w.last[k] = it.targetValue
		}
		w.mu.Unlock()
	}
}

// Backlog counts outstanding AAS values and gives the age of the oldest.
func (w *Writer) Backlog() (int64, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := int64(len(w.pending))
	var oldest time.Time
	if w.active != nil {
		n++
		oldest = w.active.queued
	}
	for _, it := range w.pending {
		if oldest.IsZero() || it.queued.Before(oldest) {
			oldest = it.queued
		}
	}
	if n == 0 {
		return 0, 0
	}
	return n, time.Since(oldest)
}

// Forget drops what the writer holds for a stopped plan.
func (w *Writer) Forget(p *plan.Plan) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.activeKey.plan == p.Fingerprint {
		w.active = nil
	}
	for k := range w.live {
		if k.plan == p.Fingerprint {
			delete(w.live, k)
			delete(w.pending, k)
			delete(w.last, k)
			delete(w.written, k)
			delete(w.converted, k)
			delete(w.failures, k)
			delete(w.held, k)
			delete(w.failed, k)
			delete(w.refused, k)
		}
	}
	// The elements it wrote stay until Retain: a plan that restarts has not
	// written yet, and its last values still loop back.
}

// Retain drops the elements written by plans that stopped, unless one of
// the running plans writes to them.
func (w *Writer) Retain(running []plan.Plan) {
	keep := map[string]bool{}
	for _, p := range running {
		for _, sink := range p.Sinks {
			if sink.Device == nil {
				keep[sink.Submodel+"\x00"+sink.Path] = true
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for e := range w.elements {
		if !keep[e] {
			delete(w.elements, e)
		}
	}
}

// WroteTo tells whether the value is the one this writer last wrote to the
// element, and by which plan.
func (w *Writer) WroteTo(submodel, path string, value any) (planID string, ok bool) {
	w.mu.Lock()
	e, found := w.elements[submodel+"\x00"+path]
	w.mu.Unlock()
	if !found {
		return "", false
	}
	return e.planID, matches(value, e.lexical, e.valueType)
}

func matches(value any, want string, valueType types.DataTypeDefXSD) bool {
	// AAS servers give some values as text, such as xs:decimal.
	if s, ok := value.(string); ok {
		return s == want
	}
	lexical, err := Lexical(value, valueType)
	return err == nil && lexical == want
}

// Failure gives the first sink of the plan whose last write failed, why,
// and since when its writes fail; an empty sink if none does.
func (w *Writer) Failure(p *plan.Plan) (sink string, since time.Time, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range p.Sinks {
		if f, ok := w.failed[key{p.Fingerprint, s.ID}]; ok {
			return s.ID, f.since, f.err
		}
	}
	return "", time.Time{}, nil
}

// Written gives the last value written to the plan's sink and when, if any.
func (w *Writer) Written(p *plan.Plan, sink string) (string, time.Time, bool) {
	d := w.Delivery(p, sink)
	return d.Value, d.WrittenAt, !d.WrittenAt.IsZero()
}

func (w *Writer) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run writes until the context ends.
func (w *Writer) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		}
		for {
			k, it := w.next()
			if it == nil {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			default:
				if !it.delayed {
					delayed.Add(ctx, 1)
					it.delayed = true
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
			// Forget can withdraw a selected write while it waits for a tick.
			w.mu.Lock()
			active := w.active == it
			// A suspended replica can resume here after its lease expired.
			if active && w.Owns != nil && !w.Owns(it.planID) {
				w.active = nil
				active = false
				if w.pending[k] == nil {
					w.pending[k] = it
					w.order = append(w.order, k)
				}
			}
			if active {
				w.inFlight = it
			}
			w.mu.Unlock()
			if active {
				w.send(ctx, k, it)
			}
		}
	}
}

// next takes the first pending value whose sink is not held back.
func (w *Writer) next() (key, *item) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	var found key
	var next *item
	skipped := false
	kept := w.order[:0]
	for _, k := range w.order {
		it, ok := w.pending[k]
		switch {
		case !ok: // forgotten
		case it.previous != nil && it.previous.accepted && it.previous.lexical == it.lexical && it.previous.sink.ValueType == it.sink.ValueType && w.current(it.previous):
			// Only the single writer selects work, after the earlier
			// attempt settled. A failed attempt can never suppress a retry.
			delete(w.pending, k)
			w.last[k] = it.previous.targetValue
			unchanged.Add(context.Background(), 1)
			if it.done != nil {
				close(it.done)
			}
		case next == nil && !now.Before(w.held[k]) && w.Owns != nil && !w.Owns(it.planID):
			// Another replica owns it now. Kept in case it comes back
			// before the plan stops, which forgets it.
			skipped = true
			kept = append(kept, k)
		case next == nil && !now.Before(w.held[k]):
			found, next = k, it
			it.previous = nil
			w.activeKey, w.active = k, it
			delete(w.pending, k)
			// Until the write returns, the AAS may hold either value, so
			// any new value is queued, even one equal to the last written.
			delete(w.last, k)
		default:
			kept = append(kept, k)
		}
	}
	w.order = kept
	if skipped && next == nil && !w.waiting {
		w.waiting = true
		time.AfterFunc(w.recheck, func() {
			w.mu.Lock()
			w.waiting = false
			w.mu.Unlock()
			w.signal()
		})
	}
	return found, next
}

var tracer = otel.Tracer("github.com/eclipse-basyx/basyx-datalink/internal/writer")

var (
	meter        = otel.Meter("github.com/eclipse-basyx/basyx-datalink/internal/writer")
	replaced, _  = meter.Int64Counter("datalink.sink.replaced", metric.WithDescription("Changed pending AAS values replaced before writing"))
	unchanged, _ = meter.Int64Counter("datalink.sink.unchanged", metric.WithDescription("Unchanged AAS values suppressed"))
	delayed, _   = meter.Int64Counter("datalink.writes.delayed", metric.WithDescription("AAS writes that had to wait for a rate limit tick"))
	writes, _    = meter.Int64Counter("datalink.writes",
		metric.WithDescription("Writes to the AAS by result: ok, refused by the AAS, or failed and retried"))
	writeOK      = metric.WithAttributeSet(attribute.NewSet(attribute.String("result", "ok")))
	writeRefused = metric.WithAttributeSet(attribute.NewSet(attribute.String("result", "refused")))
	writeFailed  = metric.WithAttributeSet(attribute.NewSet(attribute.String("result", "failed")))
)

// InitMetrics exposes zero counters before the first overload.
func InitMetrics(ctx context.Context) {
	replaced.Add(ctx, 0)
	unchanged.Add(ctx, 0)
	delayed.Add(ctx, 0)
}

func (w *Writer) send(ctx context.Context, k key, it *item) {
	// A span per attempt, under the evaluation that gave the value. Values
	// are not recorded, as they are not logged above debug level.
	ctx, span := tracer.Start(trace.ContextWithSpanContext(ctx, it.span), "write", trace.WithSpanKind(trace.SpanKindClient))
	if span.IsRecording() {
		span.SetAttributes(attribute.String("datalink.plan", it.planID), attribute.String("datalink.sink", it.sink.ID), attribute.String("datalink.target", "aas"),
			attribute.String("datalink.submodel", it.sink.Submodel), attribute.String("datalink.path", it.sink.Path))
	}
	defer span.End()
	p := types.NewProperty(it.sink.ValueType)
	idShort, lexical := it.sink.IDShort, it.lexical
	p.SetIDShort(&idShort)
	p.SetValue(&lexical)
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	endpoint, err := w.patch(callCtx, it.sink, p)
	cancel()
	switch {
	case err == nil:
		writes.Add(ctx, 1, writeOK)
	case permanent(err):
		writes.Add(ctx, 1, writeRefused)
		span.SetStatus(codes.Error, "refused: "+err.Error())
	default:
		writes.Add(ctx, 1, writeFailed)
		span.SetStatus(codes.Error, err.Error())
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	w.inFlight = nil
	it.endpoint = endpoint
	if err == nil {
		it.accepted = true
		// Also for a plan forgotten meanwhile: the value is in the AAS. Retain
		// drops it if no running plan writes the element.
		w.elements[it.sink.Submodel+"\x00"+it.sink.Path] = elementWrite{it.planID, it.lexical, it.sink.ValueType}
	}
	if w.active != it {
		return
	}
	w.active = nil
	if it.done != nil && (err == nil || permanent(err)) {
		close(it.done)
	}
	if err == nil {
		w.last[k] = it.targetValue
		w.written[k] = written{value: it.lexical, at: time.Now(), observation: it.observation}
		delete(w.failures, k)
		delete(w.held, k)
		delete(w.failed, k)
		delete(w.refused, k)
		if w.log.Enabled(ctx, slog.LevelDebug) {
			w.log.DebugContext(ctx, "wrote value", "plan", it.planID, "sink", it.sink.ID, "value", it.lexical)
		}
		return
	}
	// Back off per sink, so newer values do not undo it.
	w.failures[k]++
	f, ok := w.failed[k]
	if !ok {
		f.since = time.Now()
	}
	f.err, f.observation = err, it.observation
	w.failed[k] = f
	delay := min(30*time.Second, w.backoff<<min(w.failures[k]-1, 5))
	w.held[k] = time.Now().Add(delay)
	time.AfterFunc(delay, w.signal)
	if permanent(err) {
		// Retrying the same value at once would fail again; a new value is
		// tried, and the same one after retry.
		w.last[k] = it.targetValue
		w.refused[k] = time.Now()
		w.log.Warn("the AAS server refused a value", "plan", it.planID, "sink", it.sink.ID, "path", it.sink.Path, "error", err)
		return
	}
	w.log.Warn("writing a value failed; retrying", "plan", it.planID, "sink", it.sink.ID, "path", it.sink.Path, "in", delay.String(), "error", err)
	delete(w.last, k)
	if _, newer := w.pending[k]; !newer {
		w.pending[k] = it
		w.order = append(w.order, k)
	}
}

// permanent tells whether the error would come again for the same value.
func permanent(err error) bool {
	for _, e := range []error{client.ErrInvalidArgument, client.ErrBadRequest, client.ErrForbidden,
		client.ErrNotFound, client.ErrMethodNotAllowed, client.ErrConflict, client.ErrNotImplementedByServer,
		aasclient.ErrNoEndpoint, aasclient.ErrNotRegistered} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// Lexical gives the value as the lexical form of the value type, and an error
// if the value does not fit it, such as 300 for xs:byte.
func Lexical(value any, valueType types.DataTypeDefXSD) (string, error) {
	lexical, ok := lexicalOf(value, valueType)
	if !ok || !verification.ValueConsistentWithXSDType(lexical, valueType) {
		return "", fmt.Errorf("%v (%T) does not fit the value type", value, value)
	}
	return lexical, nil
}

func lexicalOf(value any, valueType types.DataTypeDefXSD) (string, bool) {
	switch valueType {
	case types.DataTypeDefXSDDouble, types.DataTypeDefXSDFloat:
		if f, ok := value.(float64); ok {
			return strconv.FormatFloat(f, 'g', -1, 64), true
		}
	case types.DataTypeDefXSDDecimal:
		// The client refuses integral values beyond what a float64 holds exactly.
		if f, ok := value.(float64); ok && (f != math.Trunc(f) || math.Abs(f) < 1<<53) {
			return strconv.FormatFloat(f, 'f', -1, 64), true
		}
	case types.DataTypeDefXSDInteger, types.DataTypeDefXSDLong, types.DataTypeDefXSDInt,
		types.DataTypeDefXSDShort, types.DataTypeDefXSDByte, types.DataTypeDefXSDNonNegativeInteger,
		types.DataTypeDefXSDPositiveInteger, types.DataTypeDefXSDUnsignedLong, types.DataTypeDefXSDUnsignedInt,
		types.DataTypeDefXSDUnsignedShort, types.DataTypeDefXSDUnsignedByte, types.DataTypeDefXSDNonPositiveInteger,
		types.DataTypeDefXSDNegativeInteger:
		if f, ok := value.(float64); ok && f == math.Trunc(f) && math.Abs(f) < 1<<53 {
			return strconv.FormatInt(int64(f), 10), true
		}
	case types.DataTypeDefXSDBoolean:
		if b, ok := value.(bool); ok {
			return strconv.FormatBool(b), true
		}
	case types.DataTypeDefXSDString:
		switch v := value.(type) {
		case string:
			return v, true
		case float64:
			if v == math.Trunc(v) && math.Abs(v) < 1e21 {
				return strconv.FormatFloat(v, 'f', -1, 64), true // 1000000, not 1e+06
			}
			return strconv.FormatFloat(v, 'g', -1, 64), true
		case bool:
			return strconv.FormatBool(v), true
		}
	default:
		if s, ok := value.(string); ok {
			return s, true
		}
	}
	return "", false
}
