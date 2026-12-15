// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package discovery finds the AIMC submodels and compiles them into plans,
// all of them or one after an event, from one submodel repository or
// through the registries.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Plans lists the AIMC submodels and compiles them, by AIMC ID. It fails,
// rather than giving plans with findings, if the repository or registries
// can not be listed, so that an outage of the AAS servers does not stop
// running plans. If the server of a submodel that an AIMC needs can not be
// reached, it gives the plans of the other AIMCs and an *Unreadable error
// with that AIMC, whose running plans should stay. A submodel that can be
// read but not used gives findings to the mappings that reference it, or to
// all mappings of an AIMC that can not be used. It compiles only the AIMCs
// that owns tells it to.
func Plans(ctx context.Context, aas aasclient.Submodels, options plan.Options, owns func(id string) bool) (map[string][]plan.Plan, error) {
	// IDs only, so that one submodel that does not deserialize does not
	// fail the whole listing.
	listed, err := aas.List(ctx, aimc.SemanticID, aimc.SemanticID10)
	if err != nil {
		return nil, err
	}
	ids, old := listed[aimc.SemanticID], listed[aimc.SemanticID10]
	r := newReader(ctx, aas, ids)
	byAIMC := map[string][]plan.Plan{}
	unreadable := &Unreadable{}
	for _, id := range ids {
		if !owns(id) {
			continue
		}
		r.hit = nil
		sm, err := r.get(id)
		// A registry's descriptor may give another semantic ID than the
		// submodel has; the submodel's counts, as after an event.
		var plans []plan.Plan
		switch {
		case err != nil:
			plans = []plan.Plan{invalid(id, err)}
		case aasutil.SemanticID(sm) == aimc.SemanticID:
			plans = r.compile(sm, options)
		case aasutil.SemanticID(sm) == aimc.SemanticID10:
			plans = []plan.Plan{unsupported(id)}
		}
		if r.hit != nil {
			unreadable.AIMCs, unreadable.Err = append(unreadable.AIMCs, id), r.hit
			continue
		}
		if plans != nil {
			byAIMC[id] = plans
		}
	}
	for _, id := range old {
		if owns(id) && !slices.Contains(ids, id) { // else read above, and its own semantic ID counted
			byAIMC[id] = []plan.Plan{unsupported(id)}
		}
	}
	if unreadable.AIMCs != nil {
		return byAIMC, unreadable
	}
	return byAIMC, nil
}

// Unreadable is the error of a discovery that could not reach the server of
// a submodel that some AIMCs need. The plans of the other AIMCs are
// complete.
type Unreadable struct {
	AIMCs []string
	Err   error // the last of the errors
}

func (u *Unreadable) Error() string {
	return fmt.Sprintf("reading the submodels of %d AIMCs: %v", len(u.AIMCs), u.Err)
}

func (u *Unreadable) Unwrap() error { return u.Err }

// AIMC reads one submodel and compiles it if it is an AIMC, after an event
// for it. It gives no plans if the submodel is gone or is no AIMC (any more),
// and fails if the server of a submodel it needs can not be reached.
func AIMC(ctx context.Context, aas aasclient.Submodels, id string, options plan.Options) ([]plan.Plan, error) {
	r := newReader(ctx, aas, []string{id})
	sm, err := r.get(id)
	switch {
	case r.hit != nil:
		return nil, fmt.Errorf("reading submodel %s: %w", id, r.hit)
	case notFound(err):
		return nil, nil
	case err != nil:
		return []plan.Plan{invalid(id, err)}, nil
	}
	var plans []plan.Plan
	switch aasutil.SemanticID(sm) {
	case aimc.SemanticID:
		plans = r.compile(sm, options)
	case aimc.SemanticID10:
		plans = []plan.Plan{unsupported(id)}
	}
	if r.hit != nil {
		return nil, fmt.Errorf("reading submodels: %w", r.hit)
	}
	return plans, nil
}

// reader reads each submodel once, and remembers the servers that could not
// be reached so as not to ask them again.
type reader struct {
	ctx    context.Context
	aas    aasclient.Submodels
	isAIMC map[string]bool
	cache  map[string]types.ISubmodel
	failed map[string]error
	down   map[string]error // by server
	hit    error            // a server that could not be reached, since it was reset
}

func newReader(ctx context.Context, aas aasclient.Submodels, aimcs []string) *reader {
	r := &reader{ctx: ctx, aas: aas, isAIMC: map[string]bool{},
		cache: map[string]types.ISubmodel{}, failed: map[string]error{}, down: map[string]error{}}
	for _, id := range aimcs {
		r.isAIMC[id] = true
	}
	return r
}

func (r *reader) get(id string) (types.ISubmodel, error) {
	if sm, ok := r.cache[id]; ok {
		return sm, nil
	}
	server := r.aas.Where(id)
	if err := r.down[server]; err != nil {
		r.hit = err
		return nil, err // no more requests to a server that is down
	}
	if err, ok := r.failed[id]; ok {
		if unavailable(err) {
			r.hit = err
		}
		return nil, err
	}
	// The transformation is a Blob, whose value servers leave out unless
	// asked for it. Only AIMCs are read with Blob values, also when another
	// AIMC references one; sink and source submodels can hold large Blobs.
	sm, err := r.aas.Get(r.ctx, id, r.isAIMC[id])
	if err != nil {
		if unavailable(err) {
			r.down[server], r.hit = err, err
		}
		r.failed[id] = err
		return nil, err
	}
	r.cache[id] = sm
	return sm, nil
}

func (r *reader) compile(sm types.ISubmodel, options plan.Options) []plan.Plan {
	plans, err := plan.Compile(sm, r.get, options)
	if err != nil {
		return []plan.Plan{invalid(sm.ID(), err)}
	}
	return plans
}

func invalid(id string, err error) plan.Plan {
	return plan.Plan{ID: id, Fingerprint: "invalid:" + id, Findings: []string{err.Error()}, Reads: []string{id}}
}

// unsupported is reported once by the supervisor, like any invalid plan.
func unsupported(id string) plan.Plan {
	return plan.Plan{ID: id, Fingerprint: "aimc-1.0:" + id, Reads: []string{id},
		Findings: []string{"AIMC 1.0 is not supported; DataLink runs AIMC 2.0"}}
}

// unavailable tells whether an error means that a server can not be
// read now (no connection, a server error, rate limits and timeouts of a
// gateway, DataLink's own identity refused), rather than that one submodel
// can not be used, such as one without a usable endpoint.
func unavailable(err error) bool {
	var status *client.HTTPError
	if errors.As(err, &status) {
		switch status.StatusCode {
		case http.StatusUnauthorized, http.StatusProxyAuthRequired, http.StatusRequestTimeout, http.StatusTooManyRequests:
			return true
		}
		return status.StatusCode >= 500
	}
	var unexpected *client.UnexpectedResponseError
	if errors.As(err, &unexpected) {
		return unexpected.StatusCode >= 500
	}
	return !errors.Is(err, client.ErrInvalidArgument) && !errors.Is(err, aasclient.ErrNoEndpoint) && !errors.Is(err, aasclient.ErrNotRegistered)
}

func notFound(err error) bool {
	if errors.Is(err, aasclient.ErrNotRegistered) {
		return true // not registered (any more), like a deleted submodel
	}
	var status *client.HTTPError
	if errors.As(err, &status) {
		return status.StatusCode == http.StatusNotFound
	}
	var unexpected *client.UnexpectedResponseError
	return errors.As(err, &unexpected) && unexpected.StatusCode == http.StatusNotFound
}

// Getter reads each submodel once, without Blob values, for a mapping
// that is not stored, such as for a dry run.
func Getter(ctx context.Context, aas aasclient.Submodels) plan.Getter {
	return newReader(ctx, aas, nil).get
}
