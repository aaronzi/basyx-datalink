// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
// SPDX-License-Identifier: MIT

package writer

import (
	"context"
	"testing"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// BenchmarkOrderedWrite isolates the serial handoff and completion cost
// without HTTP, rate limiting or a recording trace provider.
func BenchmarkOrderedWrite(b *testing.B) {
	_, probe := tracer.Start(b.Context(), "probe")
	recording := probe.IsRecording()
	probe.End()
	if recording {
		b.Skip("tracing enabled by earlier tests, run with -run '^$'")
	}
	w := newWriter(nil)
	w.patch = func(context.Context, plan.Sink, types.IProperty) (string, error) { return "", nil }
	p := &plan.Plan{ID: "test", Fingerprint: "test", QueueCapacity: 4096, Sinks: []plan.Sink{{ID: "out", Path: "Output", Submodel: "urn:test", ValueType: types.DataTypeDefXSDString}}}
	values := [2]map[string]any{{"out": "a"}, {"out": "b"}}
	ctx, cancel := context.WithCancel(b.Context())
	defer cancel()
	w.interval = 1
	go w.Run(ctx)
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		if err := w.Write(ctx, p, values[i]); err != nil {
			b.Fatal(err)
		}
		i ^= 1
	}
}
