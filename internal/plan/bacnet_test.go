// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan_test

import (
	"strings"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func TestBACnetPlan(t *testing.T) {
	const binding = "http://www.w3.org/2022/bacnet"
	change := func(env map[string]any, write, duplicate bool) {
		itf := dig(env, "submodels", 0, "submodelElements", "InterfaceMQTT")
		dig(itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)["value"] = binding
		set(endpoint(env, "InterfaceMQTT"), "base", "bacnet://1234")
		for i, name := range []string{"power_total", "energy_total"} {
			form := forms(env, "InterfaceMQTT", name).(map[string]any)
			href, service := "/2,1/85", "ReadProperty"
			if i == 1 {
				href, service = "/analog-value,2/present-value", "SubscribeCOV"
				if duplicate {
					href = "/analog-value,1/present-value"
				}
			}
			if write {
				service = "WriteProperty"
			}
			set(form, "href", href)
			set(form, "bacv_useService", service)
			form["value"] = append(form["value"].([]any), map[string]any{"modelType": "SubmodelElementCollection", "idShort": "bacv_hasDataType", "supplementalSemanticIds": []any{map[string]any{"type": "ExternalReference", "keys": []any{map[string]any{"type": "GlobalReference", "value": binding + "#Real"}}}}})
		}
		if write {
			reverse(env, 0, false)
		}
	}
	opts := writeOptions()
	opts.BACnet = map[string]string{"1234": "hvac.local:47808"}
	p := compileWrites(t, opts, func(env map[string]any) { change(env, false, false) })[0]
	if len(p.Findings) > 0 || p.Sources[0].Interval == 0 || p.Sources[1].Interval != 0 || p.Sources[1].Node != "bacnet://hvac.local:47808/2,2/85" {
		t.Fatalf("%+v", p)
	}
	write := func(duplicate bool) plan.Plan {
		return compileWrites(t, opts, func(env map[string]any) { change(env, true, duplicate) })[0]
	}
	if f := write(false).Findings; !strings.Contains(strings.Join(f, " "), "devices.writes.allow") {
		t.Fatal(f)
	}
	allow := mqttAllow
	allow.Origin = "bacnet://hvac.local"
	opts.Writes = []plan.WriteAllow{allow}
	if f := write(false).Findings; len(f) != 0 {
		t.Fatal(f)
	}
	if f := write(true).Findings; !strings.Contains(strings.Join(f, " "), "same property") {
		t.Fatal(f)
	}
}
