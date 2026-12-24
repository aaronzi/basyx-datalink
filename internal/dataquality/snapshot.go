// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dataquality

import "time"

// Input identifies a contributor by position. Durations use integer nanoseconds.
type Input struct {
	Quality      string        `json:"quality"`
	ReceivedAt   time.Time     `json:"receivedAt,omitzero"`
	SourceTime   time.Time     `json:"sourceTime,omitzero"`
	ServerTime   time.Time     `json:"serverTime,omitzero"`
	MaxSilence   time.Duration `json:"maxSilenceNs,omitempty"`
	MaxSourceAge time.Duration `json:"maxSourceAgeNs,omitempty"`
}

// FreshAtReceipt checks coverage and the input's own clocks. A later
// decision must also check expiry against the absolute deadline.
func (in Input) FreshAtReceipt() bool {
	if in.ReceivedAt.IsZero() {
		return false
	}
	if in.MaxSourceAge == 0 {
		return in.MaxSilence > 0
	}
	age := in.ReceivedAt.Sub(in.SourceTime)
	return !in.SourceTime.IsZero() && age >= 0 && age < in.MaxSourceAge
}

// Deadline is independent of evaluation, publication and retry times.
func Deadline(inputs []Input) time.Time {
	var until time.Time
	earlier := func(t time.Time, d time.Duration) {
		if d > 0 && !t.IsZero() && (until.IsZero() || t.Add(d).Before(until)) {
			until = t.Add(d)
		}
	}
	for _, in := range inputs {
		earlier(in.ReceivedAt, in.MaxSilence)
		earlier(in.SourceTime, in.MaxSourceAge)
	}
	return until
}

// Observation describes one decision or one historical evaluation.
type Observation struct {
	Quality     string    `json:"quality"`
	Freshness   string    `json:"freshness"`
	ReceivedAt  time.Time `json:"receivedAt,omitzero"`
	SourceTime  time.Time `json:"sourceTime,omitzero"`
	EvaluatedAt time.Time `json:"evaluatedAt,omitzero"`
	ValidUntil  time.Time `json:"validUntil,omitzero"`
	Inputs      []Input   `json:"inputs,omitempty"`
}

// ExpiredByDecision checks the attempt even when a rejection omits
// ValidUntil. An unevaluated attempt must still be fresh at publication.
func (o Observation) ExpiredByDecision(publishedAt time.Time) bool {
	at := o.EvaluatedAt
	if at.IsZero() {
		at = publishedAt
	}
	deadline := Deadline(o.Inputs)
	return !deadline.IsZero() && !at.Before(deadline)
}

// SupportsStale checks the attempt's own inputs, independently of any
// watch on a previous reading. A failed age check can precede silence.
func (o Observation) SupportsStale(publishedAt time.Time) bool {
	for _, in := range o.Inputs {
		// Source age can reject a missing or future timestamp immediately.
		// Without a receipt only an absolute deadline can prove a known time expired.
		if in.MaxSourceAge > 0 && (in.SourceTime.IsZero() || !in.ReceivedAt.IsZero() && in.SourceTime.After(in.ReceivedAt)) {
			return true
		}
	}
	deadline := Deadline(o.Inputs)
	return !deadline.IsZero() && !publishedAt.Before(deadline)
}

// Success records a scalar acknowledged by the repository.
type Success struct {
	Observation
	Value     string    `json:"value"`
	WrittenAt time.Time `json:"writtenAt"`
}

// Snapshot is the entire mutable part of one Entry.
type Snapshot struct {
	Target       Address       `json:"target"`
	ValueType    string        `json:"valueType"`
	PublishedAt  time.Time     `json:"publishedAt"`
	RequireGood  bool          `json:"requireGood"`
	MaxInputSkew time.Duration `json:"maxInputSkewNs,omitempty"`
	Current      Observation   `json:"current"`
	Reason       string        `json:"reason,omitempty"`
	LastUsable   *Observation  `json:"lastUsable,omitempty"`
	SameValue    bool          `json:"sameValue"`
	Pending      *Observation  `json:"pending,omitempty"`
	Active       *Observation  `json:"active,omitempty"`
	Failed       *Observation  `json:"failed,omitempty"`
	Written      *Success      `json:"written,omitempty"`
}
