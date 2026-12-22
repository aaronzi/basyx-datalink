// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

const (
	aidID         = "urn:studio:test:sm:asset-interfaces:aid"
	operationalID = "urn:studio:test:sm:asset-interfaces:operational-data"
)

var mqttAllow = plan.WriteAllow{AID: aidID, Interface: "InterfaceMQTT", Origin: "tcp://broker.local:1883", From: []string{operationalID}}

// reverse makes the mapping at index write from its sinks to its sources:
// for the MQTT mapping, from the AAS to the device. With keep, the original
// mapping stays and the reversed one is added after the others.
func reverse(env map[string]any, index int, keep bool) map[string]any {
	m := mapping(env, index).(map[string]any)
	if keep {
		var c map[string]any
		b, _ := json.Marshal(m)
		_ = json.Unmarshal(b, &c)
		list := dig(env, "submodels", 1, "submodelElements", 0).(map[string]any)
		list["value"] = append(list["value"].([]any), c)
		m = c
	}
	sources := dig(m, "value", "Sources", "value").([]any)
	sinks := dig(m, "value", "Sinks", "value").([]any)
	for i := range sources {
		src := dig(sources[i], "value", "Source").(map[string]any)
		sink := dig(sinks[i], "value", "Sink").(map[string]any)
		src["value"], sink["value"] = sink["value"], src["value"]
	}
	return m
}

func publish(env map[string]any) {
	for _, p := range []string{"power_total", "energy_total"} {
		set(forms(env, "InterfaceMQTT", p), "mqv_controlPacket", "publish")
	}
}

func compileWrites(t *testing.T, options plan.Options, change func(env map[string]any)) []plan.Plan {
	t.Helper()
	sm, get := demoWrites(t, change)
	plans, err := plan.Compile(sm, get, options)
	if err != nil {
		t.Fatal(err)
	}
	return plans
}

func demoWrites(t *testing.T, change func(env map[string]any)) (types.ISubmodel, plan.Getter) {
	t.Helper()
	return demo(t, func(s string) string {
		var env map[string]any
		if err := json.Unmarshal([]byte(s), &env); err != nil {
			t.Fatal(err)
		}
		change(env)
		b, _ := json.Marshal(env)
		return string(b)
	})
}

func writeOptions(allow ...plan.WriteAllow) plan.Options {
	o := options
	o.Writes, o.Events = allow, true
	return o
}

func TestWritePlan(t *testing.T) {
	o := writeOptions(mqttAllow)
	o.Queues = map[string]int{aimcID + "#0": 3}
	plans := compileWrites(t, o, func(env map[string]any) {
		reverse(env, 0, false)
		publish(env)
	})
	p := plans[0]
	if len(p.Findings) != 0 {
		t.Fatal(p.Findings)
	}
	if !p.Writes() || p.QueueCapacity != 0 || p.Ordered || len(p.Follows) != 1 || p.Follows[0] != operationalID {
		t.Fatalf("%+v", p)
	}
	d := p.Sinks[0].Device
	if d.Binding != aid.BindingMQTT || d.Href != "pm200/000417/power" || p.Sinks[0].IDShort != "power_total" {
		t.Fatalf("sink: %+v", d)
	}
	// Default ports are left out, as in secrets.
	if got := plan.DeviceOrigin(d); got != "mqtt://broker.local" {
		t.Errorf("origin %s", got)
	}
	// The other plans still read.
	if plans[1].Writes() || len(plans[1].Follows) != 0 {
		t.Errorf("HTTP plan: %+v", plans[1])
	}
}

func TestWriteFindings(t *testing.T) {
	cases := []struct {
		name    string
		options plan.Options
		change  func(env map[string]any)
		want    string
	}{
		{"no allow entry", writeOptions(), func(env map[string]any) {
			reverse(env, 0, false)
			publish(env)
		}, "does not allow writes to interface InterfaceMQTT"},
		{"other origin", writeOptions(plan.WriteAllow{AID: aidID, Interface: "InterfaceMQTT", Origin: "mqtt://other.local:1883", From: []string{operationalID}}), func(env map[string]any) {
			reverse(env, 0, false)
			publish(env)
		}, "not at mqtt://broker.local"},
		{"property not listed", writeOptions(plan.WriteAllow{AID: aidID, Interface: "InterfaceMQTT", Origin: "mqtt://broker.local", Properties: []string{"power_total"}, From: []string{operationalID}}), func(env map[string]any) {
			reverse(env, 0, false)
			publish(env)
		}, "does not list property energy_total"},
		{"source submodel not in from", writeOptions(plan.WriteAllow{AID: aidID, Interface: "InterfaceMQTT", Origin: "mqtt://broker.local:1883", From: []string{"urn:other"}}), func(env map[string]any) {
			reverse(env, 0, false)
			publish(env)
		}, "does not list submodel " + operationalID},
		{"no events", plan.Options{DefaultPolling: options.DefaultPolling, MinimumPolling: options.MinimumPolling, Lua: options.Lua, Writes: []plan.WriteAllow{mqttAllow}}, func(env map[string]any) {
			reverse(env, 0, false)
			publish(env)
		}, "events.source is none"},
		{"form subscribes", writeOptions(mqttAllow), func(env map[string]any) {
			reverse(env, 0, false)
		}, "publish"},
		{"mixed sinks", writeOptions(mqttAllow), func(env map[string]any) {
			m := reverse(env, 0, false)
			publish(env)
			// The second sink writes to the AAS again.
			sink := dig(m, "value", "Sinks", "value", 1, "value", "Sink").(map[string]any)
			sink["value"] = dig(mapping(env, 1), "value", "Sinks", "value", 0, "value", "Sink", "value")
		}, "all AID properties or all AAS elements"},
		// OPC UA reads and writes one property; the reversed temperature
		// mapping writes back what the other one reads.
		{"loop through the AIMC", writeOptions(plan.WriteAllow{AID: aidID, Interface: "InterfaceOPCUA", Origin: "opc.tcp://pm-200.local:4840", From: []string{operationalID}}), func(env map[string]any) {
			reverse(env, 3, true)
		}, "a loop"},
		{"same property twice", writeOptions(mqttAllow), func(env map[string]any) {
			m := reverse(env, 0, false)
			publish(env)
			sinks := dig(m, "value", "Sinks", "value").([]any)
			dig(sinks[1], "value", "Sink").(map[string]any)["value"] = dig(sinks[0], "value", "Sink", "value")
		}, "needs orderRelevant"},
		{"read-only Modbus function", writeOptions(), func(env map[string]any) {
			m := mapping(env, 0).(map[string]any)
			sink := dig(m, "value", "Sinks", "value", 0, "value", "Sink").(map[string]any)
			sink["value"] = dig(mapping(env, 2), "value", "Sources", "value", 0, "value", "Source", "value")
		}, "readHoldingRegisters"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plans := compileWrites(t, c.options, c.change)
			p := plans[0]
			if c.name == "loop through the AIMC" {
				p = plans[len(plans)-1]
			}
			if !strings.Contains(strings.Join(p.Findings, "\n"), c.want) {
				t.Errorf("findings %q, want %q", p.Findings, c.want)
			}
		})
	}
}

func TestOrderedSinks(t *testing.T) {
	plans := compileWrites(t, writeOptions(mqttAllow), func(env map[string]any) {
		m := reverse(env, 0, false)
		publish(env)
		sinks := dig(m, "value", "Sinks").(map[string]any)
		sinks["orderRelevant"] = true
		list := sinks["value"].([]any)
		dig(list[1], "value", "Sink").(map[string]any)["value"] = dig(list[0], "value", "Sink", "value")
	})
	if p := plans[0]; len(p.Findings) != 0 || !p.Ordered {
		t.Fatalf("findings %v, ordered %v", p.Findings, p.Ordered)
	}
}

func TestDeviceSinkForms(t *testing.T) {
	cases := []struct {
		name   string
		itf    string
		prop   string
		change func(env map[string]any)
		want   string // a finding, or empty
		check  func(t *testing.T, d *aid.Property)
	}{
		{"HTTP GET", "InterfaceHTTP", "voltage_l1", nil, "PUT, POST or PATCH", nil},
		{"HTTP PUT", "InterfaceHTTP", "voltage_l1", func(env map[string]any) {
			set(forms(env, "InterfaceHTTP", "voltage_l1"), "htv_methodName", "PUT")
		}, "", func(t *testing.T, d *aid.Property) {
			if d.Method != "PUT" {
				t.Errorf("method %s", d.Method)
			}
		}},
		{"Modbus entity", "InterfaceMODBUS", "current_l1", func(env map[string]any) {
			f := forms(env, "InterfaceMODBUS", "current_l1")
			set(f, "modv_function", "")
			set(f, "modv_entity", "HoldingRegister")
		}, "", func(t *testing.T, d *aid.Property) {
			if d.Modbus.Function != aid.WriteMultipleRegisters || d.Modbus.Quantity != 2 {
				t.Errorf("%+v", d.Modbus)
			}
		}},
		{"Modbus single register", "InterfaceMODBUS", "current_l1", func(env map[string]any) {
			f := forms(env, "InterfaceMODBUS", "current_l1")
			set(f, "modv_function", "writeSingleHoldingRegister")
			set(f, "modv_type", "xsd:integer")
			set(f, "href", "3000?quantity=1")
		}, "", func(t *testing.T, d *aid.Property) {
			if d.Modbus.Function != aid.WriteSingleRegister {
				t.Errorf("%+v", d.Modbus)
			}
		}},
		{"Modbus coils", "InterfaceMODBUS", "current_l1", func(env map[string]any) {
			f := forms(env, "InterfaceMODBUS", "current_l1")
			set(f, "modv_function", "")
			set(f, "modv_entity", "Coil")
			set(f, "modv_type", "")
			set(f, "href", "3000?quantity=3")
		}, "writes one coil, not 3", nil},
		{"Modbus raw registers", "InterfaceMODBUS", "current_l1", func(env map[string]any) {
			f := forms(env, "InterfaceMODBUS", "current_l1")
			set(f, "modv_function", "")
			set(f, "modv_entity", "HoldingRegister")
			set(f, "modv_type", "")
			set(f, "href", "3000?quantity=2")
		}, "one register without modv_type, not 2", nil},
		{"Modbus input register", "InterfaceMODBUS", "current_l1", func(env map[string]any) {
			f := forms(env, "InterfaceMODBUS", "current_l1")
			set(f, "modv_function", "")
			set(f, "modv_entity", "InputRegister")
		}, "InputRegister", nil},
		{"OPC UA", "InterfaceOPCUA", "temperature", nil, "", func(t *testing.T, d *aid.Property) {
			if d.OPCUA.NodeID != "ns=2;s=Device.Temperature" {
				t.Errorf("%+v", d.OPCUA)
			}
		}},
		{"const", "InterfaceOPCUA", "temperature", func(env map[string]any) {
			set(dig(env, "submodels", 0, "submodelElements", "InterfaceOPCUA", "value", "InteractionMetadata", "value",
				"properties", "value", "temperature"), "const", "20")
		}, "const", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			origin := map[string]string{"InterfaceHTTP": "http://pm-200.local:8080", "InterfaceMODBUS": "modbus+tcp://pm-200.local:502",
				"InterfaceOPCUA": "opc.tcp://pm-200.local:4840"}[c.itf]
			plans := compileWrites(t, writeOptions(plan.WriteAllow{AID: aidID, Interface: c.itf, Origin: origin, From: []string{operationalID}}), func(env map[string]any) {
				if c.change != nil {
					c.change(env)
				}
				// The MQTT mapping now writes power_total of the operational data to the property.
				m := reverse(env, 0, false)
				for i, p := range []string{c.prop} {
					sink := dig(m, "value", "Sinks", "value", i, "value", "Sink", "value").(map[string]any)
					keys := sink["keys"].([]any)
					keys[1].(map[string]any)["value"] = c.itf
					keys[len(keys)-1].(map[string]any)["value"] = p
				}
				sinks := dig(m, "value", "Sinks").(map[string]any)
				sinks["value"] = sinks["value"].([]any)[:1]
				sources := dig(m, "value", "Sources").(map[string]any)
				sources["value"] = sources["value"].([]any)[:1]
			})
			p := plans[0]
			findings := strings.Join(p.Findings, "\n")
			if c.want != "" {
				if !strings.Contains(findings, c.want) {
					t.Fatalf("findings %q, want %q", findings, c.want)
				}
				return
			}
			if findings != "" {
				t.Fatal(findings)
			}
			c.check(t, p.Sinks[0].Device)
		})
	}
}

// Two entries for one interface and origin each allow their own properties.
func TestWriteAllowTwoEntries(t *testing.T) {
	a, b := mqttAllow, mqttAllow
	a.Properties, b.Properties = []string{"power_total"}, []string{"energy_total"}
	plans := compileWrites(t, writeOptions(a, b), func(env map[string]any) {
		reverse(env, 0, false)
		publish(env)
	})
	if f := plans[0].Findings; len(f) > 0 {
		t.Errorf("findings %q", f)
	}
}

// Two entries for one interface and origin, each for its own source submodel.
func TestWriteAllowTwoFrom(t *testing.T) {
	a, b := mqttAllow, mqttAllow
	a.From = []string{"urn:other:line-2"}
	plans := compileWrites(t, writeOptions(a, b), func(env map[string]any) {
		reverse(env, 0, false)
		publish(env)
	})
	if f := plans[0].Findings; len(f) > 0 {
		t.Errorf("findings %q", f)
	}
}

// A mapping that reads holding register 3000 and writes it, through two
// property definitions as modv_function needs, is a loop.
func TestWriteLoopSameRegister(t *testing.T) {
	opts := writeOptions(plan.WriteAllow{AID: aidID, Interface: "InterfaceMODBUS", Origin: "modbus+tcp://pm-200.local:502", From: []string{aidID}})
	change := func(env map[string]any) {
		props := dig(env, "submodels", 0, "submodelElements", "InterfaceMODBUS", "value", "InteractionMetadata", "value", "properties").(map[string]any)
		var c map[string]any
		b, _ := json.Marshal(dig(props, "value", "current_l1"))
		_ = json.Unmarshal(b, &c)
		c["idShort"] = "current_l1_set"
		props["value"] = append(props["value"].([]any), c)
		set(forms(env, "InterfaceMODBUS", "current_l1_set"), "modv_function", "writeMultipleHoldingRegisters")
		m := mapping(env, 2).(map[string]any)
		sources := dig(m, "value", "Sources").(map[string]any)
		sources["value"] = sources["value"].([]any)[:1]
		sinks := dig(m, "value", "Sinks").(map[string]any)
		sinks["value"] = sinks["value"].([]any)[:1]
		var ref map[string]any
		b, _ = json.Marshal(dig(sources["value"].([]any)[0], "value", "Source", "value"))
		_ = json.Unmarshal(b, &ref)
		keys := ref["keys"].([]any)
		keys[len(keys)-1].(map[string]any)["value"] = "current_l1_set"
		dig(sinks["value"].([]any)[0], "value", "Sink").(map[string]any)["value"] = ref
	}
	if f := strings.Join(compileWrites(t, opts, change)[2].Findings, "\n"); !strings.Contains(f, "a loop") {
		t.Errorf("findings %q", f)
	}
	// A dry run finds it too.
	sm, get := demoWrites(t, change)
	mappings, _ := aimc.Parse(sm)
	if f := strings.Join(plan.CompileOne(mappings[2].Element, get, opts).Findings, "\n"); !strings.Contains(f, "a loop") {
		t.Errorf("dry run findings %q", f)
	}
}

func TestSparkplugWrites(t *testing.T) {
	setup := func(env map[string]any) {
		reverse(env, 0, false)
		publish(env)
		for _, metric := range []string{"power_total", "energy_total"} {
			f := forms(env, "InterfaceMQTT", metric)
			set(f, "href", "spBv1.0/plant/DCMD/edge/meter")
			set(f, "contentType", "application/vnd.sparkplug.b")
			set(f, "sparkplug_metric", metric)
			set(f, "mqv_qos", "0")
			set(f, "mqv_retain", "false")
		}
	}
	if p := compileWrites(t, writeOptions(mqttAllow), setup)[0]; len(p.Findings) > 0 || p.Sinks[0].Device.SparkplugMetric != "power_total" {
		t.Fatalf("distinct metrics: %+v", p.Findings)
	}
	if p := compileWrites(t, writeOptions(), setup)[0]; len(p.Findings) == 0 {
		t.Fatal("write allowed without operator permission")
	}
	if p := compileWrites(t, writeOptions(mqttAllow), func(env map[string]any) {
		setup(env)
		set(forms(env, "InterfaceMQTT", "energy_total"), "sparkplug_metric", "power_total")
	})[0]; len(p.Findings) == 0 {
		t.Fatal("duplicate metric allowed without ordering")
	}
}

func TestSparkplugLoop(t *testing.T) {
	allow := mqttAllow
	allow.From = []string{aidID}
	plans := compileWrites(t, writeOptions(allow), func(env map[string]any) {
		// Reuse the two MQTT properties as the read and write forms of a single metric.
		m := mapping(env, 0)
		sources := dig(m, "value", "Sources").(map[string]any)
		sinks := dig(m, "value", "Sinks").(map[string]any)
		ref := dig(sources, "value", 1, "value", "Source", "value")
		dig(sinks, "value", 0, "value", "Sink").(map[string]any)["value"] = ref
		sources["value"] = sources["value"].([]any)[:1]
		sinks["value"] = sinks["value"].([]any)[:1]
		for property, verb := range map[string]string{"power_total": "DDATA", "energy_total": "DCMD"} {
			f := forms(env, "InterfaceMQTT", property)
			set(f, "href", "spBv1.0/plant/"+verb+"/edge/meter")
			set(f, "contentType", "application/vnd.sparkplug.b")
			set(f, "sparkplug_metric", "Power")
			set(f, "mqv_qos", "0")
			set(f, "mqv_retain", "false")
		}
		set(forms(env, "InterfaceMQTT", "energy_total"), "mqv_controlPacket", "publish")
	})
	if f := strings.Join(plans[0].Findings, "\n"); !strings.Contains(f, "a loop") {
		t.Fatalf("expected a loop, got %q", f)
	}
}

func TestS7Mapping(t *testing.T) {
	setup := func(env map[string]any) {
		const itf = "InterfaceMQTT"
		dig(env, "submodels", 0, "submodelElements", itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)["value"] = "https://eclipse.dev/basyx/datalink/s7"
		ep := endpoint(env, itf)
		set(ep, "base", "s7://PLC")
		set(ep, "s7_rack", "0")
		set(ep, "s7_slot", "1")
		for name, offset := range map[string]string{"power_total": "0", "energy_total": "4"} {
			f := forms(env, itf, name)
			set(f, "href", "")
			set(f, "s7_area", "DB")
			set(f, "s7_db", "1")
			set(f, "s7_offset", offset)
			set(f, "s7_type", "REAL")
		}
	}
	allow := mqttAllow
	allow.Origin = "s7://plc:102"
	p := edited(t, setup)[0]
	if len(p.Findings) != 0 || p.Sources[0].Interval == 0 || p.Sources[0].Node != "s7://plc:102/0/1/DB1/0" {
		t.Fatalf("poll: %+v", p)
	}
	write := func(env map[string]any) { setup(env); reverse(env, 0, false) }
	if f := compileWrites(t, writeOptions(allow), write)[0].Findings; len(f) != 0 {
		t.Fatal(f)
	}
	if len(compileWrites(t, writeOptions(), write)[0].Findings) == 0 {
		t.Fatal("unapproved write")
	}
	same := func(env map[string]any) { set(forms(env, "InterfaceMQTT", "energy_total"), "s7_offset", "00") }
	p = compileWrites(t, writeOptions(allow), func(env map[string]any) { write(env); same(env) })[0]
	if !strings.Contains(strings.Join(p.Findings, " "), "same property") {
		t.Fatal(p.Findings)
	}
	allow.From = []string{aidID}
	p = compileWrites(t, writeOptions(allow), func(env map[string]any) {
		setup(env)
		same(env)
		m := mapping(env, 0)
		sources := dig(m, "value", "Sources").(map[string]any)
		sinks := dig(m, "value", "Sinks").(map[string]any)
		dig(sinks, "value", 0, "value", "Sink").(map[string]any)["value"] = dig(sources, "value", 1, "value", "Source", "value")
		sources["value"] = sources["value"].([]any)[:1]
		sinks["value"] = sinks["value"].([]any)[:1]
	})[0]
	if !strings.Contains(strings.Join(p.Findings, " "), "a loop") {
		t.Fatal(p.Findings)
	}
}

func TestMTConnectMapping(t *testing.T) {
	const itf = "InterfaceMODBUS"
	setup := func(env map[string]any) {
		dig(env, "submodels", 0, "submodelElements", itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)["value"] = "https://eclipse.dev/basyx/datalink/mtconnect"
		set(endpoint(env, itf), "base", "https://agent.example/OKUMA/")
		for _, name := range []string{"current_l1", "current_l2", "current_l3", "frequency"} {
			f := forms(env, itf, name)
			set(f, "href", "")
			set(f, "mtconnect_dataItemId", "LS1speed")
		}
	}
	p := edited(t, setup)[2]
	if len(p.Findings) != 0 {
		t.Fatal(p.Findings)
	}
	src := p.Sources[0]
	if src.Interval == 0 || src.Device.MTConnectID != "LS1speed" || src.Device.Href != "https://agent.example/OKUMA/current" || src.Device.ContentType != "application/xml" {
		t.Fatal(src, src.Device)
	}
	allow := plan.WriteAllow{AID: aidID, Interface: itf, Origin: "https://agent.example", From: []string{operationalID}}
	p = compileWrites(t, writeOptions(allow), func(env map[string]any) { setup(env); reverse(env, 2, false) })[2]
	if !strings.Contains(strings.Join(p.Findings, " "), "MTConnect is read-only") {
		t.Fatal(p.Findings)
	}
}

func TestENIPMapping(t *testing.T) {
	setup := func(env map[string]any) {
		const itf = "InterfaceMQTT"
		dig(env, "submodels", 0, "submodelElements", itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)["value"] = "https://eclipse.dev/basyx/datalink/ethernetip"
		ep := endpoint(env, itf)
		set(ep, "base", "enip://PLC")
		set(ep, "enip_slot", "1")
		for name, tag := range map[string]string{"power_total": "Power", "energy_total": "Energy"} {
			f := forms(env, itf, name)
			set(f, "href", "")
			set(f, "enip_tag", tag)
			set(f, "enip_type", "REAL")
		}
	}
	allow := mqttAllow
	allow.Origin = "enip://plc:44818"
	p := edited(t, setup)[0]
	if len(p.Findings) != 0 || p.Sources[0].Interval == 0 || p.Sources[0].Node != "enip://plc:44818/1/1/tag/power" {
		t.Fatalf("poll: %+v", p)
	}
	write := func(env map[string]any) { setup(env); reverse(env, 0, false) }
	if f := compileWrites(t, writeOptions(allow), write)[0].Findings; len(f) != 0 {
		t.Fatal(f)
	}
	if len(compileWrites(t, writeOptions(), write)[0].Findings) == 0 {
		t.Fatal("unapproved write")
	}
	attributes := func(env map[string]any) {
		for _, name := range []string{"power_total", "energy_total"} {
			f := forms(env, "InterfaceMQTT", name)
			set(f, "enip_tag", "")
			set(f, "enip_class", "100")
			set(f, "enip_instance", "1")
			set(f, "enip_attribute", "5")
		}
		set(forms(env, "InterfaceMQTT", "energy_total"), "enip_instance", "01")
	}
	if f := compileWrites(t, writeOptions(allow), func(env map[string]any) { write(env); attributes(env) })[0].Findings; !strings.Contains(strings.Join(f, " "), "same property") {
		t.Fatal(f)
	}
	for _, tag := range []string{"POWER", "Power[0]", "Power[0,0]", "Power[0,0,0]", "Power[1]"} {
		p = compileWrites(t, writeOptions(allow), func(env map[string]any) {
			write(env)
			set(forms(env, "InterfaceMQTT", "energy_total"), "enip_tag", tag)
		})[0]
		duplicate := strings.Contains(strings.Join(p.Findings, " "), "same property")
		if tag == "Power[1]" && len(p.Findings) != 0 || tag != "Power[1]" && !duplicate {
			t.Fatalf("%s: %v", tag, p.Findings)
		}
	}
	allow.From = []string{aidID}
	p = compileWrites(t, writeOptions(allow), func(env map[string]any) {
		setup(env)
		set(forms(env, "InterfaceMQTT", "energy_total"), "enip_tag", "POWER[0]")
		m := mapping(env, 0)
		sources := dig(m, "value", "Sources").(map[string]any)
		sinks := dig(m, "value", "Sinks").(map[string]any)
		dig(sinks, "value", 0, "value", "Sink").(map[string]any)["value"] = dig(sources, "value", 1, "value", "Source", "value")
		sources["value"] = sources["value"].([]any)[:1]
		sinks["value"] = sinks["value"].([]any)[:1]
	})[0]
	if !strings.Contains(strings.Join(p.Findings, " "), "a loop") {
		t.Fatal(p.Findings)
	}
}

func TestCANMapping(t *testing.T) {
	const itf = "InterfaceMQTT"
	setup := func(env map[string]any) {
		dig(env, "submodels", 0, "submodelElements", itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)["value"] = "https://admin-shell.io/idta/AssetInterfacesDescription/1/2/CAN"
		for name, offset := range map[string]string{"power_total": "0", "energy_total": "2"} {
			f := forms(env, itf, name)
			set(f, "href", "can://0x123")
			set(f, "canv_offset", offset)
			set(f, "canv_length", "2")
		}
	}
	allow := mqttAllow
	allow.Origin = "can://vcan0"
	opts := writeOptions(allow)
	opts.CAN = []aid.CANRoute{{AID: aidID, Interface: itf, Bus: "vcan0", Href: "can://0x0123", Template: "aa000055"}}
	p := compileWrites(t, opts, setup)[0]
	if len(p.Findings) != 0 || p.Sources[0].Interval != 0 || p.Sources[0].Node != "can://vcan0/standard/0x123" {
		t.Fatal(p.Findings)
	}
	write := func(env map[string]any) { setup(env); reverse(env, 0, false) }
	if f := compileWrites(t, opts, write)[0].Findings; !strings.Contains(strings.Join(f, " "), "same property") {
		t.Fatal(f)
	}
	opts.CAN[0].Gateway = "can.local:29536"
	for _, origin := range []string{"can://vcan0", "socketcand://can.local:29536/vcan1", "socketcand://other.local:29536/vcan0", "socketcand://can.local:29536/vcan0"} {
		opts.Writes[0].Origin = origin
		f := compileWrites(t, opts, write)[0].Findings
		if strings.Contains(strings.Join(f, " "), "not at") != (origin != opts.CAN[0].Origin()) {
			t.Errorf("%s: %v", origin, f)
		}
	}
	opts.Writes = nil
	if f := compileWrites(t, opts, write)[0].Findings; !strings.Contains(strings.Join(f, " "), "does not allow") {
		t.Fatal(f)
	}
	opts.CAN = nil
	if f := compileWrites(t, opts, setup)[0].Findings; !strings.Contains(strings.Join(f, " "), "no route") {
		t.Fatal(f)
	}
}

func TestCANNestedPermission(t *testing.T) {
	const itf = "InterfaceMQTT"
	allow := mqttAllow
	allow.Origin = "socketcand://plant:29536/can0"
	allow.Properties = []string{"Frame.Setpoint"}
	opts := writeOptions(allow)
	opts.CAN = []aid.CANRoute{{AID: aidID, Interface: itf, Bus: "can0", Gateway: "plant:29536", Href: "can://0x321", Template: "AA000055"}}
	compile := func(name string) plan.Plan {
		return compileWrites(t, opts, func(env map[string]any) {
			m := reverse(env, 0, false)
			for _, key := range []string{"Sources", "Sinks"} {
				l := dig(m, "value", key).(map[string]any)
				l["value"] = l["value"].([]any)[:1]
			}
			dig(env, "submodels", 0, "submodelElements", itf, "supplementalSemanticIds", 0, "keys", 0).(map[string]any)["value"] = "https://admin-shell.io/idta/AssetInterfacesDescription/1/2/CAN"
			prop := dig(env, "submodels", 0, "submodelElements", itf, "value", "InteractionMetadata", "value", "properties", "value", "power_total").(map[string]any)
			form := forms(env, itf, "power_total").(map[string]any)
			prop["idShort"] = "Frame"
			set(prop, "type", "object")
			set(form, "href", "can://0x321")
			collection := func(id string) map[string]any {
				return map[string]any{"idShort": id, "modelType": "SubmodelElementCollection", "value": []any{}}
			}
			fields, rows := collection("properties"), collection("canv_payloadMapping")
			prop["value"] = append(prop["value"].([]any), fields)
			form["value"] = append(form["value"].([]any), rows)
			for i, child := range []string{"Setpoint", "Other"} {
				field, row := collection(child), collection("Signal"+child)
				set(field, "type", "integer")
				set(row, "canv_offset", []string{"1", "2"}[i])
				set(row, "canv_length", "1")
				keys := []any{map[string]any{"type": "Submodel", "value": aidID}}
				for _, part := range []string{itf, "InteractionMetadata", "properties", "Frame", "properties", child} {
					keys = append(keys, map[string]any{"type": "SubmodelElementCollection", "value": part})
				}
				ref := map[string]any{"type": "ModelReference", "keys": keys}
				row["value"] = append(row["value"].([]any), map[string]any{"modelType": "ReferenceElement", "idShort": "canv_referenceToProperty", "value": ref})
				rows["value"] = append(rows["value"].([]any), row)
				fields["value"] = append(fields["value"].([]any), field)
				if child == name {
					dig(m, "value", "Sinks", "value", 0, "value", "Sink").(map[string]any)["value"] = ref
				}
			}
		})[0]
	}
	p := compile("Setpoint")
	if len(p.Findings) != 0 || p.Sinks[0].IDShort != "Frame.Setpoint" || plan.TelemetryOrigin(p.Sinks[0].Device) != allow.Origin {
		t.Fatal(p.Findings)
	}
	if f := compile("Other").Findings; !strings.Contains(strings.Join(f, " "), "does not list property Frame.Other") {
		t.Fatal(f)
	}
}
