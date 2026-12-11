// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"sync"
)

// Coalesce gives a deliver function that never blocks, for a source that
// can not wait, such as an MQTT broker that keeps sending. Events wait in
// a queue until out takes them, in the order they came. A waiting event is
// replaced by a later one with the same subject, type and semantic ID,
// since both have the same effect, so that the queue holds at most one per
// changing submodel, such as the targets of DataLink's own writes. An event
// that finds limit others waiting is dropped and overflow is called.
func Coalesce(ctx context.Context, out chan<- Event, limit int, overflow func()) func(Event) {
	type key struct{ subject, typ, semanticID string }
	var mu sync.Mutex
	waiting := map[key]Event{}
	var order []key
	wake := make(chan struct{}, 1)
	go func() {
		for {
			mu.Lock()
			if len(order) == 0 {
				mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-wake:
				}
				continue
			}
			k := order[0]
			e := waiting[k]
			mu.Unlock()
			select {
			case out <- e:
			case <-ctx.Done():
				return
			}
			// A later event with the same key stays at the front and goes next.
			mu.Lock()
			if waiting[k].ID == e.ID {
				delete(waiting, k)
				order = order[1:]
			}
			mu.Unlock()
		}
	}()
	return func(e Event) {
		k := key{e.Subject, e.Type, e.SemanticID}
		mu.Lock()
		_, queued := waiting[k]
		full := !queued && len(waiting) >= limit
		if !full {
			if !queued {
				order = append(order, k)
			}
			waiting[k] = e
		}
		mu.Unlock()
		if full {
			overflow()
			return
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}
