// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"testing"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
)

func TestENIPAddress(t *testing.T) {
	for _, tc := range []struct{ base, slot, tag, class, instance, attr, typ, property, want string }{
		{"enip://PLC/", "0", "Program:Main.Speed[1].PV", "", "", "", "REAL", "number", "enip://plc:44818/1/0/tag/program:main.speed[1].pv"},
		{"enip://PLC", "", "pRoGrAm:K.Speed", "", "", "", "REAL", "number", "enip://plc:44818/direct/tag/program:k.speed"},
		{"enip://PLC", "", "Program:K.Speed", "", "", "", "REAL", "number", ""},
		{"enip://PLC", "", "Program:ſ.Speed", "", "", "", "REAL", "number", ""},
		{"enip://[::1]:45000", "", "", "0100", "1", "005", "DINT", "integer", "enip://[::1]:45000/direct/attribute/100/1/5"},
		{"enip://plc", "255", "", "1", "0", "1", "BOOL", "boolean", "enip://plc:44818/1/255/attribute/1/0/1"},
		{"enip://plc", "256", "Speed", "", "", "", "INT", "integer", ""},
		{"enip://plc", "", "Speed", "1", "1", "1", "REAL", "number", ""},
		{"enip://plc", "", "", "1", "1", "", "INT", "integer", ""},
		{"enip://plc", "", "", "1", "4294967296", "2", "INT", "integer", ""},
		{"enip://plc", "", "", "1", "1", "0", "INT", "integer", ""},
		{"enip://plc", "", "Speed[01]", "", "", "", "DINT", "integer", ""},
		{"enip://plc", "", "Speed[4294967296]", "", "", "", "DINT", "integer", ""},
		{"enip://plc", "", "Speed.1", "", "", "", "BOOL", "boolean", ""},
		{"enip://plc", "", "Temp", "", "", "", "REAL", "integer", ""},
		{"enip://plc", "", "Temp", "", "", "", "BAD", "integer", ""},
		{"enip://user@plc", "", "Temp", "", "", "", "INT", "integer", ""},
		{"enip://plc/path", "", "Temp", "", "", "", "INT", "integer", ""},
		{"enip://plc:65536", "", "Temp", "", "", "", "INT", "integer", ""},
	} {
		p := Property{Base: tc.base, Type: tc.property}
		err := p.resolveENIP([]types.ISubmodelElement{term("enip_slot", tc.slot)}, []types.ISubmodelElement{
			term("enip_tag", tc.tag), term("enip_class", tc.class), term("enip_instance", tc.instance), term("enip_attribute", tc.attr), term("enip_type", tc.typ)})
		if (err == nil) != (tc.want != "") || p.Href != tc.want {
			t.Errorf("%+v: %q, %v", tc, p.Href, err)
		}
	}
}
