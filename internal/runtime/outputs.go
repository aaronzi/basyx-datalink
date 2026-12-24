// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// Output separates the current decision from historical results and writes.
type Output struct {
	Publication *PublicationStatus `json:"publication,omitempty"`
	writer.Observation
	Dependencies string              `json:"dependencies"`
	Inputs       []string            `json:"inputs,omitempty"`
	Reason       string              `json:"reason,omitempty"`
	LastUsable   *writer.Observation `json:"lastUsable,omitempty"`
	writer.Delivery
	lastQueued        *writer.Observation // a silent calculation cannot replace an ordered step
	invalidations     uint64
	calculationReason string // retained across unchanged device polls
	commandValue      string // canonical result of the last unordered Lua command
}

func (out Output) usesFirst(first []string) bool {
	return slices.ContainsFunc(first, func(id string) bool { return slices.Contains(out.Inputs, id) })
}

func (out Output) dependsOnChange(changes map[string]string) bool {
	return slices.ContainsFunc(out.Inputs, func(input string) bool { _, ok := changes[input]; return ok })
}

func (r *Runner) initOutputs() {
	r.status.Outputs = OutputDependencies(&r.plan)
	for _, sink := range r.plan.Sinks {
		if sink.Entry != "" && sink.Device == nil {
			out := r.status.Outputs[sink.ID]
			out.Publication = &PublicationStatus{State: "pending"}
			r.status.Outputs[sink.ID] = out
			r.publications = append(r.publications, &publication{runner: r, sink: sink})
		}
	}
	r.refreshOutputs(true, nil)
}

// OutputDependencies gives the runner and dry runs the same source sets.
func OutputDependencies(p *plan.Plan) map[string]Output {
	all := make([]string, 0, len(p.Sources))
	for _, src := range p.Sources {
		all = append(all, src.ID)
	}
	var verified map[string][]string
	if p.Script != nil {
		verified = p.Script.Inputs
		for id := range verified {
			if !slices.ContainsFunc(p.Sinks, func(s plan.Sink) bool { return s.ID == id }) {
				// Let Evaluate report the unknown key when its guard opens.
				// Otherwise its inputs could be mistaken for unused sources.
				verified = nil
				break
			}
		}
	}
	outputs := make(map[string]Output, len(p.Sinks))
	for _, sink := range p.Sinks {
		out := Output{Inputs: all, Dependencies: "all"}
		if p.Script == nil {
			out.Inputs, out.Dependencies = []string{sink.ID}, "direct"
		} else if ids := verified[sink.ID]; verified != nil && !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(all, id) }) {
			out.Inputs, out.Dependencies = ids, "verified"
		}
		outputs[sink.ID] = out
	}
	return outputs
}

func (r *Runner) required(source string) bool {
	if r.plan.Script == nil {
		return true
	}
	for _, out := range r.status.Outputs {
		if slices.Contains(out.Inputs, source) {
			return true
		}
	}
	return false
}

func quality(meta endpoint.Metadata) string {
	if meta.OPCUAMetadata != nil {
		switch meta.Severity {
		case "Good", "Uncertain", "Bad":
			return meta.Severity
		}
	}
	return "Unknown"
}

// An unordered output policy can reject the same change that another
// sink still needs. Preserve the remaining targets until Lua can run.
type deferredChange struct {
	cause   string
	targets map[string]bool
}

func missingEvidence(policy plan.OutputPolicy, meta endpoint.Metadata) bool {
	return policy.RequireGood && quality(meta) != "Good" ||
		policy.MaxInputSkew > 0 && (meta.OPCUAMetadata == nil || meta.SourceTimestamp.IsZero())
}

// Register before unlocking so that expiry or rejection during evaluation
// can cancel a newly deferred command. Only Lua can wait for missing inputs.
func (r *Runner) commandTargets(causes map[string]string, missing bool) map[string]bool {
	targets := make(map[string]bool)
	for id, change := range r.deferred {
		if _, replaced := causes[id]; !replaced {
			maps.Copy(targets, change.targets)
			continue
		}
		delete(r.deferred, id)
	}
	if missing && r.plan.Script != nil {
		if r.deferred == nil {
			r.deferred = make(map[string]deferredChange)
		}
		for id, cause := range causes {
			r.deferred[id] = deferredChange{cause, make(map[string]bool)}
		}
	}
	for _, sink := range r.plan.Sinks {
		for _, id := range r.status.Outputs[sink.ID].Inputs {
			if _, changed := causes[id]; !changed {
				continue
			}
			targets[sink.ID] = true
			if change, waiting := r.deferred[id]; waiting {
				if !missingEvidence(sink.Policy, r.status.SourceValues[id].Metadata) {
					change.targets[sink.ID] = true
				} else if r.plan.Ordered {
					delete(r.deferred, id)
				}
			}
		}
	}
	for id, change := range r.deferred {
		if len(change.targets) == 0 {
			delete(r.deferred, id)
		} else {
			causes[id] = change.cause
		}
	}
	return targets
}

// Reject a waiting command even if the next delivery replaces this one
// before evaluation. Cross-input skew is checked on the evaluated snapshot.
func (r *Runner) invalidateCommands(u update) {
	missingTime := u.meta.OPCUAMetadata == nil || u.meta.SourceTimestamp.IsZero()
	failed := u.err != nil || u.value == nil
	if w := r.watches[u.source]; w != nil {
		if maxAge := w.limits.MaxSourceAge; maxAge > 0 {
			failed = failed || missingTime || u.meta.SourceTimestamp.After(u.meta.ReceivedAt) || u.at.Sub(u.meta.SourceTimestamp) >= maxAge
		}
		if silence := w.limits.MaxSilence; silence > 0 && u.at.Sub(u.meta.ReceivedAt) >= silence {
			failed = true
		}
	}
	for _, sink := range r.plan.Sinks {
		if !failed && !missingEvidence(sink.Policy, u.meta) {
			continue
		}
		out := r.status.Outputs[sink.ID]
		if slices.Contains(out.Inputs, u.source) {
			if change, ok := r.deferred[u.source]; ok {
				delete(change.targets, sink.ID)
				if failed || r.plan.Ordered || len(change.targets) == 0 {
					delete(r.deferred, u.source)
				}
			}
			out.invalidations++
			r.status.Outputs[sink.ID] = out
		}
	}
}

// Use the latest attempt for the current decision, never to relabel an
// earlier result. r.mu protects both the source snapshot and its watches.
func (r *Runner) assess(samples map[string]Value, ids []string, sink plan.Sink) (writer.Observation, string) {
	policy := sink.Policy
	o := writer.Observation{Quality: "Good", Freshness: "fresh"}
	if sink.Entry != "" {
		o.Evidence = &dataquality.Observation{}
	}
	var newest time.Time
	missingTime, missingReceipt := false, false
	missing, failed := false, false
	if len(ids) == 0 {
		o.Quality, o.Freshness = "Unknown", "unknown"
	}
	for _, id := range ids {
		v, ok := samples[id]
		m := v.Metadata
		if failure, rejected := r.status.SourceFailures[id]; rejected {
			m = failure.Metadata
			failed = true
		} else if !ok {
			// Existing scripts may supply a default before an unwatched input
			// first arrives. A rejection or expiry is never such a default.
			missing = missing || r.plan.Script == nil || r.watches[id] != nil || policy != (plan.OutputPolicy{})
		}
		if w := r.watches[id]; w != nil && !w.since.IsZero() {
			o.Freshness = "stale"
		} else if (w == nil || !ok) && o.Freshness != "stale" {
			o.Freshness = "unknown"
		}
		q := quality(m)
		if o.Evidence != nil {
			in := dataquality.Input{Quality: q, ReceivedAt: m.ReceivedAt}
			if m.OPCUAMetadata != nil {
				in.SourceTime = m.SourceTimestamp.UTC()
				in.ServerTime = m.ServerTimestamp.UTC()
			}
			if w := r.watches[id]; w != nil {
				in.MaxSilence = w.limits.MaxSilence
				in.MaxSourceAge = w.limits.MaxSourceAge
			}
			// A failure can leave the previous successful sample's watch active.
			if o.Freshness == "fresh" && !in.FreshAtReceipt() {
				o.Freshness = "unknown"
			}
			o.Evidence.Inputs = append(o.Evidence.Inputs, in)
		}
		if q == "Bad" || q == "Uncertain" && o.Quality != "Bad" || q == "Unknown" && o.Quality == "Good" {
			o.Quality = q
		}
		if m.ReceivedAt.IsZero() {
			missingReceipt = true
		} else if o.ReceivedAt.IsZero() || m.ReceivedAt.Before(o.ReceivedAt) {
			o.ReceivedAt = m.ReceivedAt
		}
		if m.OPCUAMetadata == nil || m.SourceTimestamp.IsZero() {
			missingTime = true
			continue
		}
		t := m.SourceTimestamp.UTC()
		if o.SourceTimestamp.IsZero() || t.Before(o.SourceTimestamp) {
			o.SourceTimestamp = t
		}
		if newest.IsZero() || t.After(newest) {
			newest = t
		}
	}
	if missingTime {
		o.SourceTimestamp = time.Time{}
	}
	if missingReceipt {
		o.ReceivedAt = time.Time{}
	}
	if e := o.Evidence; e != nil {
		e.Quality, e.Freshness, e.ReceivedAt, e.SourceTime = o.Quality, o.Freshness, o.ReceivedAt, o.SourceTimestamp
		if !failed && !missing {
			e.ValidUntil = dataquality.Deadline(e.Inputs)
		}
	}
	switch {
	case o.Quality == "Bad" || o.Quality == "Uncertain":
		return o, "rejectedQuality"
	case o.Freshness == "stale":
		return o, "stale"
	case failed:
		return o, "sourceFailure"
	case missing:
		return o, "missingInput"
	case policy.RequireGood && o.Quality != "Good":
		return o, "missingQuality"
	case policy.MaxInputSkew > 0 && o.SourceTimestamp.IsZero():
		return o, "missingTimestamp"
	case policy.MaxInputSkew > 0 && newest.After(o.SourceTimestamp.Add(policy.MaxInputSkew)):
		return o, "inputSkew"
	}
	return o, ""
}

// Publish suppression even if there is no value to evaluate or a PATCH
// blocks the runner. A timer never calls Lua or submits a write.
func (r *Runner) refreshOutputs(evaluating bool, invalid map[string]update) {
	for _, sink := range r.plan.Sinks {
		out := r.status.Outputs[sink.ID]
		// Overflow invalidates only the outputs that depended on the dropped input.
		if invalid != nil && !slices.ContainsFunc(out.Inputs, func(id string) bool { _, ok := invalid[id]; return ok }) {
			continue
		}
		if out.Dependencies == "verified" {
			if _, assigned := r.plan.Script.Inputs[sink.ID]; !assigned {
				out.Observation = writer.Observation{Quality: "Unknown", Freshness: "unknown"}
				out.Reason = "noResult"
				r.status.Outputs[sink.ID] = out
				continue
			}
		}
		out.Observation, out.Reason = r.assess(r.status.SourceValues, out.Inputs, sink)
		if out.Reason == "" {
			if !evaluating {
				out.Reason = out.calculationReason
			}
			if evaluating || out.LastUsable == nil && out.Reason == "" {
				out.Reason = "waiting"
			}
		} else if r.plan.Writes() {
			out.invalidations++
		}
		r.status.Outputs[sink.ID] = out
	}
}

// A decision precedes scalar deduplication. Keep its snapshot even when
// the ordered writer waits through an expiry. Conversion errors roll back
// only the candidate result, leaving the current source diagnostics intact.
func (r *Runner) submit(ctx context.Context, writes map[string]any, only string, first []string, targets map[string]bool) error {
	r.mu.Lock()
	now := time.Now()
	r.expire(now)
	r.sequence++
	batch := make(map[string]*writer.Observation, len(writes))
	previous := make(map[string]*writer.Observation, len(writes))
	blocked := false
	silent := len(first) > 0 && targets == nil
	decide := func(id string) {
		out, ok := r.status.Outputs[id]
		if !ok {
			return
		}
		out.EvaluatedAt, out.Sequence = now.UTC(), r.sequence
		// Record the calculation separately, even while an input policy
		// masks it. An unchanged device poll can clear that policy reason.
		// An input omitted after rejection or expiry says nothing about
		// what the script returns with that input present.
		if !slices.ContainsFunc(out.Inputs, func(id string) bool { return r.stale[id] != nil }) {
			out.calculationReason = ""
			if r.plan.Script != nil && writes[id] == nil {
				out.calculationReason = "noResult"
			}
		} else if targets[id] || out.usesFirst(first) {
			// A new input combination has no decision yet. An equal
			// recovery alone will not evaluate it or issue a command.
			out.calculationReason = "waiting"
		}
		triggered := targets[id]
		if r.plan.Writes() && !r.plan.Ordered && r.plan.Script != nil {
			// A first reading can replace a Lua default without issuing a
			// command. Keep a waiting send only if the result still matches.
			if triggered {
				out.commandValue = writer.Canonical(writes[id])
			} else if writes[id] == nil || writer.Canonical(writes[id]) != out.commandValue {
				out.invalidations++
			}
		}
		switch {
		case out.Reason == "noResult":
			delete(writes, id)
		case out.Reason != "waiting":
			blocked = true
			delete(writes, id)
		case out.calculationReason != "":
			out.Reason = out.calculationReason
		default:
			out.Reason = ""
			obs := out.Observation
			batch[id] = &obs
			previous[id] = out.LastUsable
			out.LastUsable = &obs
			if silent && !out.usesFirst(first) || targets != nil && !r.plan.Ordered && !triggered {
				delete(writes, id)
			}
		}
		r.status.Outputs[id] = out
	}
	if only != "" {
		decide(only)
	} else {
		for id := range r.status.Outputs {
			decide(id)
		}
	}
	if blocked && r.plan.Ordered {
		for id := range writes {
			out := r.status.Outputs[id]
			out.Reason = "sequenceBlocked"
			out.calculationReason = out.Reason
			out.LastUsable = previous[id]
			r.status.Outputs[id] = out
		}
		clear(writes)
	} else if r.plan.Ordered && !silent {
		for id := range writes {
			out := r.status.Outputs[id]
			out.lastQueued = batch[id]
			r.status.Outputs[id] = out
		}
	}
	r.mu.Unlock()
	if len(writes) == 0 {
		return nil
	}
	if silent {
		r.devices.Prime(&r.plan, writes)
		return nil
	}
	err := r.sinks.Write(writer.WithObservations(ctx, batch), &r.plan, writes)
	if err != nil {
		r.mu.Lock()
		for id := range writes {
			out := r.status.Outputs[id]
			if out.Reason == "" {
				out.Reason = "evaluationError"
			}
			out.calculationReason = "evaluationError"
			out.LastUsable = previous[id]
			r.status.Outputs[id] = out
		}
		r.mu.Unlock()
	}
	return err
}

func (r *Runner) evaluationFailed(first []string, waiting bool) {
	reason := "evaluationError"
	if waiting {
		reason = "waiting"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, out := range r.status.Outputs {
		if out.Reason == "noResult" {
			continue // unassigned sink
		}
		out.calculationReason = reason
		if out.Reason == "waiting" {
			out.Reason = out.calculationReason
		}
		// writeCheck already cancelled commands for changes. A first
		// reading may also replace a default, but only for its own outputs.
		if !r.plan.Ordered && out.usesFirst(first) {
			out.invalidations++
		}
		out.EvaluatedAt = time.Now().UTC()
		r.status.Outputs[id] = out
	}
}
