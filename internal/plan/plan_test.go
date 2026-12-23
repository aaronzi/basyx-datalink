// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/gopcua/opcua/ua"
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

func TestQueueCapacity(t *testing.T) {
	before := compile(t, nil)
	sm, get := demo(t, nil)
	o := options
	o.Queues = map[string]int{aimcID + "#0": 3}
	after, err := plan.Compile(sm, get, o)
	if err != nil {
		t.Fatal(err)
	}
	if before[0].QueueCapacity != 0 || after[0].QueueCapacity != 3 || before[0].Fingerprint == after[0].Fingerprint || before[1].Fingerprint != after[1].Fingerprint {
		t.Fatal("only the selected mapping should restart with a queue")
	}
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

	modbus := plans[2]
	if len(modbus.Findings) != 0 || len(modbus.Sources) != 4 || len(modbus.Sinks) != 4 {
		t.Fatalf("Modbus mapping: %v, %+v", modbus.Findings, modbus)
	}
	current := modbus.Sources[0]
	want := aid.Modbus{Host: "pm-200.local:502", Unit: 1, Function: aid.ReadHoldingRegisters,
		Address: 3000, Quantity: 2, Type: "float", Timeout: 5 * time.Second}
	if current.Device.Binding != aid.BindingModbus || *current.Device.Modbus != want ||
		current.Device.Href != "modbus+tcp://pm-200.local:502/1/3000?quantity=2" || current.Interval != 500*time.Millisecond {
		t.Fatalf("current source: %+v %+v", current, current.Device.Modbus)
	}
	// frequency has no PollingInterval; the mapping none either.
	if f := modbus.Sources[3]; f.Interval != options.DefaultPolling || f.Device.Modbus.Address != 3110 {
		t.Fatalf("frequency source: %+v", f)
	}

	// temperature is observable, so it is subscribed rather than polled.
	opcua := plans[3]
	if len(opcua.Findings) != 0 || len(opcua.Sources) != 1 {
		t.Fatalf("OPC UA mapping: %v, %+v", opcua.Findings, opcua)
	}
	temperature := opcua.Sources[0]
	wantUA := aid.OPCUA{Endpoint: "opc.tcp://pm-200.local:4840", Host: "pm-200.local:4840", NodeID: "ns=2;s=Device.Temperature"}
	if temperature.Device.Binding != aid.BindingOPCUA || *temperature.Device.OPCUA != wantUA || temperature.Interval != 0 || temperature.Sampling != options.DefaultPolling {
		t.Fatalf("temperature source: %+v %+v", temperature, temperature.Device.OPCUA)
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
	for name, change := range map[string]func(env map[string]any){
		"endpoint": func(env map[string]any) { set(endpoint(env, "InterfaceHTTP"), "modv_timeout", "5") },
		"sink valueType": func(env map[string]any) {
			average := dig(env, "submodels", 3, "submodelElements", "Voltage", "value", "Average").(map[string]any)
			average["valueType"] = "xs:float"
		},
	} {
		if edited(t, change)[1].Fingerprint == base[1].Fingerprint {
			t.Errorf("a changed %s kept the fingerprint", name)
		}
	}
}

// edited compiles the demo after changing its JSON.
func edited(t *testing.T, change func(env map[string]any)) []plan.Plan {
	t.Helper()
	return compile(t, func(s string) string {
		var env map[string]any
		if err := json.Unmarshal([]byte(s), &env); err != nil {
			t.Fatal(err)
		}
		change(env)
		b, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	})
}

// set sets the value of the child with the idShort, adding a Property if
// there is none.
func set(list any, idShort, value string) {
	children := list.(map[string]any)
	for _, e := range children["value"].([]any) {
		if e := e.(map[string]any); e["idShort"] == idShort {
			e["value"] = value
			return
		}
	}
	children["value"] = append(children["value"].([]any), map[string]any{
		"idShort": idShort, "modelType": "Property", "valueType": "xs:string", "value": value,
	})
}

func forms(env map[string]any, itf, property string) any {
	return dig(env, "submodels", 0, "submodelElements", itf, "value", "InteractionMetadata", "value",
		"properties", "value", property, "value", "forms")
}

func endpoint(env map[string]any, itf string) any {
	return dig(env, "submodels", 0, "submodelElements", itf, "value", "EndpointMetadata")
}

// formSecurity gives voltage_l1's form a security list with the scheme name,
// built like the endpoint's.
func formSecurity(env map[string]any, name string) {
	var security map[string]any
	b, _ := json.Marshal(dig(endpoint(env, "InterfaceHTTP"), "value", "security"))
	_ = json.Unmarshal(b, &security)
	keys := dig(security, "value", 0, "value", "keys").([]any)
	keys[len(keys)-1].(map[string]any)["value"] = name
	form := forms(env, "InterfaceHTTP", "voltage_l1").(map[string]any)
	form["value"] = append(form["value"].([]any), security)
}

func TestFormSecurityReplacesTheEndpoints(t *testing.T) {
	plans := edited(t, func(env map[string]any) { formSecurity(env, "nosec_sc") })
	d := plans[1].Sources[0].Device
	if len(plans[1].Findings) != 0 || len(d.Security) != 1 || d.Security["nosec_sc"] != "nosec" {
		t.Fatalf("security %v, findings %v", d.Security, plans[1].Findings)
	}
	// The AID template's placeholder: an entry without a reference.
	plans = edited(t, func(env map[string]any) {
		form := forms(env, "InterfaceHTTP", "voltage_l1").(map[string]any)
		form["value"] = append(form["value"].([]any), map[string]any{"idShort": "security", "modelType": "SubmodelElementList",
			"typeValueListElement": "ReferenceElement", "value": []any{map[string]any{"modelType": "ReferenceElement"}}})
	})
	if d := plans[1].Sources[0].Device; d.Security["basic_sc"] != "basic" {
		t.Fatalf("security %v, findings %v", d.Security, plans[1].Findings)
	}
}

// opcuaSecurity makes the OPC UA interface's nosec_sc a scheme of the OPC
// UA binding with the terms, given as pairs.
func opcuaSecurity(env map[string]any, scheme string, terms ...string) {
	sc := dig(endpoint(env, "InterfaceOPCUA"), "value", "securityDefinitions", "value", "nosec_sc")
	set(sc, "scheme", scheme)
	for i := 0; i < len(terms); i += 2 {
		set(sc, terms[i], terms[i+1])
	}
}

func TestOPCUASecurity(t *testing.T) {
	plans := edited(t, func(env map[string]any) {
		opcuaSecurity(env, "uav_channelsec", "uav_securityMode", "uav:signAndEncrypt", "uav_securityPolicy", "http://opcfoundation.org/UA/SecurityPolicy#Basic256Sha256")
	})
	o := plans[3].Sources[0].Device.OPCUA
	if len(plans[3].Findings) != 0 || o.Policy != ua.SecurityPolicyURIBasic256Sha256 || o.Mode != ua.MessageSecurityModeSignAndEncrypt || o.Login != nil {
		t.Fatalf("%+v, findings %v", o, plans[3].Findings)
	}
}

func TestNoBase(t *testing.T) {
	// base is optional in AID 1.2, as Studio leaves it out; the hrefs are
	// then absolute.
	plans := edited(t, func(env map[string]any) {
		em := endpoint(env, "InterfaceHTTP").(map[string]any)
		var kept []any
		for _, e := range em["value"].([]any) {
			if e.(map[string]any)["idShort"] != "base" {
				kept = append(kept, e)
			}
		}
		em["value"] = kept
		for _, v := range []string{"l1", "l2", "l3"} {
			set(forms(env, "InterfaceHTTP", "voltage_"+v), "href", "http://pm-200.local:8080/api/measurements/voltage/"+v)
		}
	})
	d := plans[1].Sources[0].Device
	if len(plans[1].Findings) != 0 || d.Base != "http://pm-200.local:8080/" || d.Href != "http://pm-200.local:8080/api/measurements/voltage/l1" {
		t.Fatalf("base %q, href %q, findings %v", d.Base, d.Href, plans[1].Findings)
	}
}

func TestTopicSpellings(t *testing.T) {
	for _, href := range []string{"pm200/000417/power", "/pm200/000417/power",
		"mqtt://broker.local:1883/pm200/000417/power", "mqtt://BROKER.local/pm200/000417/power"} {
		plans := edited(t, func(env map[string]any) { set(forms(env, "InterfaceMQTT", "power_total"), "href", href) })
		if d := plans[0].Sources[0].Device; len(plans[0].Findings) != 0 || d.Href != "pm200/000417/power" {
			t.Errorf("%s: topic %q, findings %v", href, d.Href, plans[0].Findings)
		}
	}
	plans := edited(t, func(env map[string]any) {
		set(forms(env, "InterfaceHTTP", "voltage_l1"), "href", "http://pm-200.local:80/api/measurements/voltage/l1")
		set(endpoint(env, "InterfaceHTTP"), "base", "http://pm-200.local/api/")
	})
	if len(plans[1].Findings) != 0 { // the default port is the same origin
		t.Fatal(plans[1].Findings)
	}
}

func mapping(env map[string]any, index int) any {
	return dig(env, "submodels", 1, "submodelElements", 0, "value", index)
}

func TestFindings(t *testing.T) {
	cases := []struct {
		name    string
		mapping int
		change  func(env map[string]any)
		want    string
	}{
		{"source without sink", 0, func(env map[string]any) {
			set(dig(mapping(env, 0), "value", "Sources", "value", 1), "SourceId", "energy")
		}, "needs a sink"},
		{"duplicate SourceId", 0, func(env map[string]any) {
			set(dig(mapping(env, 0), "value", "Sources", "value", 1), "SourceId", "power_total")
		}, "used twice"},
		{"no reference", 0, func(env map[string]any) {
			sink := dig(mapping(env, 0), "value", "Sinks", "value", 0).(map[string]any)
			sink["value"] = sink["value"].([]any)[1:]
		}, "has no reference"},
		{"NaN polling interval", 1, func(env map[string]any) {
			set(dig(mapping(env, 1), "value", "Sources", "value", 0), "PollingInterval", "NaN")
		}, "PollingInterval"},
		{"empty transformation", 1, func(env map[string]any) {
			delete(dig(mapping(env, 1), "value", "Transformation").(map[string]any), "value")
		}, "Transformation has no value"},
		{"invalid Lua", 1, func(env map[string]any) {
			set(mapping(env, 1), "Transformation", base64.StdEncoding.EncodeToString([]byte("function (")))
		}, "transformation: lua syntax"},
		{"absolute href to another host", 1, func(env map[string]any) {
			set(forms(env, "InterfaceHTTP", "voltage_l1"), "href", "http://10.20.5.5:8080/x")
		}, "leaves the endpoint's base"},
		{"protocol-relative href", 1, func(env map[string]any) {
			set(forms(env, "InterfaceHTTP", "voltage_l1"), "href", "//other.local/x")
		}, "leaves the endpoint's base"},
		{"method other than GET", 1, func(env map[string]any) {
			set(forms(env, "InterfaceHTTP", "voltage_l1"), "htv_methodName", "DELETE")
		}, "read with GET"},
		{"MQTT wildcard", 0, func(env map[string]any) {
			set(forms(env, "InterfaceMQTT", "power_total"), "href", "pm200/+/power")
		}, "without wildcards"},
		{"MQTT href to another broker", 0, func(env map[string]any) {
			set(forms(env, "InterfaceMQTT", "power_total"), "href", "mqtt://other.local:1883/pm200/000417/power")
		}, "leaves the endpoint's base"},
		{"MQTT publish", 0, func(env map[string]any) {
			set(forms(env, "InterfaceMQTT", "power_total"), "mqv_controlPacket", "publish")
		}, "read with subscribe"},
		{"no base, relative href", 1, func(env map[string]any) {
			set(endpoint(env, "InterfaceHTTP"), "base", "")
		}, "has no base"},
		{"no href", 1, func(env map[string]any) {
			set(forms(env, "InterfaceHTTP", "voltage_l1"), "href", "")
		}, "no href"},
		{"htv_headers", 1, func(env map[string]any) {
			form := forms(env, "InterfaceHTTP", "voltage_l1").(map[string]any)
			form["value"] = append(form["value"].([]any), map[string]any{"idShort": "htv_headers", "modelType": "SubmodelElementCollection",
				"value": []any{map[string]any{"idShort": "Accept", "modelType": "Property", "valueType": "xs:string", "value": "text/csv"}}})
		}, "htv_headers"},
		{"MQTT over WebSocket", 0, func(env map[string]any) {
			set(endpoint(env, "InterfaceMQTT"), "base", "wss://broker.local/mqtt")
		}, "not supported yet"},
		{"form security with an undefined scheme", 1, func(env map[string]any) {
			formSecurity(env, "bearer_sc")
		}, "bearer_sc is not in securityDefinitions"},
		{"no security", 1, func(env map[string]any) {
			dig(endpoint(env, "InterfaceHTTP"), "value", "security").(map[string]any)["value"] = []any{}
		}, "refers to no security scheme"},
		{"Modbus write function", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "modv_function", "writeSingleHoldingRegister")
		}, "is read with readCoil"},
		{"Modbus quantity of another type", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "href", "3000?quantity=3")
		}, "takes 2 registers, not quantity 3"},
		{"Modbus without unit", 2, func(env map[string]any) {
			set(endpoint(env, "InterfaceMODBUS"), "base", "modbus+tcp://pm-200.local:502/")
		}, "must be /unit/address"},
		{"Modbus href to another host", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "href", "modbus+tcp://10.20.5.5:502/1/3000?quantity=2")
		}, "leaves the endpoint's base"},
		{"Modbus RTU", 2, func(env map[string]any) {
			set(endpoint(env, "InterfaceMODBUS"), "base", "modbus+rtu://dev/ttyUSB0/1/")
		}, "not supported yet"},
		{"Modbus with basic security", 2, func(env map[string]any) {
			set(dig(endpoint(env, "InterfaceMODBUS"), "value", "securityDefinitions", "value", "nosec_sc"), "scheme", "basic")
		}, "Modbus has no security"},
		{"Modbus integer of 3 registers", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "modv_type", "xsd:integer")
			set(forms(env, "InterfaceMODBUS", "current_l1"), "href", "3000?quantity=3")
		}, "integer with quantity 3 is not supported"},
		{"Modbus string without quantity", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "modv_type", "xsd:string")
			set(forms(env, "InterfaceMODBUS", "current_l1"), "href", "3000")
		}, "string needs a quantity"},
		{"Modbus quantity over 125 registers", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "modv_type", "xsd:string")
			set(forms(env, "InterfaceMODBUS", "current_l1"), "href", "3000?quantity=126")
		}, "not a number from 1 to 125"},
		{"Modbus coil as float", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "modv_function", "readCoil")
		}, "coils and discrete inputs are booleans"},
		{"Modbus timeout", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "modv_timeout", "abc")
		}, "not a number of milliseconds"},
		{"Modbus word order", 2, func(env map[string]any) {
			set(endpoint(env, "InterfaceMODBUS"), "modv_mostSignificantWord", "no")
		}, "modv_mostSignificantWord: \"no\" is not an xs:boolean"},
		{"OPC UA without node ID", 3, func(env map[string]any) {
			set(forms(env, "InterfaceOPCUA", "temperature"), "href", "?name=temperature")
		}, "has no node ID"},
		{"OPC UA node ID", 3, func(env map[string]any) {
			set(forms(env, "InterfaceOPCUA", "temperature"), "href", "?id=ns=x;s=Device.Temperature")
		}, "node ID \"ns=x;s=Device.Temperature\""},
		{"OPC UA other server", 3, func(env map[string]any) {
			set(forms(env, "InterfaceOPCUA", "temperature"), "href", "opc.tcp://10.20.5.5:4840?id=ns=2;s=Device.Temperature")
		}, "leaves the endpoint's base"},
		{"OPC UA over HTTPS", 3, func(env map[string]any) {
			set(endpoint(env, "InterfaceOPCUA"), "base", "opc.https://pm-200.local:4843")
		}, "not supported yet"},
		{"OPC UA security", 3, func(env map[string]any) {
			set(dig(endpoint(env, "InterfaceOPCUA"), "value", "securityDefinitions", "value", "nosec_sc"), "scheme", "basic")
		}, "security scheme nosec_sc (basic) is not supported for OPC UA"},
		{"OPC UA login on a signed channel", 3, func(env map[string]any) {
			opcuaSecurity(env, "uav_authentication", "uav_userIdentityToken", "username")
		}, "needs a channel with uav_securityMode SignAndEncrypt"},
		{"OPC UA deprecated policy", 3, func(env map[string]any) {
			opcuaSecurity(env, "uav_channelsec", "uav_securityMode", "Sign", "uav_securityPolicy", "Basic256")
		}, "uav_securityPolicy \"Basic256\" is not"},
		{"Modbus type", 2, func(env map[string]any) {
			set(forms(env, "InterfaceMODBUS", "current_l1"), "modv_type", "xsd:hexBinary")
		}, "hexBinary with quantity 2 is not supported"},
		{"AID 1.0", 0, func(env map[string]any) {
			key := dig(env, "submodels", 0, "semanticId", "keys", 0).(map[string]any)
			key["value"] = "https://admin-shell.io/idta/AssetInterfacesDescription/1/0/Submodel"
		}, "not of version 1.2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			findings := edited(t, c.change)[c.mapping].Findings
			if !strings.Contains(strings.Join(findings, "\n"), c.want) {
				t.Fatalf("findings %v, want %q", findings, c.want)
			}
		})
	}
}

func TestChildOfPropertyIsAnAASSource(t *testing.T) {
	plans := edited(t, func(env map[string]any) {
		ref := dig(mapping(env, 1), "value", "Sources", "value", 0, "value", "Source", "value").(map[string]any)
		ref["keys"] = append(ref["keys"].([]any), map[string]any{"type": "Property", "value": "title"})
	})
	src := plans[1].Sources[0]
	if len(plans[1].Findings) != 0 || src.Device != nil ||
		src.Path != "InterfaceHTTP.InteractionMetadata.properties.voltage_l1.title" {
		t.Fatalf("source %+v, findings %v", src, plans[1].Findings)
	}
}

func TestBindingIsFingerprinted(t *testing.T) {
	base := compile(t, nil)
	changed := edited(t, func(env map[string]any) {
		key := dig(env, "submodels", 0, "submodelElements", "InterfaceHTTP", "supplementalSemanticIds", 0, "keys", 0).(map[string]any)
		key["value"] = "http://www.w3.org/2011/mqtt"
	})
	if changed[1].Fingerprint == base[1].Fingerprint {
		t.Fatal("a changed binding kept the fingerprint")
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

func TestModbusTerms(t *testing.T) {
	plans := edited(t, func(env map[string]any) {
		set(endpoint(env, "InterfaceMODBUS"), "base", "modbus+tcp://pm-200.local/1/")
		set(endpoint(env, "InterfaceMODBUS"), "modv_mostSignificantWord", "0")
		l1 := forms(env, "InterfaceMODBUS", "current_l1")
		// Deprecated and ignored: the address is sent as written.
		set(l1, "modv_zeroBasedAddressing", "false")
		set(l1, "modv_timeout", "250")
		set(l1, "modv_mostSignificantByte", "0")
		l2 := forms(env, "InterfaceMODBUS", "current_l2")
		set(l2, "modv_entity", "Coil") // over modv_function
		set(l2, "modv_type", "xsd:boolean")
		set(l2, "href", "0?quantity=2000")
	})
	if len(plans[2].Findings) != 0 {
		t.Fatal(plans[2].Findings)
	}
	want := aid.Modbus{Host: "pm-200.local:502", Unit: 1, Function: aid.ReadHoldingRegisters, Address: 3000,
		Quantity: 2, Type: "float", SwapBytes: true, SwapWords: true, Timeout: 250 * time.Millisecond}
	if m := *plans[2].Sources[0].Device.Modbus; m != want {
		t.Errorf("current_l1: %+v", m)
	}
	if m := plans[2].Sources[1].Device.Modbus; m.Function != aid.ReadCoils || m.Quantity != 2000 || m.SwapBytes || !m.SwapWords {
		t.Errorf("current_l2: %+v", m)
	}
}

func TestOPCUAPolledUnlessObservable(t *testing.T) {
	plans := edited(t, func(env map[string]any) {
		set(dig(env, "submodels", 0, "submodelElements", "InterfaceOPCUA", "value", "InteractionMetadata", "value",
			"properties", "value", "temperature"), "observable", "false")
		set(forms(env, "InterfaceOPCUA", "temperature"), "href", "opc.tcp://pm-200.local/ua?id=ns%3D2%3Bs%3DDevice.Temperature")
		set(endpoint(env, "InterfaceOPCUA"), "base", "opc.tcp://pm-200.local/ua")
	})
	src := plans[3].Sources[0]
	want := aid.OPCUA{Endpoint: "opc.tcp://pm-200.local:4840/ua", Host: "pm-200.local:4840", NodeID: "ns=2;s=Device.Temperature"}
	if len(plans[3].Findings) != 0 || src.Interval != options.DefaultPolling || *src.Device.OPCUA != want {
		t.Fatalf("findings %v, %+v %+v", plans[3].Findings, src, src.Device.OPCUA)
	}
}

func TestReads(t *testing.T) {
	const aid = "urn:studio:test:sm:asset-interfaces:aid"
	const sinks = "urn:studio:test:sm:asset-interfaces:operational-data"
	// The AIMC and the AID, also of the bindings that are not supported yet,
	// so that fixing the AID recompiles the plan. The sink submodel that
	// DataLink writes to is only used.
	for _, p := range compile(t, nil) {
		if !slices.Equal(p.Reads, []string{aimcID, aid}) || !slices.Equal(p.Uses, []string{sinks}) {
			t.Errorf("%s reads %v, uses %v", p.ID, p.Reads, p.Uses)
		}
	}
	// Mapping 1 reads its first source from the sink submodel instead.
	source := func(path ...string) func(env map[string]any) {
		return func(env map[string]any) {
			ref := dig(mapping(env, 1), "value", "Sources", "value", 0, "value", "Source", "value").(map[string]any)
			keys := []any{map[string]any{"type": "Submodel", "value": sinks}}
			for _, idShort := range path {
				keys = append(keys, map[string]any{"type": "SubmodelElementCollection", "value": idShort})
			}
			keys[len(keys)-1].(map[string]any)["type"] = "Property"
			ref["keys"] = keys
		}
	}
	cases := []struct {
		name   string
		change func(env map[string]any)
		valid  bool
		reads  []string
		uses   []string
	}{
		{"sink submodel missing", func(env map[string]any) {
			dig(env, "submodels", 3).(map[string]any)["id"] = "urn:elsewhere"
		}, false, []string{aimcID, aid, sinks}, nil},
		{"sink not a Property", func(env map[string]any) {
			average := dig(env, "submodels", 3, "submodelElements", "Voltage", "value", "Average").(map[string]any)
			average["modelType"] = "Range"
			delete(average, "value")
		}, false, []string{aimcID, aid, sinks}, []string{sinks}},
		{"AAS source", source("Voltage", "Average"), true, []string{aimcID, aid}, []string{sinks}},
		{"AAS source in another submodel", func(env map[string]any) {
			source("Voltage", "Average")(env)
			ref := dig(mapping(env, 1), "value", "Sources", "value", 0, "value", "Source", "value", "keys", 0).(map[string]any)
			ref["value"] = "urn:other"
			other := maps.Clone(dig(env, "submodels", 3).(map[string]any))
			other["id"] = "urn:other"
			env["submodels"] = append(env["submodels"].([]any), other)
		}, true, []string{aimcID, aid}, []string{"urn:other", sinks}},
		{"AAS source element missing", source("Voltage", "Missing"), false, []string{aimcID, sinks, aid}, []string{sinks}},
		{"source submodel missing", func(env map[string]any) {
			source("Voltage", "Average")(env)
			dig(env, "submodels", 3).(map[string]any)["id"] = "urn:elsewhere"
		}, false, []string{aimcID, sinks, aid}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := edited(t, c.change)[1]
			if (len(p.Findings) == 0) != c.valid || !slices.Equal(p.Reads, c.reads) || !slices.Equal(p.Uses, c.uses) {
				t.Errorf("reads %v, uses %v, findings %v", p.Reads, p.Uses, p.Findings)
			}
		})
	}
}

// interfaceRef refers to the demo AID's interface, or to a property of it.
func interfaceRef(path ...string) types.IReference {
	keys := []types.IKey{types.NewKey(types.KeyTypesSubmodel, "urn:studio:test:sm:asset-interfaces:aid")}
	for _, p := range path {
		keys = append(keys, types.NewKey(types.KeyTypesSubmodelElementCollection, p))
	}
	return types.NewReference(types.ReferenceTypesModelReference, keys)
}

func TestInterfaceOf(t *testing.T) {
	_, get := demo(t, func(s string) string {
		var env map[string]any
		_ = json.Unmarshal([]byte(s), &env)
		opcuaSecurity(env, "uav_channelsec", "uav_securityMode", "Sign", "uav_securityPolicy", "Basic256Sha256")
		b, _ := json.Marshal(env)
		return string(b)
	})
	itf, err := plan.InterfaceOf(interfaceRef("InterfaceOPCUA"), get)
	if err != nil || itf.Binding != aid.BindingOPCUA || itf.Interface != "InterfaceOPCUA" ||
		itf.OPCUA.Policy != ua.SecurityPolicyURIBasic256Sha256 || itf.OPCUA.Mode != ua.MessageSecurityModeSign || itf.OPCUA.Endpoint == "" {
		t.Fatalf("OPC UA: %+v, %v", itf, err)
	}
	if itf, err := plan.InterfaceOf(interfaceRef("InterfaceMQTT"), get); err != nil || itf.Binding != aid.BindingMQTT || itf.Base == "" || len(itf.Security) == 0 {
		t.Fatalf("MQTT: %+v, %v", itf, err)
	}
	for path, want := range map[string]string{
		"InterfaceHTTP":                  "can not be browsed",
		"InterfaceMQTT/EndpointMetadata": "points to no AID interface",
		"InterfaceMissing":               "InterfaceMissing",
	} {
		if _, err := plan.InterfaceOf(interfaceRef(strings.Split(path, "/")...), get); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	// Interfaces that can not be browsed.
	for name, c := range map[string]struct {
		edit func(env map[string]any)
		ref  types.IReference
		want string
	}{
		"MQTT with bearer": {func(env map[string]any) {
			set(dig(endpoint(env, "InterfaceMQTT"), "value", "securityDefinitions", "value", "nosec_sc"), "scheme", "bearer")
		}, interfaceRef("InterfaceMQTT"), "(bearer) is not supported yet"},
		"OPC UA with a certificate login": {func(env map[string]any) {
			opcuaSecurity(env, "uav_authentication", "uav_userIdentityToken", "certificate")
		}, interfaceRef("InterfaceOPCUA"), "not supported yet"},
		"no base": {func(env map[string]any) {
			set(endpoint(env, "InterfaceMQTT"), "base", "")
		}, interfaceRef("InterfaceMQTT"), "has no base"},
		"AID 1.0": {func(env map[string]any) {
			sm := dig(env, "submodels", 0).(map[string]any)
			key := dig(sm, "semanticId", "keys", 0).(map[string]any)
			key["value"] = strings.Replace(key["value"].(string), "1/2/Submodel", "1/0/Submodel", 1)
		}, interfaceRef("InterfaceMQTT"), "is not of version 1.2"},
	} {
		_, get := demo(t, func(s string) string {
			var env map[string]any
			_ = json.Unmarshal([]byte(s), &env)
			c.edit(env)
			b, _ := json.Marshal(env)
			return string(b)
		})
		if _, err := plan.InterfaceOf(c.ref, get); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A submodel that is not an AID.
	if _, err := plan.InterfaceOf(types.NewReference(types.ReferenceTypesModelReference, []types.IKey{
		types.NewKey(types.KeyTypesSubmodel, aimcID), types.NewKey(types.KeyTypesSubmodelElementCollection, "MappingConfigurations")}), get); err == nil ||
		!strings.Contains(err.Error(), "points to no AID interface") {
		t.Errorf("not an AID: %v", err)
	}
}

func TestFreshness(t *testing.T) {
	sm, get := demo(t, nil)
	before := compile(t, nil)
	o := options
	limits := plan.Freshness{MaxSilence: 5 * time.Second}
	o.Freshness = map[string]map[string]plan.Freshness{
		before[0].ID: {"power_total": limits}, before[1].ID: {"absent": limits},
	}
	after, err := plan.Compile(sm, get, o)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range before {
		if (after[i].Fingerprint != p.Fingerprint) != (i == 0) {
			t.Fatalf("unexpected restart for %s", p.ID)
		}
		for j, src := range p.Sources {
			want := src
			if i == 0 && j == 0 {
				want.Freshness = limits
			}
			got := after[i].Sources[j]
			if got.Freshness != want.Freshness || got.Interval != src.Interval || got.Sampling != src.Sampling {
				t.Fatalf("%s source %+v", p.ID, got)
			}
		}
	}
	o.Freshness[before[0].ID] = map[string]plan.Freshness{"energy_total": limits}
	moved, err := plan.Compile(sm, get, o)
	if err != nil || moved[0].Fingerprint == after[0].Fingerprint {
		t.Fatalf("moving the limit should restart the mapping: %v", err)
	}
}

func TestOutputPolicy(t *testing.T) {
	before := compile(t, nil)
	sm, get := demo(t, nil)
	o := options
	policy := plan.OutputPolicy{RequireGood: true, MaxInputSkew: time.Second}
	o.OutputPolicy = map[string]map[string]plan.OutputPolicy{
		before[0].ID: {before[0].Sinks[0].ID: policy}, before[1].ID: {"absent": policy},
	}
	after, err := plan.Compile(sm, get, o)
	if err != nil {
		t.Fatal(err)
	}
	if after[0].Sinks[0].Policy != policy || after[0].Sinks[1].Policy != (plan.OutputPolicy{}) || after[0].Fingerprint == before[0].Fingerprint || after[1].Fingerprint != before[1].Fingerprint {
		t.Fatal("only the matching sink should change")
	}
}
