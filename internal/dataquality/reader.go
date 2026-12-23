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
	if s.Written == nil {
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
	if s.Current.Freshness == "stale" {
		result.State = "stale"
		return result
	}
	// A rejection does not replace the deadline of the stored reading.
	if uncertainty >= 0 && !now.Before(s.PublishedAt) {
		last := w.Observation
		if s.SameValue && s.LastUsable != nil {
			last = *s.LastUsable
		}
		if !last.ValidUntil.IsZero() && last.ValidUntil.Equal(Deadline(last.Inputs)) && !now.Add(-uncertainty).Before(last.ValidUntil) {
			result.State = "stale"
			return result
		}
	}
	if s.Reason != "" || s.Pending != nil || s.Active != nil || s.Failed != nil || !s.SameValue || s.LastUsable == nil || !reflect.DeepEqual(s.Current, *s.LastUsable) {
		return result
	}
	o := s.Current
	if now.IsZero() || uncertainty < 0 || now.Before(s.PublishedAt) || o.EvaluatedAt.After(s.PublishedAt) || w.EvaluatedAt.After(o.EvaluatedAt) || !s.validReading(o) || !s.validReading(w.Observation) || !sameLimits(o.Inputs, w.Inputs) {
		return result
	}
	if now.Add(uncertainty).Before(o.ValidUntil) {
		result.State = "usableSnapshot"
	}
	return result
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
func (s Snapshot) validReading(o Observation) bool {
	if o.SourceTime.Location() != time.UTC || o.ReceivedAt.Location() != time.UTC || o.ValidUntil.Location() != time.UTC || o.EvaluatedAt.Location() != time.UTC {
		return false
	}
	if o.Freshness != "fresh" || o.EvaluatedAt.IsZero() || !o.EvaluatedAt.Before(o.ValidUntil) || !o.ValidUntil.Equal(Deadline(o.Inputs)) {
		return false
	}
	quality := "Good"
	var received, oldest, newest time.Time
	missing := false
	for _, in := range o.Inputs {
		if in.SourceTime.Location() != time.UTC || in.ReceivedAt.Location() != time.UTC || in.ServerTime.Location() != time.UTC {
			return false
		}
		if in.ReceivedAt.IsZero() || in.ReceivedAt.After(o.EvaluatedAt) || in.MaxSilence < 0 || in.MaxSourceAge < 0 || in.MaxSilence == 0 && in.MaxSourceAge == 0 {
			return false
		}
		switch in.Quality {
		case "Good":
		case "Unknown":
			quality = "Unknown"
		default:
			return false
		}
		if received.IsZero() || in.ReceivedAt.Before(received) {
			received = in.ReceivedAt
		}
		if in.SourceTime.IsZero() {
			if in.MaxSourceAge > 0 || s.MaxInputSkew > 0 {
				return false
			}
			missing = true
			continue
		}
		if in.MaxSourceAge > 0 && in.SourceTime.After(in.ReceivedAt) {
			return false
		}
		if oldest.IsZero() || in.SourceTime.Before(oldest) {
			oldest = in.SourceTime
		}
		if in.SourceTime.After(newest) {
			newest = in.SourceTime
		}
	}
	if missing {
		oldest = time.Time{}
	}
	return (s.MaxInputSkew == 0 || newest.Sub(oldest) <= s.MaxInputSkew) && received.Equal(o.ReceivedAt) && oldest.Equal(o.SourceTime) && quality == o.Quality && (!s.RequireGood || quality == "Good")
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
