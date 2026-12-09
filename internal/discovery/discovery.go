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

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Plans lists the AIMC submodels of the repository and compiles them. It
// fails, rather than giving plans with findings, if the repository can not
// be read, so that an outage of the AAS server does not stop running plans.
func Plans(ctx context.Context, server client.Server, options plan.Options) ([]plan.Plan, error) {
	semanticID := types.NewReference(types.ReferenceTypesExternalReference, []types.IKey{
		types.NewKey(types.KeyTypesGlobalReference, aimc.SemanticID),
	})
	// The transformation is a Blob, whose value servers leave out unless
	// asked for it.
	withBlobs := types.ExtentWithBlobValue
	var aimcs []types.ISubmodel
	pages := client.All(func(cursor *string) (types.IGetSubmodelsResult, error) {
		return submodelrepository.GetAllSubmodels(ctx, server, &submodelrepository.GetAllSubmodelsOptions{
			SemanticID: semanticID, Cursor: cursor, Extent: &withBlobs,
		})
	})
	for sm, err := range pages {
		if err != nil {
			return nil, fmt.Errorf("listing AIMC submodels: %w", err)
		}
		aimcs = append(aimcs, sm)
	}

	cache := map[string]types.ISubmodel{}
	var unavailable error
	get := func(id string) (types.ISubmodel, error) {
		if sm, ok := cache[id]; ok {
			return sm, nil
		}
		sm, err := submodelrepository.GetSubmodelByID(ctx, server, id, nil)
		if err != nil {
			if !errors.Is(err, client.ErrNotFound) {
				unavailable = err
			}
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
			plans = append(plans, plan.Plan{ID: sm.ID(), AIMC: sm.ID(), Fingerprint: "invalid:" + sm.ID(), Findings: []string{err.Error()}})
			continue
		}
		plans = append(plans, compiled...)
	}
	if unavailable != nil {
		return nil, fmt.Errorf("reading submodels: %w", unavailable)
	}
	return plans, nil
}
