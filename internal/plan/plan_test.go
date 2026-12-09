// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

const aimcID = "urn:studio:test:sm:asset-interfaces:aimc"

var options = plan.Options{
	DefaultPolling: 10 * time.Second,
	MinimumPolling: 100 * time.Millisecond,
	Lua:            luasandbox.Limits{Timeout: time.Second, CallStackSize: 256, RegistryMaxSize: 65536},
}

// demo loads Studio's PM-200 demo, optionally edited as JSON first.
func demo(t *testing.T, edit func(string) string) (types.ISubmodel, plan.Getter) {
	t.Helper()
	b, err := os.ReadFile("../../testdata/pm-200.json")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if edit != nil {
		text = edit(text)
	}
	var j any
	if err := json.Unmarshal([]byte(text), &j); err != nil {
		t.Fatal(err)
	}
	env, err := jsonization.EnvironmentFromJsonable(j)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]types.ISubmodel{}
	for _, sm := range env.Submodels() {
		byID[sm.ID()] = sm
	}
	get := func(id string) (types.ISubmodel, error) {
		if sm, ok := byID[id]; ok {
			return sm, nil
		}
		return nil, fmt.Errorf("not found")
	}
	return byID[aimcID], get
}

func compile(t *testing.T, edit func(string) string) []plan.Plan {
	t.Helper()
	sm, get := demo(t, edit)
	plans, err := plan.Compile(sm, get, options)
	if err != nil {
		t.Fatal(err)
	}
	return plans
}

func TestCompileDemo(t *testing.T) {
	plans := compile(t, nil)
	if len(plans) != 4 {
		t.Fatalf("got %d plans, want 4", len(plans))
	}

	mqtt := plans[0]
	if len(mqtt.Findings) != 0 {
		t.Fatalf("MQTT mapping: %v", mqtt.Findings)
	}
	if mqtt.ID != aimcID+"#0" || mqtt.Script != nil || len(mqtt.Sources) != 2 || len(mqtt.Sinks) != 2 {
		t.Fatalf("MQTT mapping: %+v", mqtt)
	}
	power := mqtt.Sources[0].Device
	if power.Binding != aid.BindingMQTT || power.Base != "mqtt://broker.local:1883" ||
		power.Href != "pm200/000417/power" || power.QoS != 1 || mqtt.Sources[0].Interval != 0 {
		t.Fatalf("power source: %+v", power)
	}
	if s := mqtt.Sinks[0]; s.Submodel != "urn:studio:test:sm:asset-interfaces:operational-data" ||
		s.Path != "Power.Total" || s.ValueType != types.DataTypeDefXSDDouble {
		t.Fatalf("power sink: %+v", s)
	}

	http := plans[1]
	if len(http.Findings) != 0 {
		t.Fatalf("HTTP mapping: %v", http.Findings)
	}
	l1 := http.Sources[0]
	if l1.Device.Href != "http://pm-200.local:8080/api/measurements/voltage/l1" || l1.Device.Method != "GET" ||
		l1.Interval != 2*time.Second || l1.Device.Security["basic_sc"] != "basic" || http.Script == nil {
		t.Fatalf("voltage source: %+v %+v", l1, l1.Device)
	}

	for _, p := range plans[2:] {
		if len(p.Findings) == 0 || !strings.Contains(p.Findings[0], "not supported yet") {
			t.Errorf("%s: findings %v, want an unsupported binding", p.ID, p.Findings)
		}
	}
}

func TestFingerprints(t *testing.T) {
	base := compile(t, nil)
	again := compile(t, nil)
	values := compile(t, func(s string) string {
		// A value DataLink writes, in a sink submodel.
		return strings.Replace(s, `"1830.5"`, `"1.5"`, 1)
	})
	href := compile(t, func(s string) string {
		return strings.Replace(s, `"measurements/voltage/l1"`, `"measurements/voltage/L1"`, 1)
	})
	for i := range base {
		if base[i].Fingerprint != again[i].Fingerprint || base[i].Fingerprint != values[i].Fingerprint {
			t.Errorf("plan %d: fingerprint changed without a change of the configuration", i)
		}
	}
	if href[1].Fingerprint == base[1].Fingerprint {
		t.Error("a changed href kept the fingerprint")
	}
	if href[0].Fingerprint != base[0].Fingerprint {
		t.Error("a changed href of another mapping changed the fingerprint")
	}
}

func TestInvalidMapping(t *testing.T) {
	plans := compile(t, func(s string) string {
		// Without a transformation, sinks must pair with sources by ID.
		return strings.Replace(s, `"value": "energy_total"`, `"value": "energy"`, 1)
	})
	if len(plans[0].Findings) == 0 {
		t.Fatal("a source without a matching sink gave no finding")
	}
}

func TestNestedProperty(t *testing.T) {
	sm, get := demo(t, func(s string) string {
		// Point the OPC UA mapping's source at the nested "state" of the
		// HTTP status object.
		var env map[string]any
		if err := json.Unmarshal([]byte(s), &env); err != nil {
			t.Fatal(err)
		}
		mapping := dig(env, "submodels", 1, "submodelElements", 0, "value", 3, "value")
		source := dig(mapping, "Sources", "value", 0, "value", "Source").(map[string]any)
		var keys []any
		for _, k := range []string{"InterfaceHTTP", "InteractionMetadata", "properties", "status", "properties", "state"} {
			keys = append(keys, map[string]any{"type": "SubmodelElementCollection", "value": k})
		}
		ref := source["value"].(map[string]any)
		ref["keys"] = append(ref["keys"].([]any)[:1], keys...)
		b, _ := json.Marshal(env)
		return string(b)
	})
	plans, err := plan.Compile(sm, get, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans[3].Sources) == 0 {
		t.Fatalf("no source, findings %v", plans[3].Findings)
	}
	d := plans[3].Sources[0].Device
	if d == nil || d.Href != "http://pm-200.local:8080/api/status" || d.Type != "string" ||
		len(d.Keys) != 1 || d.Keys[0] != "state" {
		t.Fatalf("nested source: %+v", d)
	}
}

// dig follows map keys and list indices; a string step on a list picks the
// element with that idShort.
func dig(v any, path ...any) any {
	for _, p := range path {
		switch p := p.(type) {
		case int:
			v = v.([]any)[p]
		case string:
			if list, ok := v.([]any); ok {
				for _, e := range list {
					if e.(map[string]any)["idShort"] == p {
						v = e
					}
				}
				continue
			}
			v = v.(map[string]any)[p]
		}
	}
	return v
}
