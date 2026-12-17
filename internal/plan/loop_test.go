// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan_test

import (
	"encoding/json"
	"strings"
	"testing"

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
