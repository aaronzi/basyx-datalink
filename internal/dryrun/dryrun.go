// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package dryrun reads AID properties once and evaluates mapping
// configurations without writing, for the admin API. The references resolve
// against the stored submodels, so a caller reaches only devices that a
// stored AID describes, through the same allowlist and credential bindings
// as the plans. AAS sources are not read: DataLink would read them with its
// own identity, not the caller's. The caller can give their values.
package dryrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/discovery"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// mqttWait bounds the wait for a message of an MQTT source. A variable for
// tests.
var mqttWait = 10 * time.Second

// maxReads is the most sources one dry run reads at once.
const maxReads = 8

// transforming lets one dry run's transformation run at a time, so that dry
// runs leave Lua workers for the plans.
var transforming = make(chan struct{}, 1)

var (
	// ErrUnresolved is wrapped around why a reference can not be read.
	ErrUnresolved = errors.New("the reference can not be read")
	// ErrNoMessage is returned when a CAN or MQTT source got no message in time.
	ErrNoMessage = errors.New("no message arrived on the topic")
)

// Sources reads sources (the endpoint pool).
type Sources interface {
	Read(ctx context.Context, src plan.Source) (any, error)
	Subscribe(ctx context.Context, src plan.Source, deliver func(any, error)) (func(), error)
	// Prepare gives the request that would write a value to a device sink,
	// without sending it.
	Prepare(ctx context.Context, d *aid.Property, value any) (*endpoint.Request, error)
}

// Tester runs one-off reads and dry runs.
type Tester struct {
	AAS     aasclient.Submodels
	Sources Sources
	Options plan.Options
}

// Result is the outcome of a dry run.
type Result struct {
	// Findings make the mapping invalid; then nothing was read.
	Findings []string `json:"findings,omitempty"`
	Sources  []Value  `json:"sources"`
	Sinks    []Value  `json:"sinks"`
	Error    string   `json:"error,omitempty"` // why the evaluation failed
}

// Value is the value of a source, or the lexical value a sink would be
// written, or why there is none. A sink with neither gets no value from
// this evaluation.
type Value struct {
	ID    string `json:"id"`
	Value any    `json:"value,omitempty"`
	Error string `json:"error,omitempty"`
	// Request is what writing the value to a device sink would send.
	Request *endpoint.Request `json:"request,omitempty"`
}

// Read reads the AID property the reference points to once.
func (t Tester) Read(ctx context.Context, ref types.IReference) (any, error) {
	src, err := plan.SourceOf(ref, discovery.Getter(ctx, t.AAS), t.Options)
	if err == nil && src.Device == nil {
		err = errors.New("it points to no AID property")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnresolved, err)
	}
	return t.read(ctx, src)
}

// Interface resolves the reference of an AID interface, for browsing.
func (t Tester) Interface(ctx context.Context, ref types.IReference) (*aid.Property, error) {
	itf, err := plan.InterfaceOf(ref, discovery.Getter(ctx, t.AAS))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnresolved, err)
	}
	return itf, nil
}

// DryRun reads the device sources of the mapping configuration once each,
// takes the values of its AAS sources from values, by SourceId, evaluates
// it as a plan would, and gives what it would write. For a device sink,
// that is the request it would send.
func (t Tester) DryRun(ctx context.Context, mapping types.ISubmodelElement, values map[string]any) Result {
	p := plan.CompileOne(mapping, discovery.Getter(ctx, t.AAS), t.Options)
	if len(p.Findings) > 0 {
		return Result{Findings: p.Findings, Sources: []Value{}, Sinks: []Value{}}
	}
	res := Result{Sources: make([]Value, len(p.Sources)), Sinks: make([]Value, len(p.Sinks))}
	var wg sync.WaitGroup
	running := make(chan struct{}, maxReads)
	for i, src := range p.Sources {
		if v, ok := values[src.ID]; ok && src.Device == nil && v != nil {
			res.Sources[i] = Value{ID: src.ID, Value: v}
			continue
		}
		if src.Device == nil {
			res.Sources[i] = Value{ID: src.ID, Error: "AAS sources are not read in a dry run; give their values"}
			continue
		}
		wg.Go(func() {
			running <- struct{}{}
			defer func() { <-running }()
			v, err := t.read(ctx, src)
			res.Sources[i] = Value{ID: src.ID, Value: v, Error: message(err)}
		})
	}
	wg.Wait()

	// As in a plan, sources without a value are left out.
	fresh := map[string]any{}
	failed := map[string]bool{}
	for i, s := range res.Sources {
		if s.Error == "" && s.Value != nil {
			fresh[s.ID] = s.Value
		} else if s.Error != "" && p.Sources[i].Device != nil {
			failed[s.ID] = true
		}
		res.Sources[i].Value = endpoint.JSONValue(s.Value)
	}
	var writes map[string]any
	incomplete := p.Ordered && p.Script == nil && len(fresh) < len(p.Sources)
	if len(fresh) > 0 && !incomplete {
		var err error
		select {
		case transforming <- struct{}{}:
			writes, err = runtime.Evaluate(ctx, &p, fresh)
			<-transforming
		case <-ctx.Done():
			err = fmt.Errorf("waiting for another dry run's transformation: %w", ctx.Err())
		}
		if err != nil {
			res.Error = err.Error()
		}
	}
	// A Lua default can fill an absent input, but it cannot turn an
	// explicit read failure into a usable measurement.
	if len(failed) > 0 && len(writes) > 0 {
		for id, out := range runtime.OutputDependencies(&p) {
			if slices.ContainsFunc(out.Inputs, func(input string) bool { return failed[input] }) {
				if p.Ordered {
					clear(writes)
					break
				}
				delete(writes, id)
			}
		}
	}
	misfit := false
	ended := "" // the sink at which an ordered sequence ends
	for i, sink := range p.Sinks {
		res.Sinks[i].ID = sink.ID
		v, ok := writes[sink.ID]
		if !ok {
			continue
		}
		if sink.Device != nil {
			// Device sinks are written each on its own; in order, a
			// refusal ends the sequence, as in the writer, which retries
			// a device it could not reach and then goes on.
			if ended != "" {
				res.Sinks[i].Error = fmt.Sprintf("not sent: the sequence ends at sink %s", ended)
				continue
			}
			req, err := t.Sources.Prepare(ctx, sink.Device, v)
			if err != nil {
				res.Sinks[i].Error = message(err)
				if p.Ordered && !endpoint.NotSent(err) {
					ended = sink.ID
				}
			} else {
				res.Sinks[i].Value, res.Sinks[i].Request = v, req
			}
			continue
		}
		if lexical, err := writer.Lexical(v, sink.ValueType); err != nil {
			res.Sinks[i].Error, misfit = err.Error(), true
		} else {
			res.Sinks[i].Value = lexical
		}
	}
	// As the writer does, a transformation's results are written whole or
	// not at all.
	if misfit && p.Script != nil {
		for i := range res.Sinks {
			res.Sinks[i].Value = nil
		}
		res.Error = "a sink's value does not fit its value type, so nothing would be written"
	}
	return res
}

// read reads a device source once; a CAN or MQTT source gives its next message.
func (t Tester) read(ctx context.Context, src plan.Source) (any, error) {
	if src.Device.Binding != aid.BindingMQTT && src.Device.CAN == nil {
		return t.Sources.Read(ctx, src)
	}
	// shortcut: a topic that a plan already subscribes gives the new
	// subscriber no retained message, so this waits for the next one;
	// reading the plan's last value would answer at once.
	ctx, cancel := context.WithTimeout(ctx, mqttWait)
	defer cancel()
	type result struct {
		value any
		err   error
	}
	got := make(chan result, 1)
	stop, err := t.Sources.Subscribe(ctx, src, func(v any, err error) {
		select {
		case got <- result{v, err}:
		default:
		}
	})
	if err != nil {
		return nil, err
	}
	defer stop()
	select {
	case r := <-got:
		return r.value, r.err
	case <-ctx.Done():
		if src.Device.CAN != nil {
			return nil, fmt.Errorf("no CAN frame arrived within %s: %w", mqttWait, ctx.Err())
		}
		return nil, fmt.Errorf("%w within %s", ErrNoMessage, mqttWait)
	}
}

func message(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, netguard.ErrDenied):
		// Not the error itself: it has the address the name resolved to.
		return "the address is not on the allowlist"
	}
	return netguard.Message(err)
}
