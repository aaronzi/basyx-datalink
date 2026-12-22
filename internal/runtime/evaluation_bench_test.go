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
	r := Runner{plan: plan.Plan{QueueCapacity: 4096, Sinks: []plan.Sink{{ID: "x"}}}, sinks: discardWrites{}}
	values := map[string]any{"x": "sample"}
	b.ReportAllocs()
	for b.Loop() {
		if err := r.evaluate(b.Context(), values); err != nil {
			b.Fatal(err)
		}
	}
}
