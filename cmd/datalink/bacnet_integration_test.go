// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"context"

	"fmt"
	"net/http"

	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"

	bacserver "github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
)

func TestBACnet(t *testing.T) {
	url := basyx(t, false, "", noProvider).url
	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}
	waitForDemo(t, server)
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 1234, Name: "heater", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	var setpoint *object.Point
	for i, v := range []float32{12, 13, 14, 50, 21} {
		point, err := object.NewAnalogValue(object.PointConfig{Instance: uint32(i), Name: fmt.Sprintf("point%d", i), Units: 62, Value: v, Commandable: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := dev.Add(point); err != nil {
			t.Fatal(err)
		}
		setpoint = point
	}
	peer, err := bacserver.New(dev, bacserver.WithLocalAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	postSubmodel(t, url+"/submodels", map[string]any{
		"modelType": "Submodel", "id": setpointsID, "idShort": "Setpoints",
		"submodelElements": []any{map[string]any{"modelType": "Property", "idShort": "Setpoint", "valueType": "xs:double", "value": "1"}},
	})

	aid := getJSON(t, http.DefaultClient, url, aidID)
	itf := child(aid["submodelElements"], "InterfaceMODBUS")
	const binding = "http://www.w3.org/2022/bacnet"
	itf["supplementalSemanticIds"].([]any)[0].(map[string]any)["keys"].([]any)[0].(map[string]any)["value"] = binding
	setBase(aid, "InterfaceMODBUS", "bacnet://1234")
	addProperty(aid, "InterfaceMODBUS", "current_l1", nil)
	properties := child(child(itf["value"], "InteractionMetadata")["value"], "properties")["value"]
	for i, name := range []string{"current_l1", "current_l2", "current_l3", "frequency", "setpoint"} {
		form := child(child(properties, name)["value"], "forms")
		child(form["value"], "href")["value"] = fmt.Sprintf("/2,%d/85", i)
		if i < 3 {
			continue
		}
		service := "SubscribeCOV"
		if name == "setpoint" {
			service = "WriteProperty"
		}
		form["value"] = append(form["value"].([]any),
			map[string]any{"modelType": "Property", "idShort": "bacv_useService", "valueType": "xs:string", "value": service},
			map[string]any{"modelType": "SubmodelElementCollection", "idShort": "bacv_hasDataType", "supplementalSemanticIds": []any{map[string]any{"type": "ExternalReference", "keys": []any{map[string]any{"type": "GlobalReference", "value": binding + "#Real"}}}}})
	}
	putJSON(t, http.DefaultClient, url, aidID, aid)

	aimc := getJSON(t, http.DefaultClient, url, aimcID)
	mappings := aimc["submodelElements"].([]any)[0].(map[string]any)
	mappings["value"] = append(mappings["value"].([]any), writeMapping(mappings["value"].([]any)[0], reference(setpointsID, "Setpoint"),
		[]sink{{"master", reference(aidID, "InterfaceMODBUS", "InteractionMetadata", "properties", "setpoint")}}))
	putJSON(t, http.DefaultClient, url, aimcID, aimc)

	out := startDataLink(t, fmt.Sprintf(`aas:
  submodelRepository: %[1]s
allowlist:
  - 127.0.0.1
polling:
  default: 500ms
devices:
  bacnet:
    "1234": %[3]s
  writes:
    allow:
      - aid: %[2]s
        interface: InterfaceMODBUS
        origin: bacnet://%[3]s
        properties: [setpoint]
        from: [%[4]s]
events:
  source: feed
  feed:
    interval: 200ms
  resync: 10m
`, url, aidID, peer.Local().String(), setpointsID))

	// The Modbus mapping, #2, now subscribes to the frequency.
	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)
	for {
		v, err := submodelrepository.GetSubmodelElementByPathValueOnly(ctx, server, operational, "Frequency", nil)
		if err == nil && fmt.Sprint(v) == "50" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Frequency is %v (%v); log:\n%s", v, err, out.buf.String())
		}
		time.Sleep(200 * time.Millisecond)
	}

	write := aimcID + "#4"
	out.waitFor(t, "plan started", write, 1)
	time.Sleep(3 * time.Second) // the value at the start is taken silently
	patchSetpoint(t, url, setpointsID, "-2")
	out.waitFor(t, "device write", write, 1)
	if got := setpoint.PresentValue().Real; got != -2 {
		t.Fatalf("setpoint %v, want -2", got)
	}
}
