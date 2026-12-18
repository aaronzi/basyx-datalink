// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"reflect"
	"strings"
	"testing"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
)

func collection(idShort string, children ...types.ISubmodelElement) types.ISubmodelElement {
	c := types.NewSubmodelElementCollection()
	c.SetIDShort(&idShort)
	c.SetValue(children)
	return c
}

func referenceTo(idShort string, keys ...string) types.ISubmodelElement {
	var k []types.IKey
	for i, v := range keys {
		typ := types.KeyTypesSubmodelElementCollection
		if i == 0 {
			typ = types.KeyTypesSubmodel
		}
		k = append(k, types.NewKey(typ, v))
	}
	r := types.NewReferenceElement()
	r.SetIDShort(&idShort)
	r.SetValue(types.NewReference(types.ReferenceTypesModelReference, k))
	return r
}

func TestResolveIOLink(t *testing.T) {
	cases := []struct {
		name, base, href string
		terms            map[string]string
		write            bool
		want             string // the Href, or the error
	}{
		{"device", "iolink.http://192.168.0.55", "/iolink/v1/devices/Motor_1", map[string]string{"iolv_type": "UInteger16"}, false,
			"http://192.168.0.55/iolink/v1/devices/Motor_1/processdata/getdata/value?format=byteArray"},
		{"device write", "iolink.https://m:8443/", "/iolink/v1/devices/master1port2", map[string]string{"iolv_type": "uint8", "iolv_accessRights": "W", "iolv_method": "POST"}, true,
			"https://m:8443/iolink/v1/devices/master1port2/processdata/value"},
		{"process data path", "iolink.http://m", "/iolink/v1/devices/d/processdata/getdata/value", map[string]string{"iolv_type": "int16"}, false,
			"http://m/iolink/v1/devices/d/processdata/getdata/value?format=byteArray"},
		{"parameter", "iolink.http://m", "iolink/v1/devices/d/parameters/16/value", map[string]string{"iolv_type": "StringT", "iolv_accessRights": "RW"}, false,
			"http://m/iolink/v1/devices/d/parameters/16/value?format=byteArray"},
		{"subindex write", "iolink.http://m", "/iolink/v2/devices/d/parameters/60/subindices/2", map[string]string{"iolv_type": "uint16", "iolv_accessRights": "rw"}, true,
			"http://m/iolink/v2/devices/d/parameters/60/subindices/2/value"},
		{"absolute href", "iolink.http://m", "iolink.http://m/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8"}, false,
			"http://m/iolink/v1/devices/d/processdata/getdata/value?format=byteArray"},
		{"other master", "iolink.http://m", "iolink.http://other/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8"}, false, "leaves the endpoint's base"},
		{"other scheme", "iolink.http://m", "http://m/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8"}, false, "leaves the endpoint's base"},
		{"query", "iolink.http://m", "/iolink/v1/devices/d?format=iodd", map[string]string{"iolv_type": "uint8"}, false, "sets the query itself"},
		{"profinet", "iolink.profinet://m", "2/98/?api=19969", map[string]string{"iolv_type": "uint8"}, false, "PROFINET is not supported"},
		{"no device", "iolink.http://m", "/iolink/v1/masters/1", map[string]string{"iolv_type": "uint8"}, false, "names no device"},
		{"no href", "iolink.http://m", "", map[string]string{"iolv_type": "uint8"}, false, "names no device"},
		{"read with POST", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8", "iolv_method": "POST"}, false, "is read with GET"},
		{"IODD read only", "iolink.http://m", "/iolink/v1/devices/d/parameters/16", map[string]string{"iolv_type": "uint8", "iolv_accessRights": "ro"}, false,
			"http://m/iolink/v1/devices/d/parameters/16/value?format=byteArray"},
		{"IODD write only", "iolink.http://m", "/iolink/v1/devices/d/parameters/2", map[string]string{"iolv_type": "uint8", "iolv_accessRights": "wo"}, true,
			"http://m/iolink/v1/devices/d/parameters/2/value"},
		{"IODD read only write", "iolink.http://m", "/iolink/v1/devices/d/parameters/16", map[string]string{"iolv_type": "uint8", "iolv_accessRights": "ro"}, true, "needs W, WO or RW"},
		{"write read only", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8"}, true, "needs W, WO or RW"},
		{"read write only", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8", "iolv_accessRights": "W"}, false, "can not be read"},
		{"no type", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{}, false, "iolv_type is needed"},
		{"unknown type", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "Float64"}, false, "not supported"},
		{"complex", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "complex"}, false, "read the nested properties"},
		{"length of type", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "float32", "iolv_byteLength": "2"}, false, "does not fit"},
		{"float bits", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "float32", "iolv_bitLength": "3"}, false, "can not be read from bits"},
		{"bit offset alone", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8", "iolv_bitOffset": "3"}, false, "needs iolv_bitLength"},
		{"bits beyond the type", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8", "iolv_bitOffset": "6", "iolv_bitLength": "4"}, false, "do not fit"},
		{"bits beyond the length", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "UIntegerT", "iolv_byteLength": "1", "iolv_bitLength": "12"}, false, "do not fit"},
		{"boolean beyond the length", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "BooleanT", "iolv_byteLength": "1", "iolv_bitOffset": "9"}, false, "do not fit"},
		{"over 64 bits", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "UIntegerT", "iolv_bitLength": "72"}, false, "at most 64 bits"},
		{"boolean for integer", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "BooleanT"}, false, "decodes to a boolean, not to a value of type integer"},
		{"open integer", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "UIntegerT"}, false, "needs iolv_bitLength"},
		{"negative offset", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8", "iolv_byteOffset": "-1"}, false, "not a byte or bit count"},
		{"write part", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "uint8", "iolv_accessRights": "RW", "iolv_byteOffset": "1"}, true, "inside a larger payload"},
		{"write first bit", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "BooleanT", "iolv_accessRights": "W", "iolv_bitOffset": "0"}, true, "inside a larger payload"},
		{"write bits", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "UIntegerT", "iolv_accessRights": "W", "iolv_bitLength": "12"}, true, "inside a larger payload"},
		{"write 16 bits", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "UIntegerT", "iolv_accessRights": "W", "iolv_bitOffset": "0", "iolv_bitLength": "16"}, true, "inside a larger payload"},
		{"write whole bytes", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "UIntegerT", "iolv_accessRights": "W", "iolv_byteLength": "2"}, true,
			"http://m/iolink/v1/devices/d/processdata/value"},
		{"byte offset of open length", "iolink.http://m", "/iolink/v1/devices/d", map[string]string{"iolv_type": "BooleanT", "iolv_byteOffset": "1", "iolv_bitOffset": "3"}, false, "needs iolv_byteLength"},
	}
	for _, c := range cases {
		var form []types.ISubmodelElement // with a property of type integer, string for StringT
		for k, v := range c.terms {
			form = append(form, term(k, v))
		}
		p := &Property{Base: c.base, Href: c.href, Type: "integer"}
		if c.terms["iolv_type"] == "StringT" {
			p.Type = "string"
		}
		err := p.resolveIOLink(form, nil, nil, c.write)
		if !strings.Contains(c.want, "://") {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: got %v, want %q", c.name, err, c.want)
			}
			continue
		}
		if err != nil || p.Href != c.want {
			t.Errorf("%s: got %q, %v", c.name, p.Href, err)
		} else if command := c.name == "IODD write only"; p.IOLink.Command != command {
			t.Errorf("%s: command %v", c.name, p.IOLink.Command)
		}
	}
}

func TestIOLinkField(t *testing.T) {
	enum := collection("iolv_enumeratedValues",
		collection("e0", term("iolv_encodedPayload", "0"), term("iolv_decodedPayload", "Stopped")),
		collection("e1", term("iolv_encodedPayload", "0x1"), term("iolv_decodedPayload", "Running")),
		collection("e10", term("iolv_encodedPayload", "010"), term("iolv_decodedPayload", "Fault")))
	f, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "UIntegerT"), term("iolv_bitOffset", "4"), term("iolv_bitLength", "2"), enum})
	want := IOLinkField{Kind: "uint", BitOffset: 4, BitLength: 2, Enum: map[int64]string{0: "Stopped", 1: "Running", 10: "Fault"}}
	if err != nil || !reflect.DeepEqual(f, want) {
		t.Errorf("got %+v, %v", f, err)
	}
	for _, offset := range []string{"0", "7"} {
		if f, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "BooleanT"), term("iolv_bitOffset", offset)}); err != nil || f.BitLength != 1 {
			t.Errorf("boolean bit %s: %+v, %v", offset, f, err)
		}
	}
	if _, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "uint8"), term("iolv_bitOffset", "0")}); err == nil {
		t.Error("iolv_bitOffset 0 without iolv_bitLength is accepted")
	}
	twice := collection("iolv_enumeratedValues",
		collection("a", term("iolv_encodedPayload", "0"), term("iolv_decodedPayload", "Off")),
		collection("b", term("iolv_encodedPayload", "2"), term("iolv_decodedPayload", "Off")))
	if _, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "uint8"), twice}); err == nil || !strings.Contains(err.Error(), "both mean") {
		t.Errorf("one text twice: %v", err)
	}
	twice = collection("iolv_enumeratedValues",
		collection("a", term("iolv_encodedPayload", "1"), term("iolv_decodedPayload", "On")),
		collection("b", term("iolv_encodedPayload", "1"), term("iolv_decodedPayload", "Off")))
	if _, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "uint8"), twice}); err == nil || !strings.Contains(err.Error(), "means both") {
		t.Errorf("one number twice: %v", err)
	}
	if _, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "BooleanT"), term("iolv_byteLength", "9")}); err == nil {
		t.Error("a boolean of 9 bytes is accepted")
	}
	if f, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "BooleanT"), term("iolv_byteLength", "32"), term("iolv_bitOffset", "200")}); err != nil || f.BitLength != 1 {
		t.Errorf("one bit of 32 bytes: %+v, %v", f, err)
	}
	if _, err := iolinkField([]types.ISubmodelElement{term("iolv_type", "float32"), enum}); err == nil {
		t.Error("enumerated values of a float32 are accepted")
	}
}

// TestIOLinkPayloadMapping: a nested property takes its place in the
// payload from the form's iolv_payloadMapping, as in the AID's example,
// whose references name another interface.
func TestIOLinkPayloadMapping(t *testing.T) {
	entry := func(nested, offset string) types.ISubmodelElement {
		return collection("", term("iolv_type", "float32"), term("iolv_byteLength", "4"), term("iolv_byteOffset", offset),
			referenceTo("iolv_referenceToProperty", "sm", "InterfaceIOLINK_OVER_PROFINET", "InteractionMetadata", "properties", "MotorVoltage", "properties", nested))
	}
	form := []types.ISubmodelElement{term("iolv_type", "complex"), term("iolv_byteLength", "16"),
		collection("iolv_payloadMapping", entry("Voltage_L1_N", "0"), entry("Voltage_L2_N", "4"))}
	ancestors := []types.ISubmodelElement{collection("InterfaceIOLINK_OVER_REST"), collection("InteractionMetadata"), collection("properties"),
		collection("MotorVoltage"), collection("properties")}

	p := &Property{Base: "iolink.http://m", Href: "/iolink/v1/devices/Motor_1", Type: "number", Keys: []string{"Voltage_L2_N"}}
	if err := p.resolveIOLink(form, ancestors, collection("Voltage_L2_N"), false); err != nil ||
		p.IOLink.Kind != "float32" || p.IOLink.ByteOffset != 4 || p.IOLink.Parameter {
		t.Errorf("got %+v, %v", p.IOLink, err)
	}
	p = &Property{Base: "iolink.http://m", Href: "/iolink/v1/devices/Motor_1", Type: "number", Keys: []string{"Voltage_L3_N"}}
	if err := p.resolveIOLink(form, ancestors, collection("Voltage_L3_N"), false); err == nil || !strings.Contains(err.Error(), "MotorVoltage/properties/Voltage_L3_N") {
		t.Errorf("unmapped nested property: %v", err)
	}
}

func TestIOLinkPropertyType(t *testing.T) {
	for _, c := range []struct {
		iolvType, typ string
		ok            bool
	}{
		{"uint8", "integer", true}, {"float32", "number", true}, {"int16", "", true},
		{"uint8", "boolean", false}, {"uint8", "string", false},
		{"BooleanT", "boolean", true}, {"BooleanT", "integer", false},
		{"StringT", "string", true}, {"StringT", "number", false},
	} {
		p := &Property{Base: "iolink.http://m", Href: "/iolink/v1/devices/d", Type: c.typ}
		if err := p.resolveIOLink([]types.ISubmodelElement{term("iolv_type", c.iolvType)}, nil, nil, false); (err == nil) != c.ok {
			t.Errorf("%s as %q: %v", c.iolvType, c.typ, err)
		}
	}
}
