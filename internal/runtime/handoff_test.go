// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

type handoffRepository struct {
	pausedRepository
	value func(context.Context, string, string) (any, error)
}

func (a *handoffRepository) Value(ctx context.Context, id, path string) (any, error) {
	return a.value(ctx, id, path)
}

func TestChangeDuringInitialRead(t *testing.T) {
	for _, capacity := range []int{0, 2} {
		synctest.Test(t, func(t *testing.T) {
			repo := &handoffRepository{pausedRepository: pausedRepository{gate: make(chan struct{})}}
			close(repo.gate)
			w := writer.New(repo, 50, quiet)
			release := make(chan struct{})
			reads := 0
			w.CheckInitial = true
			repo.value = func(context.Context, string, string) (any, error) {
				reads++
				<-release
				return 1.0, nil
			}
			go w.Run(t.Context())
			src := &fakeSources{}
			s := NewSupervisor(src, w, quiet)
			defer s.StopAll()
			p := plan.Plan{ID: "urn:aimc#0", Fingerprint: "fp", QueueCapacity: capacity, Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x", ValueType: types.DataTypeDefXSDDouble}}}
			s.Apply(t.Context(), []plan.Plan{p})
			synctest.Wait()
			src.push(1.0)
			synctest.Wait()
			src.push(2.0)
			synctest.Wait()
			if reads != 1 || len(repo.attempts) > 0 {
				t.Fatal("initial read did not block evaluation")
			}
			if capacity > 0 {
				src.push(3.0) // incoming change overflows the two slots
				synctest.Wait()
			}
			close(release)
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if reads != 1 || !slices.Equal(repo.attempts, []string{"2", "2"}) || s.Status()[0].Queued != 0 {
				t.Fatalf("capacity %d, reads %d, attempts %v", capacity, reads, repo.attempts)
			}
		})
	}
}

func TestDirectPairsShareReadDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &handoffRepository{}
		w := writer.New(repo, 50, quiet)
		reads := 0
		w.CheckInitial = true
		repo.value = func(ctx context.Context, _, _ string) (any, error) {
			reads++
			<-ctx.Done()
			return nil, ctx.Err()
		}
		r := Runner{sinks: w, plan: plan.Plan{ID: "urn:aimc#0", Fingerprint: "fp", Sinks: []plan.Sink{
			{ID: "x", Path: "x", ValueType: types.DataTypeDefXSDDouble},
			{ID: "y", Path: "y", ValueType: types.DataTypeDefXSDDouble},
		}}}
		r.status.SourceValues = map[string]Value{"x": {Value: 1.0}, "y": {Value: 2.0}}
		r.initOutputs()
		start := time.Now()
		if err := r.evaluate(t.Context(), map[string]any{"x": 1.0, "y": 2.0}); err != nil {
			t.Fatal(err)
		}
		if n, _ := w.Backlog(); n != 2 || reads != 1 || time.Since(start) != 2*time.Second {
			t.Fatalf("pending %d, reads %d, elapsed %s", n, reads, time.Since(start))
		}
	})
}
