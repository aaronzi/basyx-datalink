// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"strings"
	"testing"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
)

func term(idShort, value string) types.ISubmodelElement {
	p := types.NewProperty(types.DataTypeDefXSDString)
	p.SetIDShort(&idShort)
	p.SetValue(&value)
	return p
}

func TestResolveSNMP(t *testing.T) {
	nosec := map[string]string{"nosec_sc": "nosec"}
	cases := []struct {
		name, base, href string
		security         map[string]string
		version, pdu     string
		write            bool
		want             string // the Href, or the error
		community        string
	}{
		{"relative OID", "snmp://Switch.local", "1.3.6.1.2.1.1.5.0", nosec, "", "", false, "snmp://Switch.local:161/1.3.6.1.2.1.1.5.0", ""},
		{"leading dot and slash", "snmp://h:1161/", "/.1.3.6.1.2.1.1.5.0", nosec, "SNMPv1", "", false, "snmp://h:1161/1.3.6.1.2.1.1.5.0", ""},
		{"absolute href", "snmp://h", "snmp://h:161/1.3.6.1.2.1.1.5.0", nosec, "snmpv:SNMPv2c", "snmpv:GetRequestPDU", false, "snmp://h:161/1.3.6.1.2.1.1.5.0", ""},
		{"psk community", "snmp://h", "1.3.6.1.4.1.1.0", map[string]string{"psk_sc": "psk", "nosec_sc": "nosec"}, "", "SetRequestPDU", true, "snmp://h:161/1.3.6.1.4.1.1.0", "psk_sc"},
		{"other agent", "snmp://h", "snmp://other/1.3.6.1.2.1.1.5.0", nosec, "", "", false, "leaves the endpoint's base", ""},
		{"other port", "snmp://h", "snmp://h:162/1.3.6.1.2.1.1.5.0", nosec, "", "", false, "leaves the endpoint's base", ""},
		{"not an OID", "snmp://h", "sysName.0", nosec, "", "", false, "is not an OID", ""},
		{"one number", "snmp://h", "1", nosec, "", "", false, "is not an OID", ""},
		{"first arc above 2", "snmp://h", "4.1", nosec, "", "", false, "is not an OID", ""},
		{"second arc of 1 above 39", "snmp://h", "1.50.3", nosec, "", "", false, "is not an OID", ""},
		{"second arc of 2 above 39", "snmp://h", "2.999.1", nosec, "", "", false, "snmp://h:161/2.999.1", ""},
		{"signed", "snmp://h", "+1.3.6", nosec, "", "", false, "is not an OID", ""},
		{"second arc of 2 too large", "snmp://h", "2.4294967216.1", nosec, "", "", false, "is not an OID", ""},
		{"second arc of 2 at the limit", "snmp://h", "2.4294967215", nosec, "", "", false, "snmp://h:161/2.4294967215", ""},
		{"129 numbers", "snmp://h", "1.3" + strings.Repeat(".1", 127), nosec, "", "", false, "is not an OID", ""},
		{"128 numbers", "snmp://h", "1.3" + strings.Repeat(".1", 126), nosec, "", "", false, "snmp://h:161/1.3" + strings.Repeat(".1", 126), ""},
		{"empty", "snmp://h", "", nosec, "", "", false, "is not an OID", ""},
		{"SNMPv3", "snmp://h", "1.3.6.1.2.1.1.5.0", nosec, "SNMPv3", "", false, "SNMPv1 or SNMPv2c", ""},
		{"other scheme", "http://h", "1.3.6.1.2.1.1.5.0", nosec, "", "", false, "scheme http is not supported", ""},
		{"basic", "snmp://h", "1.3.6.1.2.1.1.5.0", map[string]string{"basic_sc": "basic"}, "", "", false, "SNMP takes psk", ""},
		{"two communities", "snmp://h", "1.3.6.1.2.1.1.5.0", map[string]string{"a_sc": "psk", "b_sc": "psk"}, "", "", false, "a_sc and b_sc", ""},
		{"read with SET", "snmp://h", "1.3.6.1.2.1.1.5.0", nosec, "", "SetRequestPDU", false, "is read with GetRequestPDU", ""},
		{"write with GET", "snmp://h", "1.3.6.1.2.1.1.5.0", nosec, "", "GetRequestPDU", true, "is written with SetRequestPDU", ""},
	}
	for _, c := range cases {
		p := &Property{Base: c.base, Href: c.href, Type: "string", Security: c.security}
		err := p.resolveSNMP([]types.ISubmodelElement{term("protocolVersion", c.version)}, []types.ISubmodelElement{term("snmpv_pduType", c.pdu)}, c.write)
		if c.want == "" || !strings.HasPrefix(c.want, "snmp://") {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: got %v, want %q", c.name, err, c.want)
			}
			continue
		}
		if err != nil || p.Href != c.want || p.SNMP.Community != c.community {
			t.Errorf("%s: got %q, %+v, %v", c.name, p.Href, p.SNMP, err)
		}
	}
	for typ, ok := range map[string]bool{"": true, "integer": true, "number": true, "string": true, "boolean": false, "object": false} {
		p := &Property{Base: "snmp://h", Href: "1.3.6.1.2.1.1.3.0", Type: typ, Security: nosec}
		if err := p.resolveSNMP(nil, nil, false); (err == nil) != ok {
			t.Errorf("type %q: %v", typ, err)
		}
	}
	p := &Property{Base: "snmp://h", Href: "1.3.6.1.2.1.1.3.0", Security: nosec}
	if err := p.resolveSNMP(nil, nil, false); err != nil || p.SNMP.Version != "2c" {
		t.Errorf("without protocolVersion: %+v, %v", p.SNMP, err)
	}
	// The form's snmpv_version comes before the endpoint's protocolVersion.
	p = &Property{Base: "snmp://h", Href: "1.3.6.1.2.1.1.3.0", Security: nosec}
	endpoint := []types.ISubmodelElement{term("protocolVersion", "SNMPv2c")}
	if err := p.resolveSNMP(endpoint, []types.ISubmodelElement{term("snmpv_version", "snmpv:SNMPv1")}, false); err != nil || p.SNMP.Version != "1" {
		t.Errorf("snmpv_version: %+v, %v", p.SNMP, err)
	}
	p = &Property{Base: "snmp://h", Href: "1.3.6.1.2.1.1.3.0", Security: nosec}
	if err := p.resolveSNMP(endpoint, []types.ISubmodelElement{term("snmpv_version", "SNMPv3")}, false); err == nil || !strings.Contains(err.Error(), "snmpv_version") {
		t.Errorf("snmpv_version SNMPv3: %v", err)
	}
}
