// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package telemetrytest reads what the instruments and spans of a package
// recorded, for its tests.
package telemetrytest

import (
	"context"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var (
	once     sync.Once
	reader   *sdkmetric.ManualReader
	recorder *tracetest.SpanRecorder
)

// Start sets the global meter and tracer providers, once per test binary,
// since the instruments and tracers follow only the first. What happens
// before it is lost.
func Start() {
	once.Do(func() {
		reader = sdkmetric.NewManualReader()
		otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
		recorder = tracetest.NewSpanRecorder()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	})
}

// Spans gives the ended spans with the name, oldest first. They add up over
// a test binary.
func Spans(name string) []sdktrace.ReadOnlySpan {
	Start()
	var spans []sdktrace.ReadOnlySpan
	for _, s := range recorder.Ended() {
		if s.Name() == name {
			spans = append(spans, s)
		}
	}
	return spans
}

// Value gives the sum of a counter, or the count of a histogram, over the
// points that have all the attributes. The values add up over a test
// binary, so tests compare them before and after.
func Value(t testing.TB, name string, attrs ...attribute.KeyValue) float64 {
	t.Helper()
	Start()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	has := func(set attribute.Set) bool {
		for _, a := range attrs {
			if v, ok := set.Value(a.Key); !ok || v != a.Value {
				return false
			}
		}
		return true
	}
	var v float64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					if has(p.Attributes) {
						v += float64(p.Value)
					}
				}
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					if has(p.Attributes) {
						v += float64(p.Count)
					}
				}
			}
		}
	}
	return v
}

// UnlabelledCounter reads a counter expected to have exactly one series.
func UnlabelledCounter(t testing.TB, name string) int64 {
	t.Helper()
	Start()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				points := m.Data.(metricdata.Sum[int64]).DataPoints
				if len(points) != 1 || points[0].Attributes.Len() != 0 {
					t.Fatalf("%s: expected one unlabelled series, got %d series", name, len(points))
				}
				return points[0].Value
			}
		}
	}
	t.Fatalf("no counter %s", name)
	return 0
}
