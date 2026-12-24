// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// PublicationStatus reports companion health independently of the scalar.
type PublicationStatus struct {
	State       string    `json:"state"`
	LastSuccess time.Time `json:"lastSuccess,omitzero"`
}

// Only the serial publisher touches this state. No queue of past readings.
type publication struct {
	runner                *Runner
	sink                  plan.Sink
	last                  dq.Snapshot
	retry, check, waiting time.Time
	backoff               time.Duration
}

func (p *publication) status(state string, written bool) {
	r := p.runner
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.status.Outputs[p.sink.ID]
	st := *out.Publication
	st.State = state
	if written {
		st.LastSuccess = time.Now().UTC()
	}
	out.Publication = &st
	r.status.Outputs[p.sink.ID] = out
}

func evidence(o *writer.Observation) *dq.Observation {
	if o == nil || o.Evidence == nil {
		return nil
	}
	e := *o.Evidence
	e.EvaluatedAt = o.EvaluatedAt
	return &e
}

func (p *publication) snapshot() dq.Snapshot {
	r, s := p.runner, p.sink
	// Only AAS sinks participate. Writer.Write never takes the runner lock.
	r.mu.Lock()
	r.expire(time.Now())
	out := r.status.Outputs[s.ID]
	failed := out.Reason == "stale" && slices.ContainsFunc(out.Inputs, func(id string) bool {
		_, ok := r.status.SourceFailures[id]
		return ok
	})
	d := r.sinks.Delivery(&r.plan, s.ID)
	r.mu.Unlock()
	snap := dq.Snapshot{
		PublishedAt: time.Now().UTC(),
		Target:      dq.Address{Submodel: s.Submodel, Path: s.Path},
		ValueType:   stringification.MustDataTypeDefXSDToString(s.ValueType),
		RequireGood: s.Policy.RequireGood, MaxInputSkew: s.Policy.MaxInputSkew,
		Reason: out.Reason, LastUsable: evidence(out.LastUsable),
		Pending: evidence(d.Pending), Active: evidence(d.Active), Failed: evidence(d.Failed),
	}
	if o := evidence(&out.Observation); o != nil {
		// A failed attempt can wait in the queue while the watch still
		// tracks the previous successful sample.
		if o.Freshness == "fresh" && o.ValidUntil.IsZero() && o.ExpiredByDecision(snap.PublishedAt) {
			o.Freshness = "unknown"
		}
		if o.Freshness == "stale" && !o.SupportsStale(snap.PublishedAt) {
			o.Freshness = "unknown"
			if snap.Reason == "stale" {
				snap.Reason = "missingInput"
				if failed {
					snap.Reason = "sourceFailure"
				}
			}
		}
		snap.Current = *o
	} else {
		snap.Current = dq.Observation{Quality: "Unknown", Freshness: "unknown"}
	}
	if written := evidence(d.Written); written != nil {
		snap.Written = &dq.Success{Observation: *written, Value: d.Value, WrittenAt: d.WrittenAt.UTC()}
		snap.SameValue = d.Matching != nil && d.Matching == out.LastUsable
	}
	return snap
}

// A native numeric Property can come back as 1000000 after PUT of 1e+06.
// Accept exact numeric equivalence only for idle checks. Never change the
// lexical value or evidence used by the writer or consumer.
func storedSnapshot(stored, last dq.Snapshot) bool {
	if a, b := stored.Written, last.Written; a != nil && b != nil && a.Value != b.Value {
		switch last.ValueType {
		case "xs:double", "xs:float", "xs:decimal":
			if len(a.Value) > 400 || len(b.Value) > 400 {
				return false
			}
			x, ok := new(big.Rat).SetString(a.Value)
			y, valid := new(big.Rat).SetString(b.Value)
			if !ok || !valid || x.Cmp(y) != 0 {
				return false
			}
			copyOfA := *a
			copyOfA.Value = b.Value
			stored.Written = &copyOfA
		}
	}
	return reflect.DeepEqual(stored, last)
}

// Re-evaluating the same inputs alone does not warrant a publication.
func unchanged(a, b dq.Snapshot) bool {
	a.PublishedAt, b.PublishedAt = time.Time{}, time.Time{}
	a.Current.EvaluatedAt, b.Current.EvaluatedAt = time.Time{}, time.Time{}
	if a.LastUsable != nil && b.LastUsable != nil {
		x, y := *a.LastUsable, *b.LastUsable
		x.EvaluatedAt, y.EvaluatedAt = time.Time{}, time.Time{}
		a.LastUsable, b.LastUsable = &x, &y
	}
	return reflect.DeepEqual(a, b)
}

func (p *publication) settling(snap dq.Snapshot, now time.Time) bool {
	if snap.Reason != "waiting" {
		p.waiting = time.Time{}
		return false
	}
	if p.waiting.IsZero() {
		p.waiting = now
	}
	return now.Sub(p.waiting) < 200*time.Millisecond
}

func (p *publication) due(now time.Time) bool {
	if p.runner.ctx.Err() != nil || now.Before(p.retry) {
		return false
	}
	snap := p.snapshot()
	if p.settling(snap, now) {
		return false
	}
	if !p.retry.IsZero() || !now.Before(p.check) {
		return true
	}
	if unchanged(p.last, snap) {
		return false
	}
	// A new equal reading can wait until halfway to the published deadline.
	// Never delay failures, recovery, changed values or tighter deadlines.
	a, b := p.last, snap
	if a.SameValue && b.SameValue && a.Reason == "" && b.Reason == "" &&
		a.Failed == nil && a.Active == nil && a.Pending == nil && b.Failed == nil && b.Active == nil && b.Pending == nil &&
		a.Current.Quality == b.Current.Quality && a.Current.Freshness == b.Current.Freshness &&
		!b.Current.ValidUntil.Before(a.Current.ValidUntil) && reflect.DeepEqual(a.Written, b.Written) {
		until := a.Current.ValidUntil
		return !until.IsZero() && !now.Before(a.PublishedAt.Add(until.Sub(a.PublishedAt)/2))
	}
	return true
}

type publicationRepository interface {
	Get(context.Context, string, bool) (types.ISubmodel, error)
	Replace(context.Context, string, string, types.ISubmodelElement) error
}

// Publish samples the current runners in round-robin order. No I/O holds
// the supervisor or runner mutex. Apply cancels a retired runner's requests.
func (s *Supervisor) Publish(ctx context.Context, repo publicationRepository, id string, owns func(string) bool) {
	var next int
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		s.mu.Lock()
		entries := s.publications
		s.mu.Unlock()
		for range entries {
			p := entries[next%len(entries)]
			next = (next + 1) % len(entries)
			if p.due(time.Now()) && owns(p.runner.plan.ID) {
				p.send(repo, id, owns)
				break
			}
		}
	}
}

func (p *publication) send(repo publicationRepository, id string, owns func(string) bool) {
	ctx, cancel := context.WithTimeout(p.runner.ctx, 2*time.Second)
	defer cancel()
	p.status("pending", false)
	state, written := p.publish(ctx, repo, id, owns)
	if p.runner.ctx.Err() != nil {
		return
	}
	now := time.Now()
	if state == "pending" {
		p.check = time.Time{}
		return
	}
	if state == "available" {
		p.backoff, p.retry = 0, time.Time{}
		p.check = now.Add(30 * time.Second)
	} else {
		p.backoff = min(30*time.Second, max(time.Second, 2*p.backoff))
		p.retry = now.Add(p.backoff)
	}
	p.status(state, written)
}

func (p *publication) publish(ctx context.Context, repo publicationRepository, id string, owns func(string) bool) (string, bool) {
	sm, err := repo.Get(ctx, id, false)
	if err != nil {
		return "unavailable", false
	}
	entries, ok := dq.Entries(sm, id)
	e, found := entries[p.sink.Entry]
	if !ok || !found {
		return "invalid", false
	}
	target, err := repo.Get(ctx, p.sink.Submodel, false)
	if err != nil {
		return "unavailable", false
	}
	snap := p.snapshot()
	if p.settling(snap, time.Now()) {
		return "pending", false
	}
	prop, ok := e.Resolve(target, snap.Target)
	if !ok || prop.ValueType() != p.sink.ValueType {
		return "invalid", false
	}
	// An omitted value may be an access-filtered view of the Property.
	if snap.Written != nil && prop.Value() == nil {
		return "unavailable", false
	}
	if len(e.Snapshot.Value()) != 0 {
		stored, valid := e.Decode()
		if !valid || stored.Target != snap.Target || stored.ValueType != snap.ValueType {
			return "invalid", false
		}
		if storedSnapshot(stored, p.last) && unchanged(p.last, snap) {
			return "available", false
		}
	}
	value, ok := snap.Element()
	if !ok || !e.FitsReplacement(sm, value) {
		return "invalid", false
	}
	if ctx.Err() != nil || !owns(p.runner.plan.ID) {
		return "unavailable", false
	}
	if err := repo.Replace(ctx, id, p.sink.Entry+".Snapshot", value); err != nil {
		return "failed", false
	}
	p.last = snap
	return "available", true
}

func (s *Supervisor) indexPublications() {
	var entries []*publication
	for _, r := range s.runners {
		entries = append(entries, r.publications...)
	}
	slices.SortFunc(entries, func(a, b *publication) int { return strings.Compare(a.sink.Entry, b.sink.Entry) })
	s.publications = entries
}
