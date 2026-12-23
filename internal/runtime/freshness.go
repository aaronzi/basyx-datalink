// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

var (
	staleSources, _ = meter.Int64UpDownCounter("datalink.sources.stale", metric.WithDescription("Sources past a configured freshness limit"))
	transitions, _  = meter.Int64Counter("datalink.freshness.transitions", metric.WithDescription("Sources becoming stale or recovering"))
	becameStale     = result("stale")
	recovered       = result("recovered")
)

// SourceFreshness describes the first limit reached, independently of read failures.
type SourceFreshness struct {
	Reason string    `json:"reason"`
	Limit  string    `json:"limit"`
	Age    string    `json:"age,omitempty"`
	Since  time.Time `json:"since"`
}

type watch struct {
	limits       plan.Freshness
	generation   uint64     // invalidates pending commands across failures or expiry
	orderedUntil *time.Time // follows equal readings until the value changes
	deadline     time.Time
	reason       string
	limit        time.Duration
	since        time.Time // nonzero while expired
}

func (w *watch) status(now time.Time) SourceFreshness {
	f := SourceFreshness{Reason: w.reason, Limit: w.limit.String(), Since: w.since.UTC()}
	if !w.deadline.IsZero() {
		f.Age = now.Sub(w.deadline.Add(-w.limit)).String()
	}
	return f
}

// All watch and timer operations hold r.mu. One timer per opted-in runner
// can expire inputs even while the runner waits for an ordered PATCH.
func (r *Runner) watchSources() {
	for _, src := range r.plan.Sources {
		if src.Freshness == (plan.Freshness{}) {
			continue
		}
		if r.watches == nil {
			r.watches = make(map[string]*watch)
		}
		w := &watch{limits: src.Freshness}
		r.watches[src.ID] = w
		if limit := src.Freshness.MaxSilence; limit > 0 {
			w.reason, w.limit, w.deadline = "silence", limit, r.status.Since.Add(limit)
		}
	}
	r.schedule()
}

func (r *Runner) stopWatching() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.timer != nil {
		r.timer.Stop()
	}
	for _, w := range r.watches {
		if !w.since.IsZero() {
			staleSources.Add(context.Background(), -1)
		}
	}
}

// Moving the earliest deadline later needs no reset. Its old wakeup
// rechecks the current deadlines, so it cannot expire a newer reading.
func (r *Runner) arm(at time.Time) {
	if at.IsZero() || !r.next.IsZero() && !at.Before(r.next) {
		return
	}
	r.next = at
	if r.timer == nil {
		r.timer = time.AfterFunc(time.Until(at), func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.ctx.Err() == nil {
				r.expire(time.Now())
			}
		})
	} else {
		r.timer.Reset(time.Until(at))
	}
}

func (r *Runner) schedule() {
	var next time.Time
	for _, w := range r.watches {
		if w.since.IsZero() && !w.deadline.IsZero() && (next.IsZero() || w.deadline.Before(next)) {
			next = w.deadline
		}
	}
	r.arm(next)
}

func (r *Runner) expire(now time.Time) {
	if r.next.IsZero() || now.Before(r.next) {
		return
	}
	r.next = time.Time{}
	for id, w := range r.watches {
		if w.since.IsZero() && !w.deadline.IsZero() && !now.Before(w.deadline) {
			_ = r.markStale(id, w, now)
		}
	}
	r.schedule()
	for _, sink := range r.plan.Sinks {
		out := r.status.Outputs[sink.ID]
		if o, reason := r.assess(r.status.SourceValues, out.Inputs, sink.Policy); o.Freshness == "stale" {
			out.Observation, out.Reason = o, reason
			r.status.Outputs[sink.ID] = out
		}
	}
}

func (r *Runner) markStale(id string, w *watch, now time.Time) error {
	if w.since.IsZero() {
		w.since = now
		staleSources.Add(r.ctx, 1)
		transitions.Add(r.ctx, 1, becameStale)
	}
	err := fmt.Errorf("%s (limit %s)", w.reason, w.limit)
	r.stale[id] = err
	delete(r.deferred, id)
	if r.status.State == "running" || r.status.State == "starting" {
		r.setState("degraded", id, err.Error())
	}
	return err
}

// observe checks the sample before change detection, including its wait
// in the queue. Source time is compared once, then elapsed time is local.
func (r *Runner) observe(u update, now time.Time) error {
	w := r.watches[u.source]
	if w == nil || u.err != nil || u.value == nil {
		return u.err
	}
	received := u.meta.ReceivedAt
	if received.IsZero() || received.After(u.at) {
		received = u.at
	}
	// A late timer must not let a new observation revive an old command.
	if !w.deadline.IsZero() && w.since.IsZero() && !received.Before(w.deadline) {
		_ = r.markStale(u.source, w, now)
	}
	w.deadline = time.Time{}
	if limit := w.limits.MaxSourceAge; limit > 0 {
		w.reason, w.limit = "sourceAge", limit
		if u.meta.OPCUAMetadata == nil || u.meta.SourceTimestamp.IsZero() {
			w.reason = "missingTimestamp"
			return r.markStale(u.source, w, now)
		}
		age := received.Sub(u.meta.SourceTimestamp.UTC())
		if age < 0 {
			w.reason = "futureTimestamp"
			return r.markStale(u.source, w, now)
		}
		w.deadline = received.Add(limit - age)
	}
	if limit := w.limits.MaxSilence; limit > 0 {
		if at := received.Add(limit); w.deadline.IsZero() || at.Before(w.deadline) {
			w.reason, w.limit, w.deadline = "silence", limit, at
		}
	}
	if !now.Before(w.deadline) {
		return r.markStale(u.source, w, now)
	}
	if !w.since.IsZero() {
		w.since = time.Time{}
		w.generation++
		staleSources.Add(r.ctx, -1)
		transitions.Add(r.ctx, 1, recovered)
	}
	r.arm(w.deadline)
	return nil
}

type commandInput struct {
	watch      *watch
	generation uint64
	until      *time.Time
}

func (in commandInput) valid(now time.Time) bool {
	return in.watch.generation == in.generation && in.watch.since.IsZero() && now.Before(*in.until)
}

// A command can wait across several observations. Equal values renew
// the deadline, but a recovery cannot revive an earlier command.
// Capture generations under r.mu with the values, before running Lua.
func (r *Runner) writeCheck(values map[string]any, changes map[string]string) func(string) bool {
	generations := make(map[string]uint64, len(r.status.Outputs))
	for id, out := range r.status.Outputs {
		// A changed input supersedes its unordered command even if Lua
		// returns no replacement or that input has no freshness limits.
		if !r.plan.Ordered && out.dependsOnChange(changes) {
			out.invalidations++
			r.status.Outputs[id] = out
		}
		generations[id] = out.invalidations
	}
	inputs := make(map[string]commandInput)
	for id, w := range r.watches {
		if _, ok := values[id]; !ok || !r.required(id) {
			continue
		}
		until := &w.deadline
		if r.plan.Ordered {
			if w.orderedUntil == nil {
				w.orderedUntil = new(w.deadline)
			}
			until = w.orderedUntil
		}
		inputs[id] = commandInput{w, w.generation, until}
	}
	return func(sink string) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		now := time.Now()
		// An ordered sequence is one command, including unchanged triggers.
		if !r.plan.Ordered {
			out := r.status.Outputs[sink]
			if out.invalidations != generations[sink] {
				return false
			}
			for _, id := range out.Inputs {
				if in, watched := inputs[id]; watched && !in.valid(now) {
					return false
				}
			}
			return true
		}
		for id, version := range generations {
			if version != r.status.Outputs[id].invalidations {
				return false
			}
		}
		for _, in := range inputs {
			if !in.valid(now) {
				return false
			}
		}
		return true
	}
}
