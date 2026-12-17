// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/gopcua/opcua/ua"

	"github.com/eclipse-basyx/basyx-datalink/internal/modbussim"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/opcuasim"
)

const setpointsID = "urn:test:sm:setpoints"

// TestWritesToDevices: a change of an AAS element, which DataLink learns
// from the feed, is written to a Modbus register, an HTTP endpoint, an MQTT
// topic and an OPC UA node; the value at the start is not.
func TestWritesToDevices(t *testing.T) {
	url := basyx(t, false, "", noProvider).url
	waitForDemo(t, client.Server{HTTPClient: http.DefaultClient, BaseURL: url})

	// The devices, in this process.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	device := modbussim.New()
	device.SetHolding(4000, 0, 0)
	go func() { _ = device.Serve(l) }()
	register := func() float32 {
		hi, _ := device.Holding(4000)
		lo, _ := device.Holding(4001)
		return math.Float32frombits(uint32(hi)<<16 | uint32(lo))
	}
	web := &httpDevice{}
	srv := httptest.NewServer(web)
	t.Cleanup(srv.Close)
	broker := mqtttest.New(t, "")
	opcua, opcuaHost, err := opcuasim.NewLocal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opcua.Close() })
	opcua.Set("Setpoint", 0.0)
	for _, a := range []ua.AttributeID{ua.AttributeIDAccessLevel, ua.AttributeIDUserAccessLevel} {
		opcua.SetAttribute("Setpoint", a, uint8(ua.AccessLevelTypeCurrentRead|ua.AccessLevelTypeCurrentWrite))
	}

	// The setpoint, in a submodel of its own.
	postSubmodel(t, url+"/submodels", map[string]any{
		"modelType": "Submodel", "id": setpointsID, "idShort": "Setpoints",
		"submodelElements": []any{map[string]any{"modelType": "Property", "idShort": "Setpoint", "valueType": "xs:double", "value": "1"}},
	})

	// Each interface of the AID points to its device and gets a writable
	// property, setpoint: for Modbus a float in holding registers 4000-4001.
	aid := getJSON(t, http.DefaultClient, url, aidID)
	setBase(aid, "InterfaceMODBUS", "modbus+tcp://"+l.Addr().String()+"/1/")
	addProperty(aid, "InterfaceMODBUS", "current_l1", map[string]string{"href": "4000?quantity=2", "modv_function": "writeMultipleHoldingRegisters"})
	setBase(aid, "InterfaceHTTP", srv.URL+"/api/")
	noSecurity(aid, "InterfaceHTTP")
	addProperty(aid, "InterfaceHTTP", "voltage_l1", map[string]string{"href": "setpoint", "htv_methodName": "PUT"})
	setBase(aid, "InterfaceMQTT", "mqtt://"+broker.Addr)
	addProperty(aid, "InterfaceMQTT", "power_total", map[string]string{"href": "pm200/setpoint", "mqv_controlPacket": "publish"})
	setBase(aid, "InterfaceOPCUA", "opc.tcp://"+opcuaHost)
	addProperty(aid, "InterfaceOPCUA", "temperature", map[string]string{"href": "?id=ns=2;s=Setpoint"})
	putJSON(t, http.DefaultClient, url, aidID, aid)

	// A mapping from the setpoint to the four properties, after the demo's
	// four.
	interfaces := []string{"InterfaceMODBUS", "InterfaceHTTP", "InterfaceMQTT", "InterfaceOPCUA"}
	var sinks []sink
	for _, i := range interfaces {
		sinks = append(sinks, sink{i, reference(aidID, i, "InteractionMetadata", "properties", "setpoint")})
	}
	aimc := getJSON(t, http.DefaultClient, url, aimcID)
	mappings := aimc["submodelElements"].([]any)[0].(map[string]any)
	mappings["value"] = append(mappings["value"].([]any), writeMapping(mappings["value"].([]any)[0], reference(setpointsID, "Setpoint"), sinks))
	putJSON(t, http.DefaultClient, url, aimcID, aimc)

	allow := ""
	for i, origin := range []string{"modbus+tcp://" + l.Addr().String(), srv.URL, "mqtt://" + broker.Addr, "opc.tcp://" + opcuaHost} {
		allow += fmt.Sprintf(`      - aid: %s
        interface: %s
        origin: %s
        properties: [setpoint]
        from: [%s]
`, aidID, interfaces[i], origin, setpointsID)
	}
	out := startDataLink(t, fmt.Sprintf(`aas:
  submodelRepository: %s
allowlist:
  - 127.0.0.1
devices:
  writes:
    allow:
%sevents:
  source: feed
  feed:
    interval: 200ms
  resync: 10m
`, url, allow))
	plan := aimcID + "#4"
	out.waitFor(t, "plan started", plan, 1)
	// The value at the start is taken silently.
	time.Sleep(3 * time.Second)
	if n := out.count("device write", plan); n != 0 || register() != 0 || len(web.got()) != 0 || len(broker.Published()) != 0 {
		t.Fatalf("%d writes at the start, register %v", n, register())
	}

	patch := func(value string) { patchSetpoint(t, url, setpointsID, value) }
	patch("21.5")
	out.waitFor(t, "device write", plan, len(interfaces))
	if got := results(out, plan); !maps.Equal(got, map[string]string{"InterfaceMODBUS": "written", "InterfaceHTTP": "written", "InterfaceMQTT": "written", "InterfaceOPCUA": "written"}) {
		t.Fatalf("results %v", got)
	}
	if register() != 21.5 || opcua.Value("Setpoint") != 21.5 {
		t.Errorf("register %v, node %v", register(), opcua.Value("Setpoint"))
	}
	if got := web.got(); !slices.Equal(got, []string{"PUT /api/setpoint application/json 21.5"}) {
		t.Errorf("HTTP %q", got)
	}
	if got := broker.Published(); len(got) != 1 || got[0].Topic != "pm200/setpoint" || got[0].Payload != "21.5" {
		t.Errorf("MQTT %+v", got)
	}

	// The Modbus device refuses the next value: that sink is refused and
	// not sent again, the others are written.
	device.RefuseWrites(3)
	patch("22")
	out.waitFor(t, "device write", plan, 2*len(interfaces))
	time.Sleep(3 * time.Second)
	if got := results(out, plan); got["InterfaceMODBUS"] != "refused" || got["InterfaceHTTP"] != "written" || got["InterfaceOPCUA"] != "written" {
		t.Errorf("results %v", got)
	}
	if n := out.count("device write", plan); n != 2*len(interfaces) || register() != 21.5 || opcua.Value("Setpoint") != 22.0 || len(web.got()) != 2 || len(broker.Published()) != 2 {
		t.Errorf("%d writes, register %v, node %v", n, register(), opcua.Value("Setpoint"))
	}
}

// TestWritesChainThroughAAS: DataLink writes the PM-200's power, which it
// wrote to the AAS itself, on to the setpoint of a fan, another asset, but
// not back to the PM-200, which reports it over MQTT and would get it as a
// command on another topic: a loop (#50).
func TestWritesChainThroughAAS(t *testing.T) {
	url := basyx(t, false, "", noProvider).url
	waitForDemo(t, client.Server{HTTPClient: http.DefaultClient, BaseURL: url})
	fan := &httpDevice{}
	srv := httptest.NewServer(fan)
	t.Cleanup(srv.Close)
	broker := mqtttest.New(t, "")

	// The PM-200 reports its power over MQTT and takes a setpoint on
	// another topic.
	aid := getJSON(t, http.DefaultClient, url, aidID)
	setBase(aid, "InterfaceMQTT", "mqtt://"+broker.Addr)
	addProperty(aid, "InterfaceMQTT", "power_total", map[string]string{"href": "pm200/setpoint", "mqv_controlPacket": "publish"})
	putJSON(t, http.DefaultClient, url, aidID, aid)
	// The fan is an asset of its own, with an AID of its own.
	const fanID = "urn:test:sm:fan-aid"
	fanAID := getJSON(t, http.DefaultClient, url, aidID)
	fanAID["id"], fanAID["idShort"] = fanID, "FanInterfaces"
	setBase(fanAID, "InterfaceHTTP", srv.URL+"/api/")
	noSecurity(fanAID, "InterfaceHTTP")
	addProperty(fanAID, "InterfaceHTTP", "voltage_l1", map[string]string{"href": "setpoint", "htv_methodName": "PUT"})
	postSubmodel(t, url+"/submodels", fanAID)

	// Two mappings from the power that the demo's MQTT mapping writes: to
	// the fan, and back to the PM-200.
	power := reference(operational, "Power", "Total")
	aimc := getJSON(t, http.DefaultClient, url, aimcID)
	mappings := aimc["submodelElements"].([]any)[0].(map[string]any)
	first := mappings["value"].([]any)[0]
	mappings["value"] = append(mappings["value"].([]any),
		writeMapping(first, power, []sink{{"fan", reference(fanID, "InterfaceHTTP", "InteractionMetadata", "properties", "setpoint")}}),
		writeMapping(first, power, []sink{{"pm200", reference(aidID, "InterfaceMQTT", "InteractionMetadata", "properties", "setpoint")}}))
	putJSON(t, http.DefaultClient, url, aimcID, aimc)

	out := startDataLink(t, fmt.Sprintf(`aas:
  submodelRepository: %s
allowlist:
  - 127.0.0.1
devices:
  writes:
    allow:
      - aid: %s
        interface: InterfaceHTTP
        origin: %s
        properties: [setpoint]
        from: [%s]
      - aid: %s
        interface: InterfaceMQTT
        origin: mqtt://%s
        properties: [setpoint]
        from: [%s]
events:
  source: feed
  feed:
    interval: 200ms
  resync: 10m
`, url, fanID, srv.URL, operational, aidID, broker.Addr, operational))
	toFan, back := aimcID+"#4", aimcID+"#5"
	out.waitFor(t, "plan started", toFan, 1)
	out.waitFor(t, "plan started", back, 1)
	deadline := time.Now().Add(20 * time.Second)
	for broker.Count("pm200/000417/power") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the power topic is not subscribed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The values at the start are taken silently.
	time.Sleep(3 * time.Second)

	broker.Publish("pm200/000417/power", "1500")
	deadline = time.Now().Add(20 * time.Second)
	for len(fan.got()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the fan got nothing; log:\n%s", out.buf.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := fan.got(); !slices.Equal(got, []string{"PUT /api/setpoint application/json 1500"}) {
		t.Errorf("fan %q", got)
	}
	out.waitFor(t, "plan failing", back, 1)
	time.Sleep(2 * time.Second)
	if got := broker.Published(); len(got) != 0 {
		t.Errorf("the PM-200 got its own power back: %+v", got)
	}
}

// patchSetpoint sets the value of the double Setpoint in the submodel.
func patchSetpoint(t *testing.T, url, submodel, value string) {
	t.Helper()
	p := types.NewProperty(types.DataTypeDefXSDDouble)
	idShort := "Setpoint"
	p.SetIDShort(&idShort)
	p.SetValue(&value)
	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}
	if err := submodelrepository.PatchSubmodelElementByPathValueOnly(context.Background(), server, submodel, "Setpoint", p); err != nil {
		t.Fatal(err)
	}
}

// httpDevice records the writes it gets: method, path, content type and
// body. The demo's mappings also read from it, which it does not record.
type httpDevice struct {
	mu       sync.Mutex
	requests []string
}

func (d *httpDevice) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(b)}, " "))
	d.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (d *httpDevice) got() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.requests)
}

// results gives the last result of the plan's device writes by SinkId.
func results(l *logs, plan string) map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	got := map[string]string{}
	for line := range strings.SplitSeq(l.buf.String(), "\n") {
		var r struct{ Msg, Plan, Sink, Result string }
		if json.Unmarshal([]byte(line), &r) == nil && r.Msg == "device write" && r.Plan == plan {
			got[r.Sink] = r.Result
		}
	}
	return got
}

// reference is a ModelReference to the Property at the end of the keys,
// the first key a submodel and the others collections.
func reference(keys ...string) map[string]any {
	var k []any
	for i, v := range keys {
		typ := "SubmodelElementCollection"
		switch {
		case i == 0:
			typ = "Submodel"
		case i == len(keys)-1:
			typ = "Property"
		}
		k = append(k, map[string]any{"type": typ, "value": v})
	}
	return map[string]any{"type": "ModelReference", "keys": k}
}

// setBase points the AID's interface to the device.
func setBase(aid map[string]any, iface, base string) {
	for _, e := range child(child(aid["submodelElements"], iface)["value"], "EndpointMetadata")["value"].([]any) {
		if e := e.(map[string]any); e["idShort"] == "base" {
			e["value"] = base
		}
	}
}

// noSecurity makes the AID's interface use its scheme nosec_sc, so that
// DataLink needs no credential for it.
func noSecurity(aid map[string]any, iface string) {
	for _, e := range child(child(aid["submodelElements"], iface)["value"], "EndpointMetadata")["value"].([]any) {
		if e := e.(map[string]any); e["idShort"] == "security" {
			for _, r := range e["value"].([]any) {
				keys := r.(map[string]any)["value"].(map[string]any)["keys"].([]any)
				keys[0].(map[string]any)["value"] = aid["id"]
				keys[len(keys)-1].(map[string]any)["value"] = "nosec_sc"
			}
		}
	}
}

// addProperty adds the property setpoint to the AID's interface: a copy
// of another property with the forms changed.
func addProperty(aid map[string]any, iface, from string, forms map[string]string) {
	properties := child(child(child(aid["submodelElements"], iface)["value"], "InteractionMetadata")["value"], "properties")
	var p map[string]any
	b, _ := json.Marshal(child(properties["value"], from))
	_ = json.Unmarshal(b, &p)
	p["idShort"] = "setpoint"
	for key, value := range forms {
		child(child(p["value"], "forms")["value"], key)["value"] = value
	}
	properties["value"] = append(properties["value"].([]any), p)
}

type sink struct {
	id        string
	reference map[string]any
}

// writeMapping is a copy of the mapping, which has no transformation,
// with the sinks, each with a source of the same ID that reads source.
func writeMapping(mapping any, source map[string]any, sinks []sink) map[string]any {
	var m map[string]any
	b, _ := json.Marshal(mapping)
	_ = json.Unmarshal(b, &m)
	entry := func(list map[string]any, ref, idKey, id string, value map[string]any) any {
		var e map[string]any
		b, _ := json.Marshal(list["value"].([]any)[0])
		_ = json.Unmarshal(b, &e)
		for _, f := range e["value"].([]any) {
			switch f := f.(map[string]any); f["idShort"] {
			case ref:
				f["value"] = value
			case idKey:
				f["value"] = id
			}
		}
		return e
	}
	sources, list := child(m["value"], "Sources"), child(m["value"], "Sinks")
	var from, to []any
	for _, s := range sinks {
		from = append(from, entry(sources, "Source", "SourceId", s.id, source))
		to = append(to, entry(list, "Sink", "SinkId", s.id, s.reference))
	}
	sources["value"], list["value"] = from, to
	return m
}

func child(list any, idShort string) map[string]any {
	for _, e := range list.([]any) {
		if e := e.(map[string]any); e["idShort"] == idShort {
			return e
		}
	}
	panic("no " + idShort)
}

func postSubmodel(t *testing.T, url string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("POST %s: %s", url, resp.Status)
	}
}
