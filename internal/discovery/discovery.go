// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package discovery finds the AIMC submodels and compiles them into plans.
// The spike reads them from one submodel repository; registries follow in
// milestone 2.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Plans lists the AIMC submodels of the repository and compiles them. It
// fails, rather than giving plans with findings, if the repository can not
// be read, so that an outage of the AAS server does not stop running plans.
// A submodel that can be read but not used gives findings to the mappings
// that reference it, or to all mappings of an AIMC that can not be used.
func Plans(ctx context.Context, server client.Server, options plan.Options) ([]plan.Plan, error) {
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

	cache := map[string]types.ISubmodel{}
	failed := map[string]error{}
	var down error
	// The transformation is a Blob, whose value servers leave out unless
	// asked for it. Only AIMCs are read with Blob values, also when another
	// AIMC references one; sink and source submodels can hold large Blobs.
	withBlobs := &submodelrepository.GetSubmodelByIDOptions{Extent: new(types.ExtentWithBlobValue)}
	isAIMC := map[string]bool{}
	for _, id := range ids {
		isAIMC[id] = true
	}
	get := func(id string) (types.ISubmodel, error) {
		if sm, ok := cache[id]; ok {
			return sm, nil
		}
		if err, ok := failed[id]; ok {
			return nil, err
		}
		var options *submodelrepository.GetSubmodelByIDOptions
		if isAIMC[id] {
			options = withBlobs
		}
		sm, err := submodelrepository.GetSubmodelByID(ctx, server, id, options)
		if err != nil {
			if unavailable(err) {
				down = err
			}
			failed[id] = err
			return nil, err
		}
		cache[id] = sm
		return sm, nil
	}

	var plans []plan.Plan
	for _, id := range ids {
		sm, err := get(id)
		if err == nil {
			var compiled []plan.Plan
			if compiled, err = plan.Compile(sm, get, options); err == nil {
				plans = append(plans, compiled...)
				continue
			}
		}
		plans = append(plans, plan.Plan{ID: id, Fingerprint: "invalid:" + id, Findings: []string{err.Error()}})
	}
	if down != nil {
		return nil, fmt.Errorf("reading submodels: %w", down)
	}
	// Reported once by the supervisor, like any invalid plan.
	for _, id := range old {
		plans = append(plans, plan.Plan{ID: id, Fingerprint: "aimc-1.0:" + id,
			Findings: []string{"AIMC 1.0 is not supported; DataLink runs AIMC 2.0"}})
	}
	return plans, nil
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
