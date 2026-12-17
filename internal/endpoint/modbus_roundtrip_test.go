// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"encoding/binary"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// Every Modbus type with each byte and word order reads back what was written.
func TestModbusRoundTrip(t *testing.T) {
	cases := []struct {
		typ string
		q   uint16
		v   any
	}{{"short", 1, -2.0}, {"unsignedShort", 1, 65000.0}, {"int", 2, -70000.0}, {"unsignedInt", 2, 70000.0},
		{"long", 4, -1e15}, {"unsignedLong", 4, 1e15}, {"float", 2, 4.75}, {"double", 4, 1.1}, {"string", 3, "PM-2"},
		{"boolean", 1, true}, {"", 1, 513.0}, {"integer", 2, -5.0}, {"decimal", 4, 2.5}}
	for _, c := range cases {
		for _, sb := range []bool{false, true} {
			for _, sw := range []bool{false, true} {
				m := &aid.Modbus{Function: aid.WriteMultipleRegisters, Quantity: c.q, Type: c.typ, SwapBytes: sb, SwapWords: sw}
				regs, err := encodeModbus(m, c.v)
				if err != nil {
					t.Fatalf("%v: %v", c, err)
				}
				var data []byte
				for _, r := range regs {
					data = binary.BigEndian.AppendUint16(data, r)
				}
				got, err := decodeModbus(m, data)
				if err != nil || got != c.v {
					t.Errorf("%s bytes %v words %v: %v -> %v, %v", c.typ, sb, sw, c.v, got, err)
				}
			}
		}
	}
}
