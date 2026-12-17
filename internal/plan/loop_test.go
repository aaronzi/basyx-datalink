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
	dev := &aid.Property{Binding: aid.BindingHTTP}
	// read plan: device node to element
	read := func(device, path string) plan.Plan {
		return plan.Plan{
			Sources: []plan.Source{{ID: "in", Device: dev, Node: "aid/" + device}},
			Sinks:   []plan.Sink{{ID: "out", Submodel: "op", Path: path}},
		}
	}
	// write plan: element to device node
	write := func(path, device string) plan.Plan {
		return plan.Plan{
			Sources: []plan.Source{{ID: "in", Submodel: "op", Path: path, Node: "op/" + path}},
			Sinks:   []plan.Sink{{ID: "out", Submodel: "aid", Path: device, Device: dev}},
		}
	}
	// device to device, as a write plan with a device source
	relay := func(from, to string) plan.Plan {
		return plan.Plan{
			Sources: []plan.Source{{ID: "in", Device: dev, Node: "aid/" + from}},
			Sinks:   []plan.Sink{{ID: "out", Submodel: "aid", Path: to, Device: dev}},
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
	} {
		if got := plan.NewGraph(c.plans).Leads(&fan, "op", c.path); got != c.want {
			t.Errorf("%s: Leads is %v", c.name, got)
		}
	}
}
