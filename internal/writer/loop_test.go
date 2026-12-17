// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package writer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

type refuser struct{}

func (refuser) Prepare(_ context.Context, d *aid.Property, _ any) (*endpoint.Request, error) {
	return endpoint.TargetOf(d), nil
}
func (refuser) Send(context.Context, *aid.Property, *endpoint.Request) endpoint.Outcome {
	return endpoint.Outcome{Result: endpoint.Refused, Answer: "HTTP 422 out of range", Reached: true}
}

// A loop does not hide a sink's refused write.
func TestDevicesLoopKeepsRefusal(t *testing.T) {
	w := NewDevices(refuser{}, 1000, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p := &plan.Plan{ID: "aimc#0", Fingerprint: "fp", Sinks: []plan.Sink{{ID: "b", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/b", Method: "PUT"}}}}
	_ = w.Write(context.Background(), p, map[string]any{"b": 99.0})
	time.Sleep(100 * time.Millisecond)
	w.MarkLoop(p, errors.New(`source "a": ... a loop`))
	_, _, err := w.Failure(p)
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("the refusal is lost: %v", err)
	}
}

// A NaN that a device source delivers keeps the status encodable.
func TestDevicesStatusNaN(t *testing.T) {
	p := &plan.Plan{ID: "aimc#0", Fingerprint: "fp", Sinks: []plan.Sink{{ID: "a", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/a", Method: "PUT", Type: "number"}}}}
	w := NewDevices(&fakeDevice{}, 1000, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := w.Write(context.Background(), p, map[string]any{"a": math.NaN()}); err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(w.Status(p)); err != nil {
		t.Error(err)
	}
}
