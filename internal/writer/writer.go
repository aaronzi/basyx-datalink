// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package writer writes the values of sinks to the AAS: one PATCH …/$value
// per sink, at most one pending value per sink, unchanged values skipped,
// rate-limited, and retried with backoff unless a newer value arrives.
package writer

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

type key struct{ plan, sink string }

type item struct {
	planID  string
	sink    plan.Sink
	lexical string
	seq     uint64
	attempt int
}

// Writer writes sink values. Run must be running for writes to happen.
type Writer struct {
	server   client.Server
	interval time.Duration
	log      *slog.Logger
	patch    func(ctx context.Context, sink plan.Sink, p types.IProperty) error

	mu      sync.Mutex
	pending map[key]*item
	order   []key
	seq     map[key]uint64
	last    map[key]string // last lexical value written successfully
	wake    chan struct{}
}

// New creates a writer that sends at most maxPerSecond writes per second.
func New(server client.Server, maxPerSecond float64, log *slog.Logger) *Writer {
	w := &Writer{
		server:   server,
		interval: time.Duration(float64(time.Second) / maxPerSecond),
		log:      log,
		pending:  map[key]*item{},
		seq:      map[key]uint64{},
		last:     map[key]string{},
		wake:     make(chan struct{}, 1),
	}
	w.patch = func(ctx context.Context, sink plan.Sink, p types.IProperty) error {
		return submodelrepository.PatchSubmodelElementByPathValueOnly(ctx, w.server, sink.Submodel, sink.Path, p)
	}
	return w
}

// Write queues the value for the sink of the plan, replacing a value still
// pending for it. It returns an error if the value does not fit the sink.
func (w *Writer) Write(planID string, sink plan.Sink, value any) error {
	lexical, err := Lexical(value, sink.ValueType)
	if err != nil {
		return fmt.Errorf("sink %s: %w", sink.ID, err)
	}
	k := key{planID, sink.ID}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, pending := w.pending[k]; !pending && w.last[k] == lexical {
		return nil
	}
	if _, pending := w.pending[k]; !pending {
		w.order = append(w.order, k)
	}
	w.seq[k]++
	w.pending[k] = &item{planID: planID, sink: sink, lexical: lexical, seq: w.seq[k]}
	w.signal()
	return nil
}

// Forget drops what the writer holds for a stopped plan.
func (w *Writer) Forget(planID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k := range w.seq {
		if k.plan == planID {
			delete(w.pending, k)
			delete(w.seq, k)
			delete(w.last, k)
		}
	}
}

func (w *Writer) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run writes until the context ends.
func (w *Writer) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		}
		for {
			k, it := w.next()
			if it == nil {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			w.send(ctx, k, it)
		}
	}
}

func (w *Writer) next() (key, *item) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for len(w.order) > 0 {
		k := w.order[0]
		w.order = w.order[1:]
		if it, ok := w.pending[k]; ok {
			delete(w.pending, k)
			return k, it
		}
	}
	return key{}, nil
}

func (w *Writer) send(ctx context.Context, k key, it *item) {
	p := types.NewProperty(it.sink.ValueType)
	idShort, lexical := it.sink.IDShort, it.lexical
	p.SetIDShort(&idShort)
	p.SetValue(&lexical)
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := w.patch(callCtx, it.sink, p)
	cancel()

	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil {
		if _, live := w.seq[k]; live {
			w.last[k] = it.lexical
		}
		w.log.Debug("wrote value", "plan", it.planID, "sink", it.sink.ID, "value", it.lexical)
		return
	}
	w.log.Warn("writing a value failed", "plan", it.planID, "sink", it.sink.ID, "path", it.sink.Path, "error", err)
	delete(w.last, k)
	it.attempt++
	delay := time.Duration(math.Min(30, math.Pow(2, float64(it.attempt-1)))) * time.Second
	time.AfterFunc(delay, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		// Retry only if no newer value arrived and the plan still runs.
		if w.seq[k] != it.seq || w.pending[k] != nil {
			return
		}
		w.pending[k] = it
		w.order = append(w.order, k)
		w.signal()
	})
}

// Lexical gives the value as the lexical form of the value type.
func Lexical(value any, valueType types.DataTypeDefXSD) (string, error) {
	switch valueType {
	case types.DataTypeDefXSDDouble, types.DataTypeDefXSDFloat:
		if f, ok := value.(float64); ok {
			return strconv.FormatFloat(f, 'g', -1, 64), nil
		}
	case types.DataTypeDefXSDDecimal:
		if f, ok := value.(float64); ok {
			return strconv.FormatFloat(f, 'f', -1, 64), nil
		}
	case types.DataTypeDefXSDInteger, types.DataTypeDefXSDLong, types.DataTypeDefXSDInt,
		types.DataTypeDefXSDShort, types.DataTypeDefXSDByte, types.DataTypeDefXSDNonNegativeInteger,
		types.DataTypeDefXSDPositiveInteger, types.DataTypeDefXSDUnsignedLong, types.DataTypeDefXSDUnsignedInt,
		types.DataTypeDefXSDUnsignedShort, types.DataTypeDefXSDUnsignedByte, types.DataTypeDefXSDNonPositiveInteger,
		types.DataTypeDefXSDNegativeInteger:
		if f, ok := value.(float64); ok && f == math.Trunc(f) && math.Abs(f) <= 1<<53 {
			return strconv.FormatInt(int64(f), 10), nil
		}
	case types.DataTypeDefXSDBoolean:
		if b, ok := value.(bool); ok {
			return strconv.FormatBool(b), nil
		}
	case types.DataTypeDefXSDString:
		switch v := value.(type) {
		case string:
			return v, nil
		case float64:
			return strconv.FormatFloat(v, 'g', -1, 64), nil
		case bool:
			return strconv.FormatBool(v), nil
		}
	default:
		if s, ok := value.(string); ok {
			return s, nil
		}
	}
	return "", fmt.Errorf("%v (%T) does not fit the value type", value, value)
}
