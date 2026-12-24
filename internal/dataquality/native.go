// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dataquality

import (
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-aascw/aas-core3.2-golang/verification"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

const (
	maxInputs      = 64
	maxRecordBytes = 256 << 10
	maxModelBytes  = 4 << 20
)

func concept(name string) types.IReference {
	return types.NewReference(types.ReferenceTypesExternalReference, []types.IKey{types.NewKey(types.KeyTypesGlobalReference, Namespace+name)})
}

func collection(name string, children ...types.ISubmodelElement) *types.SubmodelElementCollection {
	c := types.NewSubmodelElementCollection()
	c.SetSemanticID(concept(name))
	if name != "Input" {
		c.SetIDShort(&name)
	}
	c.SetValue(children)
	return c
}

func property(name string, kind types.DataTypeDefXSD, value string) types.IProperty {
	p := types.NewProperty(kind)
	p.SetIDShort(&name)
	p.SetSemanticID(concept(name))
	p.SetValue(&value)
	return p
}

type fields []types.ISubmodelElement

func (f *fields) text(name, v string) {
	*f = append(*f, property(name, types.DataTypeDefXSDString, v))
}
func (f *fields) instant(name string, v time.Time) {
	if !v.IsZero() {
		*f = append(*f, property(name, types.DataTypeDefXSDDateTime, v.UTC().Format(time.RFC3339Nano)))
	}
}
func (f *fields) limit(name string, d time.Duration) {
	if d != 0 {
		*f = append(*f, property(name, types.DataTypeDefXSDLong, strconv.FormatInt(int64(d), 10)))
	}
}

func observation(o Observation) fields {
	var f fields
	f.text("Quality", o.Quality)
	f.text("Freshness", o.Freshness)
	f.instant("ReceivedAt", o.ReceivedAt)
	f.instant("SourceTime", o.SourceTime)
	f.instant("EvaluatedAt", o.EvaluatedAt)
	f.instant("ValidUntil", o.ValidUntil)
	if len(o.Inputs) > 0 {
		list := types.NewSubmodelElementList(types.AASSubmodelElementsSubmodelElementCollection)
		list.SetIDShort(new("Inputs"))
		list.SetSemanticID(concept("Inputs"))
		list.SetSemanticIDListElement(concept("Input"))
		var items fields
		for _, in := range o.Inputs {
			var v fields
			v.text("Quality", in.Quality)
			v.instant("ReceivedAt", in.ReceivedAt)
			v.instant("SourceTime", in.SourceTime)
			v.instant("ServerTime", in.ServerTime)
			v.limit("MaxSilenceNs", in.MaxSilence)
			v.limit("MaxSourceAgeNs", in.MaxSourceAge)
			items = append(items, collection("Input", v...))
		}
		list.SetValue(items)
		f = append(f, list)
	}
	return f
}

// Element encodes the complete publisher-owned subtree. The provisioned
// Snapshot is empty until the first Record replaces it.
func (s Snapshot) Element() (types.ISubmodelElementCollection, bool) {
	kind, ok := stringification.DataTypeDefXSDFromString(s.ValueType)
	if !ok || s.PublishedAt.IsZero() || !bounded(s) {
		return nil, false
	}
	var f fields
	f.text("TargetSubmodel", s.Target.Submodel)
	f.text("TargetPath", s.Target.Path)
	f.text("ValueType", s.ValueType)
	f.instant("PublishedAt", s.PublishedAt)
	policy := fields{property("RequireGood", types.DataTypeDefXSDBoolean, strconv.FormatBool(s.RequireGood))}
	policy.limit("MaxInputSkewNs", s.MaxInputSkew)
	f = append(f, collection("Policy", policy...), property("SameValue", types.DataTypeDefXSDBoolean, strconv.FormatBool(s.SameValue)))
	if s.Reason != "" {
		f.text("Reason", s.Reason)
	}
	f = append(f, collection("Current", observation(s.Current)...))
	for _, role := range []struct {
		name string
		o    *Observation
	}{{"LastUsable", s.LastUsable}, {"Pending", s.Pending}, {"Active", s.Active}, {"Failed", s.Failed}} {
		if role.o != nil {
			f = append(f, collection(role.name, observation(*role.o)...))
		}
	}
	if w := s.Written; w != nil {
		v := observation(w.Observation)
		v.instant("WrittenAt", w.WrittenAt)
		v = append(v, property("Value", kind, w.Value))
		f = append(f, collection("Written", v...))
	}
	f = append(f, property("PropertyCount", types.DataTypeDefXSDInt, strconv.Itoa(count(f))))
	c := collection("Snapshot", collection("Record", f...))
	if verification.Verify(c, func(*verification.VerificationError) bool { return true }) || !fits(c) {
		return nil, false
	}
	return c, true
}

func bounded(s Snapshot) bool {
	for _, o := range []*Observation{&s.Current, s.LastUsable, s.Pending, s.Active, s.Failed} {
		if o != nil && len(o.Inputs) > maxInputs {
			return false
		}
	}
	w := s.Written
	return w == nil || len(w.Inputs) <= maxInputs && len(w.Value) <= 65536 && utf8.ValidString(w.Value)
}

func encodedSize(c types.IClass) int {
	obj, err := jsonization.ToJsonable(c)
	if err != nil {
		return -1
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return -1
	}
	return len(data)
}

func fits(c types.ISubmodelElementCollection) bool {
	size := encodedSize(c)
	return size >= 0 && size <= maxRecordBytes
}

// FitsReplacement checks the projected compact model. Leave headroom for
// server formatting and normalized values. The response cap still applies.
func (e Entry) FitsReplacement(sm types.ISubmodel, next types.ISubmodelElementCollection) bool {
	total, oldSize, newSize := encodedSize(sm), encodedSize(e.Snapshot), encodedSize(next)
	return total >= 0 && oldSize >= 0 && newSize >= 0 && (newSize <= oldSize || total-oldSize+newSize <= maxModelBytes-(64<<10))
}

// Check the number of visible Properties so a filtered optional member
// (e.g. Failed or a tighter source limit) cannot silently disappear.
func count(elements []types.ISubmodelElement) int {
	n := 0
	for _, e := range elements {
		if e.ModelType() == types.ModelTypeProperty {
			n++
		} else {
			n += count(aasutil.Children(e))
		}
	}
	return n
}
