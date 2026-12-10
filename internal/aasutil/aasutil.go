// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package aasutil navigates submodels of aas-core3.2-golang: children by
// semantic ID or idShort, and model references to elements and idShort paths.
package aasutil

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
)

// SemanticID gives the value of the first key of the semantic ID, or "".
func SemanticID(element types.IHasSemantics) string {
	ref := element.SemanticID()
	if ref == nil || len(ref.Keys()) == 0 {
		return ""
	}
	return ref.Keys()[0].Value()
}

// IDShort gives the idShort, or "".
func IDShort(element types.IReferable) string {
	if element.IDShort() == nil {
		return ""
	}
	return *element.IDShort()
}

// Children gives the elements of a collection or a list, and nil for any
// other element.
func Children(element types.ISubmodelElement) []types.ISubmodelElement {
	if element == nil {
		return nil
	}
	// The two interfaces have the same methods, so a type switch can not
	// tell them apart.
	switch element.ModelType() {
	case types.ModelTypeSubmodelElementCollection:
		return element.(types.ISubmodelElementCollection).Value()
	case types.ModelTypeSubmodelElementList:
		return element.(types.ISubmodelElementList).Value()
	}
	return nil
}

// Child finds the child with the semantic ID, or else the one with the
// idShort. An empty semanticID or idShort is not matched.
func Child(children []types.ISubmodelElement, semanticID, idShort string) types.ISubmodelElement {
	if semanticID != "" {
		for _, c := range children {
			if SemanticID(c) == semanticID {
				return c
			}
		}
	}
	if idShort != "" {
		for _, c := range children {
			if IDShort(c) == idShort {
				return c
			}
		}
	}
	return nil
}

// PropertyValue gives the value of the Property child, or "".
func PropertyValue(children []types.ISubmodelElement, semanticID, idShort string) string {
	p, ok := Child(children, semanticID, idShort).(types.IProperty)
	if !ok || p.Value() == nil {
		return ""
	}
	return *p.Value()
}

// Target is where a model reference points: a submodel and the keys of the
// element in it.
type Target struct {
	SubmodelID string
	Keys       []types.IKey
}

// TargetOf splits a model reference to a submodel element. A leading key of
// the shell is skipped.
func TargetOf(ref types.IReference) (Target, error) {
	if ref == nil || ref.Type() != types.ReferenceTypesModelReference {
		return Target{}, fmt.Errorf("not a model reference")
	}
	keys := ref.Keys()
	if len(keys) > 0 && keys[0].Type() == types.KeyTypesAssetAdministrationShell {
		keys = keys[1:]
	}
	if len(keys) < 2 || keys[0].Type() != types.KeyTypesSubmodel {
		return Target{}, fmt.Errorf("does not point to an element of a submodel")
	}
	return Target{SubmodelID: keys[0].Value(), Keys: keys[1:]}, nil
}

// Path gives the idShort path of the target, such as "Power.Total" or
// "MappingConfigurations[1].Sources".
func (t Target) Path() string {
	var b strings.Builder
	for i, k := range t.Keys {
		switch {
		case i > 0 && t.Keys[i-1].Type() == types.KeyTypesSubmodelElementList:
			b.WriteString("[" + k.Value() + "]")
		case i > 0:
			b.WriteString("." + k.Value())
		default:
			b.WriteString(k.Value())
		}
	}
	return b.String()
}

// Resolve gives the element of the target in the submodel and its ancestors,
// outermost first.
func (t Target) Resolve(submodel types.ISubmodel) (types.ISubmodelElement, []types.ISubmodelElement, error) {
	children := submodel.SubmodelElements()
	var ancestors []types.ISubmodelElement
	var element types.ISubmodelElement
	for i, k := range t.Keys {
		element = nil
		if i > 0 && t.Keys[i-1].Type() == types.KeyTypesSubmodelElementList {
			if n, err := strconv.Atoi(k.Value()); err == nil && n >= 0 && n < len(children) {
				element = children[n]
			}
		} else {
			element = Child(children, "", k.Value())
		}
		if element == nil {
			return nil, nil, fmt.Errorf("no element %q in submodel %s", t.Path(), t.SubmodelID)
		}
		if i < len(t.Keys)-1 {
			ancestors = append(ancestors, element)
		}
		children = Children(element)
	}
	return element, ancestors, nil
}
