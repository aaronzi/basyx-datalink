// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan_test

import (
	"strings"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// toSNMP makes the demo's Modbus interface an SNMP one, at agent
// switch.local, whose properties have the OIDs 1.3.6.1.4.1.1.<n>.0.
func toSNMP(env map[string]any) {
	itf := dig(env, "submodels", 0, "submodelElements", "InterfaceMODBUS").(map[string]any)
	key := dig(itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)
	key["value"] = "https://admin-shell.io/idta/AssetInterfacesDescription/1/2/SNMP"
	set(endpoint(env, "InterfaceMODBUS"), "base", "snmp://switch.local")
	set(endpoint(env, "InterfaceMODBUS"), "protocolVersion", "SNMPv1")
	for i, p := range []string{"current_l1", "current_l2", "current_l3", "frequency"} {
		set(forms(env, "InterfaceMODBUS", p), "href", ".1.3.6.1.4.1.1."+string(rune('1'+i))+".0")
	}
}

func TestSNMPSources(t *testing.T) {
	plans := edited(t, toSNMP)
	p := plans[2]
	if len(p.Findings) != 0 {
		t.Fatal(p.Findings)
	}
	src := p.Sources[0]
	want := aid.SNMP{Host: "switch.local:161", OID: "1.3.6.1.4.1.1.1.0", Version: "1"}
	if d := src.Device; d.Binding != aid.BindingSNMP || *d.SNMP != want || d.Href != "snmp://switch.local:161/1.3.6.1.4.1.1.1.0" || src.Interval == 0 {
		t.Fatalf("%+v %+v", src, src.Device.SNMP)
	}
}

func TestSNMPSink(t *testing.T) {
	allow := plan.WriteAllow{AID: aidID, Interface: "InterfaceMODBUS", Origin: "snmp://switch.local:161", From: []string{operationalID}}
	plans := compileWrites(t, writeOptions(allow), func(env map[string]any) {
		toSNMP(env)
		set(forms(env, "InterfaceMODBUS", "current_l1"), "snmpv_pduType", "snmpv:SetRequestPDU")
		m := reverse(env, 0, false)
		sink := dig(m, "value", "Sinks", "value", 0, "value", "Sink", "value").(map[string]any)
		keys := sink["keys"].([]any)
		keys[1].(map[string]any)["value"] = "InterfaceMODBUS"
		keys[len(keys)-1].(map[string]any)["value"] = "current_l1"
		for _, list := range []string{"Sinks", "Sources"} {
			l := dig(m, "value", list).(map[string]any)
			l["value"] = l["value"].([]any)[:1]
		}
	})
	p := plans[0]
	if len(p.Findings) != 0 {
		t.Fatal(p.Findings)
	}
	d := p.Sinks[0].Device
	if d.SNMP == nil || d.SNMP.OID != "1.3.6.1.4.1.1.1.0" || plan.DeviceOrigin(d) != "snmp://switch.local" {
		t.Fatalf("%+v %+v", d, d.SNMP)
	}

	// A form that reads only can not be a sink.
	plans = compileWrites(t, writeOptions(allow), func(env map[string]any) {
		toSNMP(env)
		set(forms(env, "InterfaceMODBUS", "current_l2"), "snmpv_pduType", "GetRequestPDU")
		m := reverse(env, 0, false)
		sink := dig(m, "value", "Sinks", "value", 0, "value", "Sink", "value").(map[string]any)
		keys := sink["keys"].([]any)
		keys[1].(map[string]any)["value"] = "InterfaceMODBUS"
		keys[len(keys)-1].(map[string]any)["value"] = "current_l2"
	})
	if f := strings.Join(plans[0].Findings, "\n"); !strings.Contains(f, "is written with SetRequestPDU") {
		t.Errorf("findings %q", f)
	}
}
