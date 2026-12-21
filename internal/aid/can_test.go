// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"testing"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
)

func TestCANRoutes(t *testing.T) {
	r := CANRoute{AID: "urn:a", Interface: "CAN", Bus: "vcan0", Href: "can://0x00123", Template: "AA000055"}
	if err := CheckCANRoutes([]CANRoute{r}); err != nil {
		t.Fatal(err)
	}
	for _, href := range []string{"can://0x20000000", "can://123", "can://0x1/x", "can://0x1?", "can://0x-2"} {
		if _, err := canID(href); err == nil {
			t.Error(href)
		}
	}
	for _, change := range []func(*CANRoute){
		func(x *CANRoute) { x.Bus = "can@0" },
		func(x *CANRoute) { x.ByteOrder = "native" },
		func(x *CANRoute) { x.Template = "AB1" },
		func(x *CANRoute) { x.Template = "001122334455667788"; x.FD = true },
		func(x *CANRoute) { x.Template = "00112233445566778899aabb" },
	} {
		bad := r
		change(&bad)
		if CheckCANRoutes([]CANRoute{bad}) == nil {
			t.Error(bad)
		}
	}
	alias := r
	alias.Href = "can://0x123"
	if CheckCANRoutes([]CANRoute{alias, r}) == nil {
		t.Fatal("duplicate CAN routes")
	}
	p := Property{Type: "number", AIDSubmodelID: r.AID, Interface: r.Interface, Href: alias.Href}
	if err := p.resolveCAN([]types.ISubmodelElement{term("canv_offset", "1"), term("canv_length", "2"), term("canv_valueOffset", "-50")}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := p.BindCAN([]CANRoute{r}, true); err != nil || p.CAN.Shift != -50 || p.CAN.FrameKey() != "can://vcan0/standard/0x123" {
		t.Fatal(p.CAN, err)
	}
	r.Template = "AA00"
	if p.BindCAN([]CANRoute{r}, true) == nil || p.BindCAN([]CANRoute{r}, false) != nil {
		t.Fatal("short template")
	}
	if p.BindCAN(nil, false) == nil {
		t.Fatal("unconfigured bus")
	}
}

func TestCANSignalBounds(t *testing.T) {
	for _, tc := range []struct{ offset, size, shift, typ string }{
		{"63", "2", "", "number"}, {"0", "0", "", "number"}, {"1", "9", "", "number"}, {"0", "2", "NaN", "number"},
		{"0", "2", "0.1", "integer"}, {"0", "1", "1", "boolean"}, {"0", "1", "", "string"},
	} {
		p := Property{Type: tc.typ, Href: "can://0x1fffffff"}
		if err := p.resolveCAN([]types.ISubmodelElement{term("canv_offset", tc.offset), term("canv_length", tc.size), term("canv_valueOffset", tc.shift)}, nil, nil); err == nil {
			t.Error(tc)
		}
	}
}

func TestCANGateway(t *testing.T) {
	for _, addr := range []string{"x", "tcp://host:29536", "x:65536", "x:0", ":29536", "user@x:29536", "x:29536/can0", "x?a:5", "x%31:3", " bad:123"} {
		if validGateway(addr) {
			t.Errorf("accepted %q", addr)
		}
	}
	for _, addr := range []string{"can.local:29536", "[::1]:29536", "10.0.2.1:7777"} {
		if !validGateway(addr) {
			t.Errorf("rejected %q", addr)
		}
	}
}

func TestCANPayloadMapping(t *testing.T) {
	sm := types.NewSubmodel("sm")
	signal := collection("State")
	top := collection("Frame", term("type", "object"), collection("properties", signal, collection("Count")))
	sm.SetSubmodelElements([]types.ISubmodelElement{collection("CAN", collection("InteractionMetadata", collection("properties", top)))})
	entry := func(id, name string) types.ISubmodelElement {
		return collection("", term("canv_offset", "2"), term("canv_length", "1"),
			referenceTo("canv_referenceToProperty", id, "CAN", "InteractionMetadata", "properties", "Frame", "properties", name),
			collection("canv_enumeratedValues", collection("", term("canv_encodedPayload", "2"), term("canv_decodedPayload", "Ready"))))
	}
	p := Property{Definition: top, Href: "can://0xABC", Type: "string", Keys: []string{"State"}}
	resolve := func(entries ...types.ISubmodelElement) error {
		return p.resolveCAN([]types.ISubmodelElement{collection("canv_payloadMapping", entries...)}, sm, signal)
	}
	good := entry("sm", "State")
	if err := resolve(entry("sm", "Count"), good); err != nil || p.CAN.Labels[2] != "Ready" || p.CAN.Offset != 2 {
		t.Fatal(err, p.CAN)
	}
	if resolve(good, good) == nil || resolve(entry("other", "State")) == nil || resolve(entry("sm", "Count")) == nil || resolve(entry("sm", "Missing")) == nil {
		t.Fatal("accepted duplicate, foreign or missing reference")
	}
}
