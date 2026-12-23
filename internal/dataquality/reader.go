// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dataquality

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-aascw/aas-core3.2-golang/verification"
)

// MaxBytes bounds one UTF-8 snapshot before JSON string escaping.
const MaxBytes = 65536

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
	if !ok || p.Value() == nil || len(e.Snapshot) > MaxBytes {
		return result
	}
	var s Snapshot
	if !decode(e.Snapshot, &s) || s.Target != addr || s.ValueType != stringification.MustDataTypeDefXSDToString(p.ValueType()) || s.PublishedAt.IsZero() || s.PublishedAt.Location() != time.UTC || s.MaxInputSkew < 0 {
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
	if s.Reason != "" || s.Pending != nil || s.Active != nil || s.Failed != nil || !s.SameValue || !reflect.DeepEqual(s.Current, *s.LastUsable) {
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
	switch s.Reason {
	case "", "waiting", "missingInput", "sourceFailure", "rejectedQuality", "stale", "missingQuality", "missingTimestamp", "inputSkew", "noResult", "evaluationError", "sequenceBlocked":
	default:
		return false
	}
	last := s.LastUsable
	if last == nil || !s.validObservation(s.Current, s.Reason == "") {
		return false
	}
	if s.Reason == "stale" && s.Current.Freshness != "stale" || (s.Reason == "rejectedQuality") != (s.Current.Quality == "Bad" || s.Current.Quality == "Uncertain") {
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
	if (accepted || !o.ValidUntil.IsZero()) && !o.ValidUntil.Equal(Deadline(o.Inputs)) {
		return false
	}
	quality, freshness := "Good", "fresh"
	if len(o.Inputs) == 0 {
		quality, freshness = "Unknown", "unknown"
	}
	var received, oldest, newest time.Time
	var missingSource, missingReceipt bool
	for _, in := range o.Inputs {
		if in.SourceTime.Location() != time.UTC || in.ReceivedAt.Location() != time.UTC || in.ServerTime.Location() != time.UTC {
			return false
		}
		if in.MaxSilence < 0 || in.MaxSourceAge < 0 || in.ReceivedAt.After(s.PublishedAt) || !o.EvaluatedAt.IsZero() && in.ReceivedAt.After(o.EvaluatedAt) {
			return false
		}
		if in.MaxSilence == 0 && in.MaxSourceAge == 0 || in.ReceivedAt.IsZero() {
			freshness = "unknown"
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
		if accepted && in.MaxSourceAge > 0 && (in.SourceTime.IsZero() || in.SourceTime.After(in.ReceivedAt)) {
			return false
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
	if !accepted {
		if o.Freshness != "stale" {
			return true
		}
		// A timer decision has a deadline. Failed inputs can omit it
		// when their timestamps are unusable or the last watch expired.
		return (s.Reason == "stale" || s.Reason == "rejectedQuality") && !o.ValidUntil.After(s.PublishedAt)
	}
	if o.Freshness != freshness || o.EvaluatedAt.IsZero() || !o.ValidUntil.IsZero() && !o.EvaluatedAt.Before(o.ValidUntil) {
		return false
	}
	if s.MaxInputSkew > 0 && (oldest.IsZero() || newest.Sub(oldest) > s.MaxInputSkew) {
		return false
	}
	return quality == "Good" || quality == "Unknown" && !s.RequireGood
}

// Reject partial records, including missing false flags, unexpected members,
// aliases and nulls. The profile uses canonical UTC time strings.
func decode(raw string, s *Snapshot) bool {
	if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), s) != nil {
		return false
	}
	encoded, err := json.Marshal(s)
	if err != nil {
		return false
	}
	// Unmarshalling into a map collapses repeated keys. Count the tokens
	// too, so no duplicate can disappear in the comparison.
	shape := func(text string) (any, int) {
		d := json.NewDecoder(strings.NewReader(text))
		d.UseNumber()
		var v any
		if d.Decode(&v) != nil {
			return nil, 0
		}
		d = json.NewDecoder(strings.NewReader(text))
		n := 0
		for {
			if _, err := d.Token(); err != nil {
				return v, n
			}
			n++
		}
	}
	got, n := shape(raw)
	want, m := shape(string(encoded))
	return n == m && reflect.DeepEqual(got, want)
}
