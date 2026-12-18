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

// toIOLink makes the demo's Modbus interface an IO-Link one, at master
// master.local, whose properties are float32 input process data of the
// devices master1port<n>.
func toIOLink(env map[string]any) {
	itf := dig(env, "submodels", 0, "submodelElements", "InterfaceMODBUS").(map[string]any)
	key := dig(itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)
	key["value"] = "https://admin-shell.io/idta/AssetInterfacesDescription/1/1/IO-Link"
	set(endpoint(env, "InterfaceMODBUS"), "base", "iolink.http://master.local")
	for i, p := range []string{"current_l1", "current_l2", "current_l3", "frequency"} {
		set(forms(env, "InterfaceMODBUS", p), "href", "/iolink/v1/devices/master1port"+string(rune('1'+i)))
		set(forms(env, "InterfaceMODBUS", p), "iolv_type", "float32")
	}
}

func TestIOLinkSources(t *testing.T) {
	p := edited(t, toIOLink)[2]
	if len(p.Findings) != 0 {
		t.Fatal(p.Findings)
	}
	src := p.Sources[0]
	if d := src.Device; d.Binding != aid.BindingIOLink || d.IOLink.Kind != "float32" || d.Method != "GET" ||
		d.Href != "http://master.local/iolink/v1/devices/master1port1/processdata/getdata/value?format=byteArray" || src.Interval == 0 {
		t.Fatalf("%+v %+v", src, src.Device.IOLink)
	}
}

func TestIOLinkSink(t *testing.T) {
	allow := plan.WriteAllow{AID: aidID, Interface: "InterfaceMODBUS", Origin: "http://master.local", From: []string{operationalID}}
	sinkTo := func(env map[string]any, property string) {
		m := reverse(env, 0, false)
		sink := dig(m, "value", "Sinks", "value", 0, "value", "Sink", "value").(map[string]any)
		keys := sink["keys"].([]any)
		keys[1].(map[string]any)["value"] = "InterfaceMODBUS"
		keys[len(keys)-1].(map[string]any)["value"] = property
		for _, list := range []string{"Sinks", "Sources"} {
			l := dig(m, "value", list).(map[string]any)
			l["value"] = l["value"].([]any)[:1]
		}
	}
	plans := compileWrites(t, writeOptions(allow), func(env map[string]any) {
		toIOLink(env)
		set(forms(env, "InterfaceMODBUS", "current_l1"), "iolv_accessRights", "RW")
		sinkTo(env, "current_l1")
	})
	p := plans[0]
	if len(p.Findings) != 0 {
		t.Fatal(p.Findings)
	}
	d := p.Sinks[0].Device
	if d.IOLink == nil || d.Method != "POST" || d.Href != "http://master.local/iolink/v1/devices/master1port1/processdata/value" ||
		plan.DeviceOrigin(d) != "http://master.local" {
		t.Fatalf("%+v %+v", d, d.IOLink)
	}

	// A form without write access can not be a sink.
	plans = compileWrites(t, writeOptions(allow), func(env map[string]any) {
		toIOLink(env)
		sinkTo(env, "current_l2")
	})
	if f := strings.Join(plans[0].Findings, "\n"); !strings.Contains(f, "needs W, WO or RW") {
		t.Errorf("findings %q", f)
	}
}
