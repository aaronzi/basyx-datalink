// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dataquality

import (
	"reflect"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-aascw/aas-core3.2-golang/verification"
)

// Result never assigns metadata to a separately read scalar.
type Result struct {
	State          string    `json:"state"`
	ScalarIdentity string    `json:"scalarIdentity"`
	Snapshot       *Snapshot `json:"snapshot,omitempty"`
}

// Read requires a complete entry and an independently addressed target.
// A matching lexical value is necessary for this display, never proof.
func Read(e Entry, target types.ISubmodel, addr Address, now time.Time, uncertainty time.Duration) Result {
	result := Result{State: "unknown", ScalarIdentity: "unknown"}
	p, ok := e.Resolve(target, addr)
	if !ok || p.Value() == nil {
		return result
	}
	s, ok := e.Decode()
	if !ok || s.Target != addr || s.ValueType != stringification.MustDataTypeDefXSDToString(p.ValueType()) || s.PublishedAt.IsZero() || s.PublishedAt.Location() != time.UTC || s.MaxInputSkew < 0 {
		return result
	}
	if s.Written == nil || !s.validHistory() {
		return result
	}
	w := s.Written
	if !verification.ValueConsistentWithXSDType(w.Value, p.ValueType()) || w.WrittenAt.IsZero() || w.WrittenAt.Location() != time.UTC || w.EvaluatedAt.IsZero() || w.WrittenAt.Before(w.EvaluatedAt) || w.WrittenAt.After(s.PublishedAt) {
		return result
	}
	if *p.Value() != w.Value {
		result.State = "inconsistent"
		return result
	}
	result.Snapshot = &s
	// Expire the stored observation, never a later rejected attempt.
	// A source can be blocked for missing time without proving expiry.
	last := w.Observation
	if s.SameValue {
		last = *s.LastUsable
	}
	clockKnown := uncertainty >= 0 && !now.Before(s.PublishedAt)
	if !last.ValidUntil.IsZero() {
		reported := s.Current.Freshness == "stale" && !s.PublishedAt.Before(last.ValidUntil)
		if reported || clockKnown && !now.Add(-uncertainty).Before(last.ValidUntil) {
			result.State = "stale"
			return result
		}
	}
	if s.Reason != "" || s.Pending != nil || s.Active != nil || s.Failed != nil || !s.SameValue {
		return result
	}
	if s.Current.Freshness == "fresh" && clockKnown && now.Add(uncertainty).Before(s.Current.ValidUntil) {
		result.State = "usableSnapshot"
	}
	return result
}

// Check the whole record before trusting even an explicit expiry. A rejected
// attempt may have incomplete inputs, but cannot change the accepted history.
func (s Snapshot) validHistory() bool {
	last := s.LastUsable
	if last == nil || !s.Current.EvaluatedAt.IsZero() && s.Current.EvaluatedAt.Before(last.EvaluatedAt) {
		return false
	}
	if s.Reason == "" {
		if !reflect.DeepEqual(s.Current, *last) {
			return false
		}
	} else if !s.validObservation(s.Current, false) {
		return false
	}
	for _, o := range []*Observation{last, &s.Written.Observation, s.Pending, s.Active, s.Failed} {
		if o != nil && (o.EvaluatedAt.After(last.EvaluatedAt) || !sameLimits(o.Inputs, s.Current.Inputs) || !s.validObservation(*o, true)) {
			return false
		}
	}
	return true
}

func sameLimits(a, b []Input) bool {
	if len(a) != len(b) {
		return false
	}
	for i, in := range a {
		if in.MaxSilence != b[i].MaxSilence || in.MaxSourceAge != b[i].MaxSourceAge {
			return false
		}
	}
	return true
}

// Check the complete contributing set, including the clock used by each limit.
func (s Snapshot) validObservation(o Observation, accepted bool) bool {
	if o.SourceTime.Location() != time.UTC || o.ReceivedAt.Location() != time.UTC || o.ValidUntil.Location() != time.UTC || o.EvaluatedAt.Location() != time.UTC || o.EvaluatedAt.After(s.PublishedAt) {
		return false
	}
	switch o.Freshness {
	case "fresh", "stale", "unknown":
	default:
		return false
	}
	deadline := Deadline(o.Inputs)
	if !o.ValidUntil.IsZero() && !o.ValidUntil.Equal(deadline) {
		return false
	}
	quality, freshness := "Good", "fresh"
	if len(o.Inputs) == 0 {
		quality, freshness = "Unknown", "unknown"
	}
	var received, oldest, newest time.Time
	var missingSource, missingReceipt, ageFailed bool
	for _, in := range o.Inputs {
		if in.SourceTime.Location() != time.UTC || in.ReceivedAt.Location() != time.UTC || in.ServerTime.Location() != time.UTC {
			return false
		}
		if in.MaxSilence < 0 || in.MaxSourceAge < 0 || in.ReceivedAt.After(s.PublishedAt) || !o.EvaluatedAt.IsZero() && in.ReceivedAt.After(o.EvaluatedAt) {
			return false
		}
		if !in.FreshAtReceipt() {
			freshness = "unknown"
			ageFailed = ageFailed || in.MaxSourceAge > 0
		}
		switch in.Quality {
		case "Good":
		case "Unknown":
			if quality == "Good" {
				quality = "Unknown"
			}
		case "Uncertain":
			if quality != "Bad" {
				quality = "Uncertain"
			}
		case "Bad":
			quality = "Bad"
		default:
			return false
		}
		if in.ReceivedAt.IsZero() {
			missingReceipt = true
		} else if received.IsZero() || in.ReceivedAt.Before(received) {
			received = in.ReceivedAt
		}
		if in.SourceTime.IsZero() {
			missingSource = true
			continue
		}
		if oldest.IsZero() || in.SourceTime.Before(oldest) {
			oldest = in.SourceTime
		}
		if in.SourceTime.After(newest) {
			newest = in.SourceTime
		}
	}
	if missingSource {
		oldest = time.Time{}
	}
	if missingReceipt {
		received = time.Time{}
	}
	if !received.Equal(o.ReceivedAt) || !oldest.Equal(o.SourceTime) || quality != o.Quality {
		return false
	}
	if o.Freshness == "fresh" && (freshness != "fresh" || o.ExpiredByDecision(s.PublishedAt)) {
		return false
	}
	// Rejection and acquisition failure can precede a complete input set.
	if !accepted {
		// Missing or future source time can block an input before silence expires.
		if !ageFailed && o.Freshness == "stale" && o.ValidUntil.After(s.PublishedAt) {
			return false
		}
		switch {
		case quality == "Bad" || quality == "Uncertain":
			return s.Reason == "rejectedQuality"
		case o.Freshness == "stale":
			return s.Reason == "stale"
		case s.Reason == "sourceFailure":
			return o.ValidUntil.IsZero()
		case s.Reason == "missingInput":
			return o.Freshness == "unknown" && o.ReceivedAt.IsZero() && o.ValidUntil.IsZero()
		}
	}
	// Waiting and calculation outcomes require the same input clocks as a
	// successful evaluation, even when the previous reading has expired.
	if ageFailed || o.Freshness != freshness || !o.ValidUntil.Equal(deadline) ||
		!deadline.IsZero() && !o.EvaluatedAt.Before(deadline) {
		return false
	}
	switch {
	case s.RequireGood && quality == "Unknown":
		return !accepted && s.Reason == "missingQuality"
	case s.MaxInputSkew > 0 && oldest.IsZero():
		return !accepted && s.Reason == "missingTimestamp"
	case s.MaxInputSkew > 0 && newest.Sub(oldest) > s.MaxInputSkew:
		return !accepted && s.Reason == "inputSkew"
	}
	if accepted {
		return !o.EvaluatedAt.IsZero() && (quality == "Good" || quality == "Unknown")
	}
	switch s.Reason {
	case "waiting", "noResult", "evaluationError", "sequenceBlocked":
		return true
	}
	return false
}
