// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// breakerFailures is how many failed requests in a row open a breaker.
const breakerFailures = 3

// breakerBackoff is the first backoff of an open breaker, doubled up to 30
// seconds. A variable for tests.
var breakerBackoff = time.Second

// breaker is the circuit breaker of one endpoint, for its polled reads.
// After breakerFailures requests in a row failed to reach the endpoint,
// requests fail at once with the last error for a backoff period, instead
// of each waiting for the timeout. Then one request tries the endpoint
// again while the others still fail at once. Answers that the endpoint
// sent, such as an HTTP 404 or a bad status of one OPC UA node, are no
// failures.
type breaker struct {
	mu       sync.Mutex
	failures int
	wait     time.Duration
	retry    time.Time // no request before, once open
	trying   bool      // a request tries the open endpoint
	err      error
}

// breaker gives the endpoint's breaker. The pool forgets it once a request
// worked, so that it holds only the breakers of failing endpoints.
func (p *Pool) breaker(key string) *breaker {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.breakers[key]
	if b == nil {
		b = &breaker{}
		p.breakers[key] = b
	}
	return b
}

// answer is an error that says nothing about reaching the endpoint, such as
// its answer or a bad node ID.
type answer struct{ error }

func (a answer) Unwrap() error { return a.error }

// guarded runs the request of what (the reader's resource) unless the
// endpoint's breaker is open. The request marks the errors that are no
// failures to reach the endpoint as answer.
func (p *Pool) guarded(ctx context.Context, key, what string, request func() (any, error)) (any, error) {
	b := p.breaker(key)
	trial, err := b.allow()
	if err != nil {
		return nil, fmt.Errorf("%s: not tried again yet after failures of its endpoint: %w", what, err)
	}
	v, err := request()
	var a answer
	reached := errors.As(err, &a)
	if reached {
		err = a.error
	}
	switch {
	case ctx.Err() != nil: // the plan stopped; says nothing of the endpoint
		b.done(trial, false, nil)
	case err == nil || reached:
		if b.done(trial, true, nil) {
			p.mu.Lock()
			if p.breakers[key] == b {
				delete(p.breakers, key)
			}
			p.mu.Unlock()
		}
	default:
		b.done(trial, true, err)
	}
	return v, err
}

// allow tells whether a request may go, and whether it is the one that
// tries the open endpoint.
func (b *breaker) allow() (trial bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures < breakerFailures {
		return false, nil
	}
	if b.trying || time.Now().Before(b.retry) {
		return false, b.err
	}
	b.trying = true
	return true, nil
}

// done records a request's outcome: err is its failure to reach the
// endpoint, if counted. It tells whether the breaker is closed and clean.
func (b *breaker) done(trial, counted bool, err error) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if trial {
		b.trying = false
	}
	switch {
	case !counted:
	case err == nil:
		b.failures, b.wait, b.err = 0, 0, nil
	default:
		b.failures++
		b.err = err
		// The failure that opens the breaker starts the backoff, a failed try
		// doubles it; the others came from reads that were already on their
		// way. Jitter, so that the plans of many endpoints do not try again
		// at the same moment.
		if b.failures == breakerFailures || trial {
			b.wait = min(max(2*b.wait, breakerBackoff), 30*time.Second)
			b.retry = time.Now().Add(b.wait/2 + rand.N(b.wait/2+1))
		}
	}
	return b.failures == 0 && !b.trying
}
