// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aimc

import (
	"testing"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
)

// A Sinks list without orderRelevant is ordered, the metamodel's default.
func TestSinksOrderDefault(t *testing.T) {
	idShort := "Sinks"
	list := types.NewSubmodelElementList(types.AASSubmodelElementsSubmodelElementCollection)
	list.SetIDShort(&idShort)
	c := types.NewSubmodelElementCollection()
	c.SetValue([]types.ISubmodelElement{list})
	if !ParseMapping(0, c).Ordered {
		t.Error("not ordered")
	}
	no := false
	list.SetOrderRelevant(&no)
	if ParseMapping(0, c).Ordered {
		t.Error("ordered with orderRelevant false")
	}
}
