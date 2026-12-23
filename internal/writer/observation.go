// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package writer

import (
	"context"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Observation travels with one result. A retry or an equal later evaluation
// must never change the evidence for a write already in progress.
type Observation struct {
	Evidence        *dataquality.Observation `json:"-"` // immutable inputs for opted-in sinks
	Quality         string                   `json:"quality"`
	Freshness       string                   `json:"freshness"`
	ReceivedAt      time.Time                `json:"receivedAt,omitzero"`
	SourceTimestamp time.Time                `json:"sourceTimestamp,omitzero"`
	EvaluatedAt     time.Time                `json:"evaluatedAt,omitzero"`
	Sequence        uint64                   `json:"sequence,omitempty"`
}

type observationsKey struct{}

// WithObservations associates the immutable evidence of each SinkId with
// the scalar batch passed to Write.
func WithObservations(ctx context.Context, observations map[string]*Observation) context.Context {
	return context.WithValue(ctx, observationsKey{}, observations)
}

func observations(ctx context.Context) map[string]*Observation {
	m, _ := ctx.Value(observationsKey{}).(map[string]*Observation)
	return m
}

// Delivery is one locked snapshot. Only the existing sinkValues field
// publishes the value of the last successful write.
type Delivery struct {
	Matching  *Observation `json:"-"` // most recent converted result, only if equal to Value
	Blocked   *Observation `json:"-"`
	Pending   *Observation `json:"pending,omitempty"`
	Active    *Observation `json:"active,omitempty"`
	Failed    *Observation `json:"failed,omitempty"`
	Written   *Observation `json:"written,omitempty"`
	WrittenAt time.Time    `json:"writtenAt,omitzero"`
	Value     string       `json:"-"`
}

// Delivery reports the AAS attempts and last success for one sink.
func (w *Writer) Delivery(p *plan.Plan, sink string) Delivery {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := key{p.Fingerprint, sink}
	v := w.written[k]
	d := Delivery{Value: v.value, WrittenAt: v.at, Written: v.observation, Failed: w.failed[k].observation}
	if last, ok := w.converted[k]; ok && last.value == v.value && v.observation != nil {
		d.Matching = last.observation
	}
	if it := w.pending[k]; it != nil {
		d.Pending = it.observation
	}
	if w.active != nil && w.activeKey == k {
		d.Active = w.active.observation
	}
	return d
}

// Delivery reports the device job and last success for one sink.
func (w *Devices) Delivery(p *plan.Plan, sink string) Delivery {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.plans[p.Fingerprint]
	if s == nil || s.sinks[sink] == nil {
		return Delivery{}
	}
	return s.sinks[sink].delivery(sink)
}

func (st *sinkState) delivery(sink string) Delivery {
	d := Delivery{Failed: st.failed, Written: st.success, Active: st.active, Blocked: st.blocked}
	if st.written != nil {
		d.Value = Canonical(st.written.Value)
		d.WrittenAt = st.written.At
	}
	if st.pending != nil && st.pending.observations[sink] != st.active {
		d.Pending = st.pending.observations[sink]
	}
	return d
}
