// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

type discardWrites struct{ Sinks }

func (discardWrites) Write(context.Context, *plan.Plan, map[string]any) error { return nil }

func BenchmarkDirectEvaluation(b *testing.B) {
	r := Runner{plan: plan.Plan{QueueCapacity: 4096, Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x"}}}, sinks: discardWrites{}}
	values := map[string]any{"x": "sample"}
	r.status.SourceValues = map[string]Value{"x": {Value: values["x"]}}
	r.initOutputs()
	b.ReportAllocs()
	for b.Loop() {
		r.refreshOutputs(true, nil)
		if err := r.evaluate(b.Context(), values); err != nil {
			b.Fatal(err)
		}
	}
	if last := r.status.Outputs["x"].LastUsable; last == nil || last.Sequence != uint64(b.N) {
		b.Fatal(last)
	}
}
