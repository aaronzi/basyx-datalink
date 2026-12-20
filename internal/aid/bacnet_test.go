// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"testing"
)

func TestBACnetForm(t *testing.T) {
	for _, tc := range []struct{ base, href, service, want string }{
		{"bacnet://1234", "/analog-input,1/present-value", "SubscribeCOV", "bacnet://hvac.local:47808/0,1/85"},
		{"bacnet://HVAC.local:47808", "bacnet://hvac.local/2,1/85/3", "ReadProperty", "bacnet://hvac.local:47808/2,1/85/3"},
		{"bacnet://.this", "/2,1/85", "", "bacnet://127.0.0.1:1234/2,1/85"},
		{"bacnet://h", "/2,1/87/4294967294", "", "bacnet://h:47808/2,1/87/4294967294"},
		{"bacnet://h", "/2,1/87/4294967295", "", ""},
		{"bacnet://999", "/0,1/85", "", ""},
		{"bacnet://h", "bacnet://other/0,1/85", "", ""},
		{"bacnet://h", "/1024,1/85", "", ""},
		{"bacnet://h", "/0,4194303/85", "", ""},
		{"bacnet://h", "/2,1/85?priority=1", "", ""},
		{"bacnet://h", "/2,1/85/1", "SubscribeCOV", ""},
		{"bacnet://h", "/2,1/77", "SubscribeCOV", ""},
		{"bacnet://h", "/2,1/85", "WriteProperty", ""},
	} {
		p := Property{Base: tc.base, Href: tc.href, Type: "number"}
		err := p.resolveBACnet([]types.ISubmodelElement{term("bacv_useService", tc.service)}, false)
		if err == nil {
			err = p.BindBACnet(map[string]string{"1234": "hvac.local", ".this": "127.0.0.1:1234"})
		}
		if (err == nil) != (tc.want != "") || err == nil && p.Href != tc.want {
			t.Errorf("%+v: %s %v", tc, p.Href, err)
		}
	}
}

func TestBACnetEnumWrite(t *testing.T) {
	entry := func(key, text string) types.ISubmodelElement {
		return collection("", term("bacv_hasProtocolVal", key), term("bacv_hasLogicalVal", text))
	}
	for _, tc := range []struct {
		key, text string
		valid     bool
	}{
		{"1", "true", true}, {"0", "true", false}, {"1", "0", false}, {"1", "invalid", false}, {"-1", "true", false},
	} {
		list := types.NewSubmodelElementList(types.AASSubmodelElementsSubmodelElementCollection)
		name := "bacv_hasValueMap"
		list.SetIDShort(&name)
		list.SetValue([]types.ISubmodelElement{entry("0", "false"), entry(tc.key, tc.text)})
		dt := collection("bacv_hasDataType", list)
		dt.SetSupplementalSemanticIDs([]types.IReference{types.NewReference(types.ReferenceTypesExternalReference, []types.IKey{types.NewKey(types.KeyTypesGlobalReference, bacnetID+"#Enumerated")})})
		p := Property{Base: "bacnet://host", Href: "/5,1/85", Type: "boolean"}
		err := p.resolveBACnet([]types.ISubmodelElement{term("bacv_useService", "WriteProperty"), dt}, true)
		if (err == nil) != tc.valid || err == nil && p.BACnet.Values[1] != true {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
