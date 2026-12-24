// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
)

// Generate valid two-input records from independently chosen remaining
// lifetimes, then invalidate one invariant. Ordinary go test runs the seeds.
func FuzzReading(f *testing.F) {
	const mutations = 19
	for i := range mutations {
		for _, policy := range []byte{0, 3, 4, 8, 16, 24, 32} {
			f.Add(byte(i), policy, byte(i*11), byte(255-i*11), byte(i*7))
		}
	}
	subs := models(f, "instance.json")
	entries, ok := dq.Entries(subs[companion], companion)
	if !ok {
		f.Fatal("invalid companion")
	}
	f.Fuzz(func(t *testing.T, fault, policy, silence, age, lag byte) {
		e := entries["Other"]
		target := subs[other.Submodel]
		at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		skew := (2 + time.Duration(lag)) * time.Millisecond
		left := time.Second + time.Duration(silence)*time.Millisecond
		right := time.Second + time.Duration(age)*time.Millisecond
		until := at.Add(min(left, right))
		// The earlier receipt and earlier measurement come from different inputs.
		a := dq.Input{Quality: "Good", ReceivedAt: at.Add(-time.Millisecond), SourceTime: at.Add(-time.Millisecond), MaxSilence: left + time.Millisecond}
		b := dq.Input{Quality: "Good", ReceivedAt: at, SourceTime: a.SourceTime.Add(-skew), MaxSourceAge: right + skew + time.Millisecond}
		quality := "Good"
		if policy&1 != 0 {
			quality = "Unknown"
			a.Quality = quality
		}
		if policy&2 != 0 {
			quality = "Unknown"
			b.Quality = quality
		}
		o := dq.Observation{Inputs: []dq.Input{a, b}, ReceivedAt: a.ReceivedAt, SourceTime: b.SourceTime, EvaluatedAt: at, Quality: quality, Freshness: "fresh", ValidUntil: until}
		s := dq.Snapshot{Target: other, ValueType: "xs:double", Current: o, LastUsable: &o, Written: &dq.Success{Observation: o, WrittenAt: at, Value: "22"}, SameValue: true, PublishedAt: at, RequireGood: quality == "Good" && policy&4 != 0, MaxInputSkew: skew}
		switch (policy >> 3) & 3 {
		case 1:
			s.Pending = &o
		case 2:
			s.Active = &o
		case 3:
			s.Failed = &o
		}
		if policy&32 != 0 {
			s.SameValue = false
		}
		check := func(now time.Time, bound time.Duration, state string, want *dq.Snapshot) {
			t.Helper()
			got := dq.Read(e, target, other, now, bound)
			if got.State != state || got.ScalarIdentity != "unknown" || !reflect.DeepEqual(got.Snapshot, want) {
				t.Fatalf("mutation %d policy %d at %v ± %v: got %s (snapshot %t), want %s (snapshot %t)", fault%mutations, policy, now, bound, got.State, got.Snapshot != nil, state, want != nil)
			}
		}
		e.Snapshot = element(t, s)
		ready := "unknown"
		if s.SameValue && s.Pending == nil && s.Active == nil && s.Failed == nil {
			ready = "usableSnapshot"
		}
		bound := time.Duration(lag) * time.Microsecond
		check(until.Add(-bound-1), bound, ready, &s)
		check(until.Add(-1), -1, "unknown", &s)
		if bound > 0 {
			check(until.Add(-bound), bound, "unknown", &s)
		}
		check(until.Add(bound), bound, "stale", &s)

		mutation := fault % mutations
		switch mutation {
		case 0:
			s.MaxInputSkew--
		case 1:
			s.Written.WrittenAt = at.Add(-1)
		case 2:
			s.PublishedAt = at.Add(-1)
		case 3:
			s.Written.ValidUntil = until.Add(1)
		case 4:
			s.Written.Inputs = []dq.Input{b, a}
		case 5:
			s.Written.SourceTime = a.SourceTime
		case 6:
			s.Written.ReceivedAt = b.ReceivedAt
		case 7:
			s.Written.EvaluatedAt = until
		case 8:
			s.Written = nil
		case 9:
			s.LastUsable = nil
		case 10:
			// A contributor watched for silence cannot be accepted without
			// a receipt, even if the other input still supplies a deadline.
			o.Inputs[0].ReceivedAt = time.Time{}
			o.ReceivedAt = time.Time{}
			o.Freshness = "unknown"
			o.ValidUntil = at.Add(right)
			s.Current, s.Written.Observation = o, o
		case 11:
			o.Inputs[0].Quality, o.Quality = "Unknown", "Unknown"
			s.Current, s.Written.Observation, s.RequireGood = o, o, true
		case 12:
			o.Inputs[1].Quality, o.Quality = "Uncertain", "Uncertain"
			s.Current, s.Written.Observation = o, o
		case 13:
			newer := o
			newer.EvaluatedAt = at.Add(1)
			s.PublishedAt, s.Failed = newer.EvaluatedAt, &newer
		case 14:
			s.Target.Path = "Reading"
		case 17:
			// A rejected attempt can be fresh just before its own deadline.
			s.Reason = "rejectedQuality"
			s.Current.Inputs = slices.Clone(o.Inputs)
			s.Current.Quality = "Bad"
			if policy&1 != 0 {
				s.Current.Quality = "Uncertain"
			}
			s.Current.Inputs[0].Quality = s.Current.Quality
			s.Current.ValidUntil = time.Time{}
			s.Current.EvaluatedAt, s.PublishedAt = until.Add(-1), until
			e.Snapshot = element(t, s)
			check(until, 0, "stale", &s)
			s.Current.EvaluatedAt = until
		case 18:
			// No receipt means no comparison with the source time.
			// Expiry still has independent evidence at the deadline.
			s.Reason, s.Current.Freshness = "stale", "stale"
			s.Current.Inputs = slices.Clone(o.Inputs)
			s.Current.Inputs[1].ReceivedAt, s.Current.ReceivedAt = time.Time{}, time.Time{}
			s.PublishedAt = until
			e.Snapshot = element(t, s)
			check(until, 0, "stale", &s)
			s.PublishedAt = until.Add(-1)
		}
		e.Snapshot = element(t, s)
		switch mutation {
		case 15:
			// Leave the native structure and count intact but mask one value.
			var fields []types.IProperty
			var collect func(types.ISubmodelElement)
			collect = func(node types.ISubmodelElement) {
				if p, ok := node.(types.IProperty); ok {
					fields = append(fields, p)
				}
				for _, child := range aasutil.Children(node) {
					collect(child)
				}
			}
			collect(e.Snapshot)
			fields[int(age)%len(fields)].SetValue(nil)
		case 16:
			// Drop one direct child without adjusting the field count.
			record := e.Snapshot.Value()[0].(types.ISubmodelElementCollection)
			children := record.Value()
			idx := int(age) % len(children)
			record.SetValue(slices.Delete(children, idx, idx+1))
		}
		check(at.Add(2*time.Second), 0, "unknown", nil)
		check(at, 0, "unknown", nil)
	})
}
