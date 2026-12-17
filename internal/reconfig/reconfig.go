// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package reconfig keeps the running plans in step with the AAS: a full
// discovery at startup and every resync, and in between a recompile of the
// AIMCs that an event concerns.
package reconfig

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/discovery"
	"github.com/eclipse-basyx/basyx-datalink/internal/events"
	"github.com/eclipse-basyx/basyx-datalink/internal/members"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Loader compiles plans by AIMC ID (the discovery package).
type Loader interface {
	// All lists every AIMC and compiles those that owns tells it to.
	All(ctx context.Context, owns func(id string) bool) (map[string][]plan.Plan, error)
	// One compiles one AIMC; no plans if it is gone or no AIMC.
	One(ctx context.Context, id string) ([]plan.Plan, error)
}

// Loop applies discoveries and events to the supervisor.
type Loop struct {
	Load     Loader
	Members  members.Set // the replicas; this one runs the AIMCs it owns
	Apply    func(ctx context.Context, plans []plan.Plan)
	Resync   time.Duration
	Debounce time.Duration // how long events are collected after the first one
	Log      *slog.Logger
	// Trigger, if set, gets every update event, for the plans that write
	// to devices and read their AAS sources on events.
	Trigger func(submodel, cause string)

	plans   map[string][]plan.Plan // by AIMC ID
	readers map[string][]string    // submodel ID to the AIMCs whose plans read it
	users   map[string][]string    // submodel ID to the AIMCs whose plans use it
	seen    seen
	ready   atomic.Bool
}

// Ready tells whether the first discovery was applied.
func (l *Loop) Ready() bool { return l.ready.Load() }

// seenMax is how many event IDs are remembered to drop duplicates; feeds
// deliver again only what they delivered shortly before.
const seenMax = 10000

var eventLag, _ = otel.Meter("github.com/eclipse-basyx/basyx-datalink/internal/reconfig").Float64Histogram("datalink.event.lag",
	metric.WithUnit("s"), metric.WithDescription("Time from a change in BaSyx Go, by its event's time, until DataLink takes its event"),
	metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300))

// Run discovers the plans, then applies events until ctx is done. Events
// that arrive during a discovery wait in the channel and are applied after
// it, so that nothing between the start of the feed and the discovery is
// missed. A value on lost runs a full discovery.
func (l *Loop) Run(ctx context.Context, in <-chan events.Event, lost <-chan struct{}) {
	started := time.Now()
	l.plans, l.readers, l.users = map[string][]plan.Plan{}, map[string][]string{}, map[string][]string{}
	l.seen = seen{ids: map[string]bool{}}
	retry := min(time.Second, l.Resync)
	full := time.NewTimer(0)
	defer full.Stop()
	flush := time.NewTimer(time.Hour)
	flush.Stop()
	pending := map[string]bool{} // AIMC IDs to recompile
	ready := false               // after the first discovery
	changed := l.Members.Changed()

	for {
		var incoming <-chan events.Event
		if ready {
			incoming = in
		}
		select {
		case <-ctx.Done():
			return
		case <-lost:
			l.Log.Debug("events may be missing; running a full discovery")
			full.Reset(0)
			// Write plans read their sources again, for changes in the gap.
			if l.Trigger != nil {
				l.Trigger("", "lost events")
			}
		case <-changed:
			l.moved(ctx)
			full.Reset(0)
		case <-full.C:
			applied, complete, moved := l.discover(ctx)
			if moved {
				l.moved(ctx)
				full.Reset(0)
				continue
			}
			ready = ready || applied
			l.ready.Store(ready)
			if complete {
				retry = min(time.Second, l.Resync)
				full.Reset(l.Resync)
			} else {
				// After a failure, retry sooner, from 1s doubling up to the resync.
				l.Log.Warn("running plans continue", "retry", retry.String())
				full.Reset(retry)
				retry = min(2*retry, l.Resync)
			}
		case e := <-incoming:
			if l.seen.add(e.ID) {
				continue
			}
			if e.Type == events.SubmodelUpdated && l.Trigger != nil {
				l.Trigger(e.Subject, "event "+e.ID)
			}
			// The feed and Kafka read from a minute before the start, so
			// older events are replays and not lag.
			if e.Time.After(started) {
				// A clock of BaSyx Go ahead of DataLink's would make it
				// negative, and the histogram's sum would go down.
				eventLag.Record(ctx, max(0, time.Since(e.Time).Seconds()))
			}
			owns := l.owns()
			ids := slices.DeleteFunc(l.concerns(e), func(id string) bool { return !owns(id) })
			if len(ids) == 0 {
				continue
			}
			if len(pending) == 0 {
				flush.Reset(l.Debounce)
			}
			for _, id := range ids {
				pending[id] = true
			}
		case <-flush.C:
			ok, moved := l.recompile(ctx, pending)
			clear(pending)
			if moved {
				l.moved(ctx)
			}
			if !ok || moved {
				full.Reset(0) // a full discovery covers them
			}
		}
	}
}

// concerns gives the AIMCs to recompile for an event: the submodel itself if
// it is or was an AIMC, the AIMCs whose plans read it, and on creation or
// deletion the AIMCs whose plans use it. Updates of a submodel that a plan
// uses concern no reader either: they are most often DataLink's own writes,
// and would recompile a plan with an unresolved target on every poll. Such
// a plan is fixed at the resync.
func (l *Loop) concerns(e events.Event) []string {
	var ids []string
	if e.Type == events.SubmodelCreated || e.Type == events.SubmodelDeleted {
		ids = append(ids, l.users[e.Subject]...)
	}
	if e.Type != events.SubmodelUpdated || len(l.users[e.Subject]) == 0 {
		ids = append(ids, l.readers[e.Subject]...)
	}
	if e.SemanticID == aimc.SemanticID || e.SemanticID == aimc.SemanticID10 {
		ids = append(ids, e.Subject)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// discover runs a full discovery. It tells whether it applied plans, and
// whether it read every AIMC. AIMCs whose submodels could not be read keep
// their running plans. If the replicas change meanwhile, it stops and tells
// so, since the owners it compiled for are out of date.
func (l *Loop) discover(ctx context.Context) (applied, complete, moved bool) {
	wctx, stop := l.watch(ctx)
	// A server that pages without end must not stop the resyncs.
	dctx, cancel := context.WithTimeout(wctx, l.Resync)
	plans, err := l.Load.All(dctx, l.owns())
	cancel()
	if stop() {
		return false, false, true
	}
	var partial *discovery.Unreadable
	switch {
	case errors.As(err, &partial):
		for _, id := range partial.AIMCs {
			if running, ok := l.plans[id]; ok {
				plans[id] = running
			}
		}
		l.Log.Warn("the submodels of some AIMCs could not be read; their running plans continue",
			"aimcs", partial.AIMCs, "error", partial.Err)
	case err != nil:
		if ctx.Err() == nil {
			l.Log.Warn("discovery failed", "error", err)
		}
		return false, false, false
	}
	l.plans = plans
	l.apply(ctx)
	return true, partial == nil, false
}

// watch gives a context that a change of the replicas cancels, and a stop
// that tells whether one came.
func (l *Loop) watch(ctx context.Context) (context.Context, func() bool) {
	wctx, cancel := context.WithCancel(ctx)
	stop, stopped := make(chan struct{}), make(chan struct{})
	moved := false
	go func() {
		defer close(stopped)
		select {
		case <-l.Members.Changed():
			moved = true
			cancel()
		case <-stop:
		}
	}()
	return wctx, func() bool {
		close(stop)
		<-stopped
		cancel()
		return moved
	}
}

// moved stops the AIMCs that moved to another replica now, even if the
// discovery that follows fails, so that two replicas do not run them.
func (l *Loop) moved(ctx context.Context) {
	l.Log.Info("the replicas changed; running a full discovery", "replicas", len(l.Members.Live()))
	owns, n := l.owns(), len(l.plans)
	maps.DeleteFunc(l.plans, func(id string, _ []plan.Plan) bool { return !owns(id) })
	if len(l.plans) < n {
		l.apply(ctx)
	}
}

// owns tells whether this replica owns an AIMC, as the replicas are now.
func (l *Loop) owns() func(id string) bool {
	live, self := l.Members.Live(), l.Members.Self()
	return func(id string) bool { return members.Owner(live, id) == self }
}

// recompile compiles the AIMCs again and applies the result. It gives
// false, keeping the running plans, if the repository could not be read,
// and tells whether the replicas changed meanwhile, which stops it.
func (l *Loop) recompile(ctx context.Context, ids map[string]bool) (ok, moved bool) {
	ok = true
	wctx, stop := l.watch(ctx)
	owns := l.owns() // the replicas may have changed since the events
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		if !owns(id) {
			continue
		}
		dctx, cancel := context.WithTimeout(wctx, l.Resync)
		plans, err := l.Load.One(dctx, id)
		cancel()
		if err != nil {
			if wctx.Err() == nil {
				l.Log.Warn("recompiling an AIMC failed", "aimc", id, "error", err)
			}
			ok = false
			break // the full discovery that follows covers the rest
		}
		l.Log.Debug("recompiled an AIMC after an event", "aimc", id, "plans", len(plans))
		if plans == nil {
			delete(l.plans, id)
		} else {
			l.plans[id] = plans
		}
	}
	if stop() {
		return false, true
	}
	l.apply(ctx)
	return ok, false
}

func (l *Loop) apply(ctx context.Context) {
	var all []plan.Plan
	clear(l.readers)
	clear(l.users)
	index := func(m map[string][]string, sms []string, id string) {
		for _, sm := range sms {
			if !slices.Contains(m[sm], id) {
				m[sm] = append(m[sm], id)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(l.plans)) {
		for _, p := range l.plans[id] {
			all = append(all, p)
			index(l.readers, p.Reads, id)
			index(l.users, p.Uses, id)
		}
	}
	l.Apply(ctx, all)
}

// seen remembers the most recent event IDs.
type seen struct {
	ids   map[string]bool
	order []string
}

// add tells whether the ID was seen before, and remembers it.
func (s *seen) add(id string) bool {
	if s.ids[id] {
		return true
	}
	s.ids[id] = true
	s.order = append(s.order, id)
	if len(s.order) > seenMax {
		delete(s.ids, s.order[0])
		s.order = s.order[1:]
	}
	return false
}
