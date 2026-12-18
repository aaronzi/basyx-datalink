// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// The OPC UA read mapping writes Power.Total; a write mapping that reads the
// collection Power and writes the OPC UA node closes the cycle.
func TestWriteLoopCollection(t *testing.T) {
	for _, parent := range []bool{false, true} {
		plans := compileWrites(t, writeOptions(plan.WriteAllow{AID: aidID, Interface: "InterfaceOPCUA", Origin: "opc.tcp://pm-200.local:4840", From: []string{operationalID}}), func(env map[string]any) {
			var total map[string]any
			b, _ := json.Marshal(dig(mapping(env, 0), "value", "Sinks", "value", 0, "value", "Sink", "value"))
			_ = json.Unmarshal(b, &total)
			dig(mapping(env, 3), "value", "Sinks", "value", 0, "value", "Sink").(map[string]any)["value"] = total
			m := reverse(env, 3, true)
			sinks := dig(m, "value", "Sinks").(map[string]any)
			sinks["value"] = sinks["value"].([]any)[:1]
			if parent {
				ref := dig(m, "value", "Sources", "value", 0, "value", "Source", "value").(map[string]any)
				keys := ref["keys"].([]any)
				ref["keys"] = keys[:len(keys)-1]
			}
		})
		p := plans[len(plans)-1]
		if !strings.Contains(strings.Join(p.Findings, "\n"), "a loop") {
			t.Errorf("parent=%v: no loop finding", parent)
		}
	}
}

// Leads follows the mappings of all running plans, across AIMCs: a write
// plan's value is a loop only if its device sinks lead back to the element.
func TestGraphLeads(t *testing.T) {
	// An HTTP property is named by its URL; "Fan/state" is the property
	// state of the device Fan, which has an AID of its own.
	dev := func(name string) *aid.Property {
		device, property, ok := strings.Cut(name, "/")
		if !ok {
			property = "value"
		}
		return &aid.Property{AIDSubmodelID: "aid:" + device, Binding: aid.BindingHTTP, Href: "http://" + device + ".local/" + property}
	}
	// read plan: device node to element
	read := func(device, path string) plan.Plan {
		return plan.Plan{
			Sources: []plan.Source{{ID: "in", Device: dev(device), Node: dev(device).Href}},
			Sinks:   []plan.Sink{{ID: "out", Submodel: "op", Path: path}},
		}
	}
	// write plan: element to device node
	write := func(path, device string) plan.Plan {
		return plan.Plan{
			Sources: []plan.Source{{ID: "in", Submodel: "op", Path: path, Node: "op/" + path}},
			Sinks:   []plan.Sink{{ID: "out", Device: dev(device)}},
		}
	}
	// device to device, as a write plan with a device source
	relay := func(from, to string) plan.Plan {
		return plan.Plan{
			Sources: []plan.Source{{ID: "in", Device: dev(from), Node: dev(from).Href}},
			Sinks:   []plan.Sink{{ID: "out", Device: dev(to)}},
		}
	}
	fan := write("Temperature", "Fan")
	for _, c := range []struct {
		name  string
		plans []plan.Plan
		path  string
		want  bool
	}{
		{"chain", []plan.Plan{read("Sensor", "Temperature"), fan}, "Temperature", false},
		{"cycle through the AAS", []plan.Plan{read("Fan", "Temperature"), fan}, "Temperature", true},
		{"cycle through another device", []plan.Plan{relay("Fan", "Heater"), read("Heater", "Temperature"), fan}, "Temperature", true},
		{"cycle through a collection", []plan.Plan{read("Fan", "Temperature.Value"), fan}, "Temperature", true},
		{"no plan writes the element", []plan.Plan{fan}, "Temperature", false},
		// The fan reports its speed under another address than it is set.
		{"state and command of one device", []plan.Plan{read("Fan/state", "Temperature"), fan}, "Temperature", true},
		{"state over MQTT, command over HTTP", []plan.Plan{{
			Sources: []plan.Source{{ID: "in", Device: &aid.Property{AIDSubmodelID: "aid:Fan", Interface: "InterfaceMQTT", Binding: aid.BindingMQTT, Base: "mqtt://broker.local", Href: "fan/state"}, Node: "mqtt://broker.local:1883#fan/state"}},
			Sinks:   []plan.Sink{{ID: "out", Submodel: "op", Path: "Temperature"}},
		}, fan}, "Temperature", true},
		{"state and command of a device on the way", []plan.Plan{relay("Fan/state", "Heater/set"), read("Heater/state", "Temperature"), fan}, "Temperature", true},
		{"through the device's state", []plan.Plan{read("Fan/state", "Speed"), write("Speed", "Heater"), read("Heater", "Temperature"), fan}, "Temperature", true},
	} {
		if got := plan.NewGraph(c.plans).Leads(&fan, "op", c.path); got != c.want {
			t.Errorf("%s: Leads is %v", c.name, got)
		}
	}
	// Two devices that report under another address than they are set.
	fanSet, heaterSet := write("FanSpeed", "Fan/set"), write("HeaterSetpoint", "Heater/set")
	g := plan.NewGraph([]plan.Plan{fanSet, read("Fan/state", "HeaterSetpoint"), heaterSet, read("Heater/state", "FanSpeed")})
	if !g.Leads(&fanSet, "op", "FanSpeed") || !g.Leads(&heaterSet, "op", "HeaterSetpoint") {
		t.Error("the loop through two devices' state and command is not found")
	}
}

// The definitions that read and write one HTTP URL or MQTT topic are one
// node: a mapping that writes the value another mapping reads from there
// closes a cycle through the AAS. Another URL or topic does not.
func TestWriteLoopSameURLOrTopic(t *testing.T) {
	for _, c := range []struct {
		itf, property, origin, term, write, other string
		index                                     int
		prepare                                   func(map[string]any)
	}{
		{"InterfaceHTTP", "voltage_l1", "http://pm-200.local:8080", "htv_methodName", "PUT", "other", 1, nil},
		{"InterfaceMQTT", "power_total", "tcp://broker.local:1883", "mqv_controlPacket", "publish", "other", 0, nil},
		// An IO-Link parameter is read with ?format=byteArray, written without.
		{"InterfaceMODBUS", "current_l1", "http://master.local", "iolv_accessRights", "RW", "/iolink/v1/devices/d/parameters/17", 2, func(env map[string]any) {
			toIOLink(env)
			set(forms(env, "InterfaceMODBUS", "current_l1"), "href", "/iolink/v1/devices/d/parameters/16")
		}},
	} {
		for _, same := range []bool{true, false} {
			allow := plan.WriteAllow{AID: aidID, Interface: c.itf, Origin: c.origin, From: []string{operationalID}}
			plans := compileWrites(t, writeOptions(allow), func(env map[string]any) {
				if c.prepare != nil {
					c.prepare(env)
				}
				props := dig(env, "submodels", 0, "submodelElements", c.itf, "value", "InteractionMetadata", "value", "properties").(map[string]any)
				var p map[string]any
				b, _ := json.Marshal(dig(props, "value", c.property))
				_ = json.Unmarshal(b, &p)
				p["idShort"] = c.property + "_set"
				props["value"] = append(props["value"].([]any), p)
				set(forms(env, c.itf, c.property+"_set"), c.term, c.write)
				if !same {
					set(forms(env, c.itf, c.property+"_set"), "href", c.other)
				}
				// A copy of the read mapping, from its first sink to the new
				// definition.
				var m map[string]any
				b, _ = json.Marshal(mapping(env, c.index))
				_ = json.Unmarshal(b, &m)
				list := dig(env, "submodels", 1, "submodelElements", 0).(map[string]any)
				list["value"] = append(list["value"].([]any), m)
				sources := dig(m, "value", "Sources").(map[string]any)
				sinks := dig(m, "value", "Sinks").(map[string]any)
				sources["value"], sinks["value"] = sources["value"].([]any)[:1], sinks["value"].([]any)[:1]
				src := dig(sources["value"].([]any)[0], "value", "Source").(map[string]any)
				sink := dig(sinks["value"].([]any)[0], "value", "Sink").(map[string]any)
				src["value"], sink["value"] = sink["value"], src["value"]
				keys := sink["value"].(map[string]any)["keys"].([]any)
				keys[len(keys)-1].(map[string]any)["value"] = c.property + "_set"
			})
			p := plans[len(plans)-1]
			if !p.Writes() {
				t.Fatalf("%s: the copy does not write to the device: %q", c.itf, p.Findings)
			}
			if got := strings.Contains(strings.Join(p.Findings, "\n"), "a loop"); got != same {
				t.Errorf("%s, same=%v: findings %q", c.itf, same, p.Findings)
			}
		}
	}
}
