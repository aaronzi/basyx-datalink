// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// TestCoalesce: while nobody reads, events with the same subject, type and
// semantic ID keep the latest one, others wait in order, and an event over
// the limit is dropped with a call of overflow. Nothing blocks.
func TestCoalesce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan Event) // not read until all are delivered
	var overflows atomic.Int32
	deliver := Coalesce(ctx, out, 3, func() { overflows.Add(1) })

	for i := range 1000 { // DataLink's own writes to one submodel
		deliver(Event{ID: string(rune('a' + i%26)), Type: SubmodelUpdated, Subject: "urn:op"})
	}
	deliver(Event{ID: "1", Type: SubmodelCreated, Subject: "urn:op"})
	deliver(Event{ID: "2", Type: SubmodelUpdated, Subject: "urn:aimc", SemanticID: "urn:aimc-sem"})
	deliver(Event{ID: "3", Type: SubmodelDeleted, Subject: "urn:other"}) // a fourth waiting
	if n := overflows.Load(); n != 1 {
		t.Fatalf("%d overflows", n)
	}

	var got []string
	for !slices.Contains(got, "2") {
		select {
		case e := <-out:
			got = append(got, e.ID)
		case <-time.After(3 * time.Second):
			t.Fatalf("only %v", got)
		}
	}
	// The last write had the ID 'a'+11, since 1000 % 26 = 12. An earlier
	// one may come first if it was on its way out while the others came.
	last := string(rune('a' + 11))
	if len(got) == 4 && got[0] != last {
		got = got[1:]
	}
	if want := []string{last, "1", "2"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	select {
	case e := <-out:
		t.Fatalf("also %+v", e)
	case <-time.After(50 * time.Millisecond):
	}
}
