// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"testing"
)

func TestS7Address(t *testing.T) {
	for _, tc := range []struct{ base, area, db, offset, bit, typ, length, property, want string }{
		{"s7://PLC", "DB", "003", "04", "0", "BOOL", "", "boolean", "s7://plc:102/0/1/DB3/4.0"},
		{"s7://[::1]:1102", "M", "", "8", "", "STRING", "254", "string", "s7://[::1]:1102/0/1/M/8"},
		{"s7://plc:102", "Q", "", "2", "", "WORD", "", "integer", "s7://plc:102/0/1/Q/2"},
		{"s7://plc", "I", "", "0", "7", "BOOL", "", "boolean", "s7://plc:102/0/1/I/0.7"},
		{"s7://plc", "DB", "", "0", "", "INT", "", "integer", ""},
		{"s7://plc", "DB", "65536", "0", "", "INT", "", "integer", ""},
		{"s7://plc", "M", "1", "0", "", "INT", "", "integer", ""},
		{"s7://plc", "M", "", "2097151", "", "INT", "", "integer", ""},
		{"s7://plc", "M", "", "0", "8", "BOOL", "", "boolean", ""},
		{"s7://plc", "M", "", "0", "", "BOOL", "", "boolean", ""},
		{"s7://plc", "M", "", "0", "1", "INT", "", "integer", ""},
		{"s7://plc", "M", "", "0", "", "STRING", "255", "string", ""},
		{"s7://plc", "M", "", "0", "", "REAL", "", "boolean", ""},
		{"s7://plc", "M", "", "0", "", "TIMER", "", "integer", ""},
		{"s7://plc:0", "M", "", "0", "", "INT", "", "integer", ""},
		{"s7://user@plc", "M", "", "0", "", "INT", "", "integer", ""},
		{"s7://plc/path", "M", "", "0", "", "INT", "", "integer", ""},
	} {
		p := Property{Base: tc.base, Type: tc.property}
		err := p.resolveS7([]types.ISubmodelElement{term("s7_rack", "0"), term("s7_slot", "1")}, []types.ISubmodelElement{
			term("s7_area", tc.area), term("s7_db", tc.db), term("s7_offset", tc.offset), term("s7_type", tc.typ), term("s7_bit", tc.bit), term("s7_length", tc.length)})
		if (err == nil) != (tc.want != "") || p.Href != tc.want {
			t.Errorf("%+v: %q, %v", tc, p.Href, err)
		}
	}
}
