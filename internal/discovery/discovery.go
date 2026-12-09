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
// that reference it.
func Plans(ctx context.Context, server client.Server, options plan.Options) ([]plan.Plan, error) {
	// The transformation is a Blob, whose value servers leave out unless
	// asked for it.
	withBlobs := types.ExtentWithBlobValue
	aimcs, err := list(ctx, server, aimc.SemanticID, &withBlobs)
	if err != nil {
		return nil, err
	}
	old, err := list(ctx, server, aimc.SemanticID10, nil)
	if err != nil {
		return nil, err
	}

	cache := map[string]types.ISubmodel{}
	failed := map[string]error{}
	var down error
	get := func(id string) (types.ISubmodel, error) {
		if sm, ok := cache[id]; ok {
			return sm, nil
		}
		if err, ok := failed[id]; ok {
			return nil, err
		}
		sm, err := submodelrepository.GetSubmodelByID(ctx, server, id, nil)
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
	for _, sm := range aimcs {
		cache[sm.ID()] = sm
	}

	var plans []plan.Plan
	for _, sm := range aimcs {
		compiled, err := plan.Compile(sm, get, options)
		if err != nil {
			plans = append(plans, plan.Plan{ID: sm.ID(), Fingerprint: "invalid:" + sm.ID(), Findings: []string{err.Error()}})
			continue
		}
		plans = append(plans, compiled...)
	}
	if down != nil {
		return nil, fmt.Errorf("reading submodels: %w", down)
	}
	// Reported once by the supervisor, like any invalid plan.
	for _, sm := range old {
		plans = append(plans, plan.Plan{ID: sm.ID(), Fingerprint: "aimc-1.0:" + sm.ID(),
			Findings: []string{"AIMC 1.0 is not supported; DataLink runs AIMC 2.0"}})
	}
	return plans, nil
}

func list(ctx context.Context, server client.Server, semanticID string, extent *types.Extent) ([]types.ISubmodel, error) {
	ref := types.NewReference(types.ReferenceTypesExternalReference, []types.IKey{
		types.NewKey(types.KeyTypesGlobalReference, semanticID),
	})
	var result []types.ISubmodel
	pages := client.All(func(cursor *string) (types.IGetSubmodelsResult, error) {
		return submodelrepository.GetAllSubmodels(ctx, server, &submodelrepository.GetAllSubmodelsOptions{
			SemanticID: ref, Cursor: cursor, Extent: extent,
		})
	})
	for sm, err := range pages {
		if err != nil {
			return nil, fmt.Errorf("listing submodels with semantic ID %s: %w", semanticID, err)
		}
		result = append(result, sm)
	}
	return result, nil
}

// unavailable tells whether an error means that the repository can not be
// read now (no connection, a server error, DataLink's own identity refused),
// rather than that one submodel can not be used.
func unavailable(err error) bool {
	var status *client.HTTPError
	if errors.As(err, &status) {
		return status.StatusCode >= 500 || status.StatusCode == http.StatusUnauthorized
	}
	var unexpected *client.UnexpectedResponseError
	if errors.As(err, &unexpected) {
		return unexpected.StatusCode >= 500
	}
	return !errors.Is(err, client.ErrInvalidArgument)
}
