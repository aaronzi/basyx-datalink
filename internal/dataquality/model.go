// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package dataquality defines the provisional DataQuality 1.0 exchange format.
package dataquality

import (
	"strconv"
	"strings"

	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-aascw/aas-core3.2-golang/verification"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

// Namespace separates this proposal from identifiers assigned by IDTA.
const Namespace = "https://github.com/eclipse-basyx/basyx-datalink/semantics/DataQuality/1/0/"

// Address names a Property by its globally identified submodel and exact path.
type Address struct {
	Submodel string `json:"submodel" yaml:"submodel"`
	Path     string `json:"path" yaml:"path"`
}

// Entry pairs a static model reference with one mutable snapshot.
type Entry struct {
	Target   aasutil.Target
	Snapshot string
}

func semantic(e types.IHasSemantics, name string) bool {
	ref := e.SemanticID()
	return ref != nil && ref.Type() == types.ReferenceTypesExternalReference && len(ref.Keys()) == 1 && ref.Keys()[0].Type() == types.KeyTypesGlobalReference && ref.Keys()[0].Value() == Namespace+name
}

// Entries checks the closed 1.0 profile, including unique Property addresses.
// AASd-128 uses a position after a list, even if the child has an idShort.
func Entries(sm types.ISubmodel, id string) (map[string]Entry, bool) {
	if sm == nil || sm.ID() != id || sm.KindOrDefault() != types.ModellingKindInstance || !semantic(sm, "Submodel") || len(sm.SubmodelElements()) == 0 || verification.Verify(sm, func(*verification.VerificationError) bool { return true }) {
		return nil, false
	}
	entries := map[string]Entry{}
	seen := map[Address]bool{}
	for _, e := range sm.SubmodelElements() {
		name := aasutil.IDShort(e)
		children := aasutil.Children(e)
		if e.ModelType() != types.ModelTypeSubmodelElementCollection || !semantic(e, "Entry") || len(children) != 2 || name == "" {
			return nil, false
		}
		ref, ok := aasutil.Child(children, "", "Target").(types.IReferenceElement)
		if !ok || ref.ModelType() != types.ModelTypeReferenceElement || !semantic(ref, "Target") || ref.Value() == nil || len(ref.Value().Keys()) < 2 || ref.Value().Keys()[0].Type() != types.KeyTypesSubmodel {
			return nil, false
		}
		target, err := aasutil.TargetOf(ref.Value())
		if err != nil || !validKeys(target.Keys) {
			return nil, false
		}
		addr := Address{target.SubmodelID, target.Path()}
		if addr.Submodel == id || seen[addr] {
			return nil, false
		}
		seen[addr] = true
		p, ok := aasutil.Child(children, "", "Snapshot").(types.IProperty)
		if !ok || p.ModelType() != types.ModelTypeProperty || p.ValueType() != types.DataTypeDefXSDString || !semantic(p, "Snapshot") || p.ValueID() != nil {
			return nil, false
		}
		entry := Entry{Target: target}
		if p.Value() != nil {
			entry.Snapshot = *p.Value()
		}
		entries[name] = entry
	}
	return entries, true
}

func validKeys(keys []types.IKey) bool {
	for i, k := range keys {
		if i > 0 && keys[i-1].Type() == types.KeyTypesSubmodelElementList {
			n, err := strconv.Atoi(k.Value())
			if err != nil || n < 0 || strconv.Itoa(n) != k.Value() {
				return false
			}
		} else if !verification.MatchesIDShort(k.Value()) {
			return false
		}
		if i == len(keys)-1 {
			return k.Type() == types.KeyTypesProperty
		}
		if k.Type() != types.KeyTypesSubmodelElementCollection && k.Type() != types.KeyTypesSubmodelElementList {
			return false
		}
	}
	return false
}

// Resolve checks every concrete key against the addressed hierarchy.
func (e Entry) Resolve(sm types.ISubmodel, addr Address) (types.IProperty, bool) {
	t := e.Target
	if sm == nil || len(t.Keys) == 0 || t.SubmodelID != addr.Submodel || sm.ID() != addr.Submodel || t.Path() != addr.Path || sm.KindOrDefault() != types.ModellingKindInstance || semantic(sm, "Submodel") {
		return nil, false
	}
	// AASd-022. A first-match lookup cannot establish an unambiguous binding.
	if !verification.IDShortsAreUnique(sm.SubmodelElements()) {
		return nil, false
	}
	el, parents, err := t.Resolve(sm)
	if err != nil || el.ModelType() != types.ModelTypeProperty {
		return nil, false
	}
	for i, p := range parents {
		if !verification.IDShortsAreUnique(aasutil.Children(p)) ||
			stringification.MustKeyTypesToString(t.Keys[i].Type()) != stringification.MustModelTypeToString(p.ModelType()) {
			return nil, false
		}
	}
	return el.(types.IProperty), true
}

// CanonicalPath rejects ambiguous aliases such as a leading zero in an index.
func CanonicalPath(path string) bool {
	for _, part := range strings.Split(path, ".") {
		name, rest, _ := strings.Cut(part, "[")
		if !verification.MatchesIDShort(name) || part == name+"[" {
			return false
		}
		if rest == "" {
			continue
		}
		for _, s := range strings.Split(rest, "[") {
			digits, ok := strings.CutSuffix(s, "]")
			n, err := strconv.Atoi(digits)
			if !ok || err != nil || n < 0 || strconv.Itoa(n) != digits {
				return false
			}
		}
	}
	return true
}
