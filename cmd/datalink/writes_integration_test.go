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
	"math"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/modbussim"
)

const setpointsID = "urn:test:sm:setpoints"

// TestWritesToDevices: a change of an AAS element, which DataLink learns
// from the feed, is written to a Modbus register; the value at the start is
// not.
func TestWritesToDevices(t *testing.T) {
	url := basyx(t, false, "", noProvider).url
	waitForDemo(t, client.Server{HTTPClient: http.DefaultClient, BaseURL: url})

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

	// The setpoint, in a submodel of its own.
	postSubmodel(t, url+"/submodels", map[string]any{
		"modelType": "Submodel", "id": setpointsID, "idShort": "Setpoints",
		"submodelElements": []any{map[string]any{"modelType": "Property", "idShort": "Setpoint", "valueType": "xs:double", "value": "1"}},
	})

	// The AID's Modbus interface points to the simulator and gets a
	// writable property, setpoint, a float in holding registers 4000-4001.
	aid := getJSON(t, http.DefaultClient, url, aidID)
	modbus := child(aid["submodelElements"], "InterfaceMODBUS")
	for _, e := range child(modbus["value"], "EndpointMetadata")["value"].([]any) {
		if e := e.(map[string]any); e["idShort"] == "base" {
			e["value"] = "modbus+tcp://" + l.Addr().String() + "/1/"
		}
	}
	properties := child(child(modbus["value"], "InteractionMetadata")["value"], "properties")
	var setpoint map[string]any
	b, _ := json.Marshal(child(properties["value"], "current_l1"))
	_ = json.Unmarshal(b, &setpoint)
	setpoint["idShort"] = "setpoint"
	for _, e := range child(setpoint["value"], "forms")["value"].([]any) {
		switch e := e.(map[string]any); e["idShort"] {
		case "href":
			e["value"] = "4000?quantity=2"
		case "modv_function":
			e["value"] = "writeMultipleHoldingRegisters"
		}
	}
	properties["value"] = append(properties["value"].([]any), setpoint)
	putJSON(t, http.DefaultClient, url, aidID, aid)

	// A mapping from the setpoint to the property, after the demo's four.
	aimc := getJSON(t, http.DefaultClient, url, aimcID)
	mappings := aimc["submodelElements"].([]any)[0].(map[string]any)
	var m map[string]any
	b, _ = json.Marshal(mappings["value"].([]any)[0])
	_ = json.Unmarshal(b, &m)
	reference := func(keys ...string) map[string]any {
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
	for _, list := range []struct{ name, ref, id string }{{"Sources", "Source", "SourceId"}, {"Sinks", "Sink", "SinkId"}} {
		l := child(m["value"], list.name)
		l["value"] = l["value"].([]any)[:1]
		for _, e := range l["value"].([]any)[0].(map[string]any)["value"].([]any) {
			switch e := e.(map[string]any); e["idShort"] {
			case list.ref:
				if list.ref == "Source" {
					e["value"] = reference(setpointsID, "Setpoint")
				} else {
					e["value"] = reference(aidID, "InterfaceMODBUS", "InteractionMetadata", "properties", "setpoint")
				}
			case list.id:
				e["value"] = "setpoint"
			}
		}
	}
	mappings["value"] = append(mappings["value"].([]any), m)
	putJSON(t, http.DefaultClient, url, aimcID, aimc)

	out := startDataLink(t, fmt.Sprintf(`aas:
  submodelRepository: %s
allowlist:
  - 127.0.0.1
devices:
  writes:
    allow:
      - aid: %s
        interface: InterfaceMODBUS
        origin: modbus+tcp://%s
        properties: [setpoint]
        from: [%s]
events:
  source: feed
  feed:
    interval: 200ms
  resync: 10m
`, url, aidID, l.Addr().String(), setpointsID))
	plan := aimcID + "#4"
	out.waitFor(t, "plan started", plan, 1)
	// The value at the start is taken silently.
	time.Sleep(3 * time.Second)
	if n := out.count("device write", plan); n != 0 || register() != 0 {
		t.Fatalf("%d writes at the start, register %v", n, register())
	}

	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}
	patch := func(value string) {
		p := types.NewProperty(types.DataTypeDefXSDDouble)
		idShort := "Setpoint"
		p.SetIDShort(&idShort)
		p.SetValue(&value)
		if err := submodelrepository.PatchSubmodelElementByPathValueOnly(context.Background(), server, setpointsID, "Setpoint", p); err != nil {
			t.Fatal(err)
		}
	}
	patch("21.5")
	deadline := time.Now().Add(20 * time.Second)
	for register() != 21.5 {
		if time.Now().After(deadline) {
			out.waitFor(t, "device write", plan, 1) // fails with the log
			t.Fatalf("register %v", register())
		}
		time.Sleep(50 * time.Millisecond)
	}
	out.waitFor(t, "device write", plan, 1)
	if v := out.value("device write", "result"); v != "written" {
		t.Errorf("result %q", v)
	}

	// The device refuses the next value: the plan is failing, and the value
	// is not sent again.
	device.RefuseWrites(3)
	patch("22")
	out.waitFor(t, "device write", plan, 2)
	time.Sleep(3 * time.Second)
	if n := out.count("device write", plan); n != 2 || register() != 21.5 {
		t.Errorf("%d writes, register %v", n, register())
	}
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
