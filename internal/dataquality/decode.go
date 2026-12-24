// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dataquality

import (
	"strconv"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

// Collections are unordered. Consume each expected member once and reject
// unknown children, absent required fields and ambiguous or untyped values.
type members map[string]types.ISubmodelElement

type decoder struct{ invalid bool }

func (d *decoder) group(e types.ISubmodelElement, name string) members {
	if e == nil || e.ModelType() != types.ModelTypeSubmodelElementCollection || !semantic(e, name) || name == "Input" && e.IDShort() != nil {
		d.invalid = true
		return nil
	}
	m := members{}
	for _, child := range aasutil.Children(e) {
		key := aasutil.IDShort(child)
		if key == "" || m[key] != nil || !semantic(child, key) {
			d.invalid = true
		}
		m[key] = child
	}
	return m
}

func (m members) take(name string) types.ISubmodelElement {
	e := m[name]
	delete(m, name)
	return e
}

func (d *decoder) value(m members, name string, t types.DataTypeDefXSD) string {
	p, ok := m.take(name).(types.IProperty)
	if !ok || p.ModelType() != types.ModelTypeProperty || p.ValueType() != t || p.Value() == nil || p.ValueID() != nil {
		d.invalid = true
		return ""
	}
	return *p.Value()
}
func (d *decoder) text(m members, name string) string {
	return d.value(m, name, types.DataTypeDefXSDString)
}
func (d *decoder) flag(m members, name string) bool {
	v := d.value(m, name, types.DataTypeDefXSDBoolean)
	if v != "true" && v != "false" {
		d.invalid = true
	}
	return v == "true"
}
func (d *decoder) instant(m members, name string) time.Time {
	if m[name] == nil {
		return time.Time{}
	}
	v := d.value(m, name, types.DataTypeDefXSDDateTime)
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || t.IsZero() || t.UTC().Format(time.RFC3339Nano) != v {
		d.invalid = true
	}
	return t
}
func (d *decoder) limit(m members, name string) time.Duration {
	if m[name] == nil {
		return 0
	}
	v := d.value(m, name, types.DataTypeDefXSDLong)
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != v {
		d.invalid = true
	}
	return time.Duration(n)
}

func (d *decoder) observation(m members) Observation {
	o := Observation{Quality: d.text(m, "Quality"), Freshness: d.text(m, "Freshness"), ReceivedAt: d.instant(m, "ReceivedAt"), SourceTime: d.instant(m, "SourceTime"), EvaluatedAt: d.instant(m, "EvaluatedAt"), ValidUntil: d.instant(m, "ValidUntil")}
	if el := m.take("Inputs"); el != nil {
		list, ok := el.(types.ISubmodelElementList)
		if !ok || el.ModelType() != types.ModelTypeSubmodelElementList || list.TypeValueListElement() != types.AASSubmodelElementsSubmodelElementCollection || !list.OrderRelevantOrDefault() || !isConcept(list.SemanticIDListElement(), "Input") || len(list.Value()) == 0 || len(list.Value()) > maxInputs {
			d.invalid = true
			return o
		}
		for _, item := range list.Value() {
			v := d.group(item, "Input")
			o.Inputs = append(o.Inputs, Input{Quality: d.text(v, "Quality"), ReceivedAt: d.instant(v, "ReceivedAt"), SourceTime: d.instant(v, "SourceTime"), ServerTime: d.instant(v, "ServerTime"), MaxSilence: d.limit(v, "MaxSilenceNs"), MaxSourceAge: d.limit(v, "MaxSourceAgeNs")})
			if len(v) != 0 {
				d.invalid = true
			}
		}
	}
	if len(m) != 0 {
		d.invalid = true
	}
	return o
}

func (d *decoder) optional(m members, name string) *Observation {
	if m[name] == nil {
		return nil
	}
	o := d.observation(d.group(m.take(name), name))
	return &o
}

// Decode reads a Snapshot from the SDK-verified entry. No Record means
// provisioned but never published.
func (e Entry) Decode() (Snapshot, bool) {
	var d decoder
	root := d.group(e.Snapshot, "Snapshot")
	if d.invalid || len(root) != 1 || !fits(e.Snapshot) {
		return Snapshot{}, false
	}
	record := root["Record"]
	m := d.group(record, "Record")
	if d.invalid || d.value(m, "PropertyCount", types.DataTypeDefXSDInt) != strconv.Itoa(count(aasutil.Children(record))-1) {
		return Snapshot{}, false
	}
	policy := d.group(m.take("Policy"), "Policy")
	s := Snapshot{
		Target:    Address{Submodel: d.text(m, "TargetSubmodel"), Path: d.text(m, "TargetPath")},
		ValueType: d.text(m, "ValueType"), PublishedAt: d.instant(m, "PublishedAt"),
		RequireGood: d.flag(policy, "RequireGood"), MaxInputSkew: d.limit(policy, "MaxInputSkewNs"),
		SameValue: d.flag(m, "SameValue"), Current: d.observation(d.group(m.take("Current"), "Current")),
		LastUsable: d.optional(m, "LastUsable"), Pending: d.optional(m, "Pending"), Active: d.optional(m, "Active"), Failed: d.optional(m, "Failed"),
	}
	if m["Reason"] != nil {
		s.Reason = d.text(m, "Reason")
		if s.Reason == "" {
			d.invalid = true
		}
	}
	kind, ok := stringification.DataTypeDefXSDFromString(s.ValueType)
	if !ok {
		return Snapshot{}, false
	}
	if el := m.take("Written"); el != nil {
		w := d.group(el, "Written")
		s.Written = &Success{Value: d.value(w, "Value", kind), WrittenAt: d.instant(w, "WrittenAt"), Observation: d.observation(w)}
		if s.Written.WrittenAt.IsZero() {
			d.invalid = true
		}
	}
	return s, !d.invalid && len(m) == 0 && len(policy) == 0 && !s.PublishedAt.IsZero() && bounded(s)
}
