// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package runtime runs plans: one runner per plan that reads its sources,
// evaluates the mapping whenever a value arrives, and hands the results to
// the writer; and a supervisor that starts and stops runners by fingerprint.
package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Sources reads the sources of plans (the endpoint pool).
type Sources interface {
	Read(ctx context.Context, src plan.Source) (any, error)
	Subscribe(ctx context.Context, src plan.Source, deliver func(any, error)) (func(), error)
}

// Sinks writes the results of plans (the writer).
type Sinks interface {
	// Write queues the values, keyed by SinkId, all or none of them.
	Write(p *plan.Plan, values map[string]any) error
	Forget(p *plan.Plan)
}

// subscribeRetry is the first delay before a failed subscription is tried
// again; it doubles up to a maximum of 30 seconds.
var subscribeRetry = time.Second

type update struct {
	source string
	value  any
	err    error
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
}

// Start starts a runner for the plan.
func Start(parent context.Context, p plan.Plan, sources Sources, sinks Sinks, log *slog.Logger) *Runner {
	ctx, cancel := context.WithCancel(parent)
	r := &Runner{
		plan: p, sources: sources, sinks: sinks,
		log:    log.With("plan", p.ID),
		cancel: cancel,
		done:   make(chan struct{}),
		latest: map[string]update{},
		wake:   make(chan struct{}, 1),
	}
	go r.run(ctx)
	return r
}

// Stop stops the runner and waits for it.
func (r *Runner) Stop() {
	r.cancel()
	<-r.done
	r.sinks.Forget(&r.plan)
}

// send keeps the newest update per source and wakes the runner.
func (r *Runner) send(u update) {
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
	}
	for {
		select {
		case <-ctx.Done():
			r.log.Info("plan stopped")
			return
		case <-r.wake:
		}
		// Values that arrived meanwhile fold into one evaluation.
		r.mu.Lock()
		batch := r.latest
		r.latest = map[string]update{}
		r.mu.Unlock()
		for _, u := range batch {
			apply(u, values, stale)
		}
		if len(stale) > 0 {
			for id, err := range stale {
				setState("degraded", "source", id, "error", err)
				break
			}
			continue
		}
		if len(values) < len(r.plan.Sources) {
			continue
		}
		if err := r.evaluate(ctx, values); err != nil {
			setState("failing", "error", err)
			continue
		}
		setState("running")
	}
}

func apply(u update, values map[string]any, stale map[string]error) {
	if u.err != nil {
		stale[u.source] = u.err
		return
	}
	delete(stale, u.source)
	values[u.source] = u.value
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
	// Plans start together; a random offset keeps their polls of one server
	// from arriving in the same instant, until the shared scheduler exists.
	select {
	case <-ctx.Done():
		return
	case <-time.After(rand.N(min(src.Interval, time.Second))):
	}
	ticker := time.NewTicker(src.Interval)
	defer ticker.Stop()
	for {
		v, err := r.sources.Read(ctx, src)
		if ctx.Err() != nil {
			return
		}
		r.send(update{source: src.ID, value: v, err: err})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// evaluate runs the mapping on the current values and queues the results.
func (r *Runner) evaluate(ctx context.Context, values map[string]any) error {
	results := values
	if r.plan.Script != nil {
		var err error
		if results, err = r.plan.Script.Run(ctx, maps.Clone(values)); err != nil {
			return err
		}
		for id := range results {
			if !r.hasSink(id) {
				return fmt.Errorf("aimc_main returned %q, which is no SinkId", id)
			}
		}
	}
	// A sink without a result is not written in this evaluation.
	writes := map[string]any{}
	for _, sink := range r.plan.Sinks {
		if v, ok := results[sink.ID]; ok {
			writes[sink.ID] = v
		}
	}
	return r.sinks.Write(&r.plan, writes)
}

func (r *Runner) hasSink(id string) bool {
	for _, s := range r.plan.Sinks {
		if s.ID == id {
			return true
		}
	}
	return false
}

// Supervisor keeps one runner per valid plan.
type Supervisor struct {
	sources Sources
	sinks   Sinks
	log     *slog.Logger
	runners map[string]*Runner // by fingerprint
	invalid map[string]bool    // fingerprints of invalid plans already reported
}

// NewSupervisor creates a supervisor.
func NewSupervisor(sources Sources, sinks Sinks, log *slog.Logger) *Supervisor {
	return &Supervisor{sources: sources, sinks: sinks, log: log, runners: map[string]*Runner{}, invalid: map[string]bool{}}
}

// Apply makes the running plans the valid ones of plans: plans with an
// unchanged fingerprint keep running, others start or stop.
func (s *Supervisor) Apply(ctx context.Context, plans []plan.Plan) {
	want := map[string]plan.Plan{}
	invalid := map[string]bool{}
	for _, p := range plans {
		if len(p.Findings) > 0 {
			if !s.invalid[p.Fingerprint] {
				s.log.Warn("plan is invalid and does not run", "plan", p.ID, "findings", p.Findings)
			}
			invalid[p.Fingerprint] = true
			continue
		}
		want[p.Fingerprint] = p
	}
	s.invalid = invalid
	for fp, r := range s.runners {
		if _, ok := want[fp]; !ok {
			r.Stop()
			delete(s.runners, fp)
		}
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
