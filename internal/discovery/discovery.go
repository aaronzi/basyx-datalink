// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package discovery finds the AIMC submodels and compiles them into plans,
// all of them or one after an event. It reads them from one submodel
// repository; registries follow later in milestone 2.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Plans lists the AIMC submodels of the repository and compiles them, by
// AIMC ID. It fails, rather than giving plans with findings, if the
// repository can not be read, so that an outage of the AAS server does not
// stop running plans. A submodel that can be read but not used gives
// findings to the mappings that reference it, or to all mappings of an AIMC
// that can not be used.
func Plans(ctx context.Context, server client.Server, options plan.Options) (map[string][]plan.Plan, error) {
	// References only, so that one submodel that does not deserialize does
	// not fail the whole listing.
	ids, err := list(ctx, server, aimc.SemanticID)
	if err != nil {
		return nil, err
	}
	old, err := list(ctx, server, aimc.SemanticID10)
	if err != nil {
		return nil, err
	}
	r := newReader(ctx, server, ids)
	byAIMC := map[string][]plan.Plan{}
	for _, id := range ids {
		sm, err := r.get(id)
		if err != nil {
			byAIMC[id] = []plan.Plan{invalid(id, err)}
			continue
		}
		byAIMC[id] = r.compile(sm, options)
	}
	if r.down != nil {
		return nil, fmt.Errorf("reading submodels: %w", r.down)
	}
	for _, id := range old {
		byAIMC[id] = []plan.Plan{unsupported(id)}
	}
	return byAIMC, nil
}

// AIMC reads one submodel and compiles it if it is an AIMC, after an event
// for it. It gives no plans if the submodel is gone or is no AIMC (any more),
// and fails like Plans if the repository can not be read.
func AIMC(ctx context.Context, server client.Server, id string, options plan.Options) ([]plan.Plan, error) {
	r := newReader(ctx, server, []string{id})
	sm, err := r.get(id)
	switch {
	case r.down != nil:
		return nil, fmt.Errorf("reading submodel %s: %w", id, r.down)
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
	if r.down != nil {
		return nil, fmt.Errorf("reading submodels: %w", r.down)
	}
	return plans, nil
}

// reader reads each submodel once and remembers whether the repository
// could not be read.
type reader struct {
	ctx    context.Context
	server client.Server
	isAIMC map[string]bool
	cache  map[string]types.ISubmodel
	failed map[string]error
	down   error
}

func newReader(ctx context.Context, server client.Server, aimcs []string) *reader {
	r := &reader{ctx: ctx, server: server, isAIMC: map[string]bool{},
		cache: map[string]types.ISubmodel{}, failed: map[string]error{}}
	for _, id := range aimcs {
		r.isAIMC[id] = true
	}
	return r
}

func (r *reader) get(id string) (types.ISubmodel, error) {
	if sm, ok := r.cache[id]; ok {
		return sm, nil
	}
	if r.down != nil {
		return nil, r.down // no more requests to a repository that is down
	}
	if err, ok := r.failed[id]; ok {
		return nil, err
	}
	// The transformation is a Blob, whose value servers leave out unless
	// asked for it. Only AIMCs are read with Blob values, also when another
	// AIMC references one; sink and source submodels can hold large Blobs.
	var options *submodelrepository.GetSubmodelByIDOptions
	if r.isAIMC[id] {
		options = &submodelrepository.GetSubmodelByIDOptions{Extent: new(types.ExtentWithBlobValue)}
	}
	sm, err := submodelrepository.GetSubmodelByID(r.ctx, r.server, id, options)
	if err != nil {
		if unavailable(err) {
			r.down = err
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

// list gives the IDs of the submodels with the semantic ID.
func list(ctx context.Context, server client.Server, semanticID string) ([]string, error) {
	ref := types.NewReference(types.ReferenceTypesExternalReference, []types.IKey{
		types.NewKey(types.KeyTypesGlobalReference, semanticID),
	})
	var ids []string
	pages := client.All(func(cursor *string) (types.IGetReferencesResult, error) {
		return submodelrepository.GetAllSubmodelsReference(ctx, server, &submodelrepository.GetAllSubmodelsReferenceOptions{
			SemanticID: ref, Cursor: cursor,
		})
	})
	for ref, err := range pages {
		if err != nil {
			return nil, fmt.Errorf("listing submodels with semantic ID %s: %w", semanticID, err)
		}
		if keys := ref.Keys(); len(keys) > 0 {
			ids = append(ids, keys[len(keys)-1].Value())
		}
	}
	return ids, nil
}

// unavailable tells whether an error means that the repository can not be
// read now (no connection, a server error, rate limits and timeouts of a
// gateway, DataLink's own identity refused), rather than that one submodel
// can not be used.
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
	return !errors.Is(err, client.ErrInvalidArgument)
}

func notFound(err error) bool {
	var status *client.HTTPError
	if errors.As(err, &status) {
		return status.StatusCode == http.StatusNotFound
	}
	var unexpected *client.UnexpectedResponseError
	return errors.As(err, &unexpected) && unexpected.StatusCode == http.StatusNotFound
}
