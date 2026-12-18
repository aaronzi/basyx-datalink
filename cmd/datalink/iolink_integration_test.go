// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"

	"github.com/eclipse-basyx/basyx-datalink/internal/iolinksim"
)

// TestIOLink: DataLink polls the process data of IO-Link devices through
// their master's REST API into the AAS, and writes a device's output
// process data when an AAS element changes, with basic authentication.
func TestIOLink(t *testing.T) {
	url := basyx(t, false, "", noProvider).url
	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}
	waitForDemo(t, server)
	master := iolinksim.New(t, "operator", "secret")
	for i, v := range [][]byte{{0x41, 0x40, 0, 0}, {0x41, 0x50, 0, 0}, {0x41, 0x60, 0, 0}, {0x42, 0x48, 0, 0}} { // 12, 13, 14, 50
		master.SetInput(fmt.Sprintf("master1port%d", i+1), v...)
	}
	master.SetInput("master2port1")
	postSubmodel(t, url+"/submodels", map[string]any{
		"modelType": "Submodel", "id": setpointsID, "idShort": "Setpoints",
		"submodelElements": []any{map[string]any{"modelType": "Property", "idShort": "Setpoint", "valueType": "xs:double", "value": "1"}},
	})

	// The demo's Modbus interface becomes an IO-Link one, with a basic
	// scheme, and gets a writable property, setpoint.
	aid := getJSON(t, http.DefaultClient, url, aidID)
	itf := child(aid["submodelElements"], "InterfaceMODBUS")
	itf["supplementalSemanticIds"].([]any)[0].(map[string]any)["keys"].([]any)[0].(map[string]any)["value"] =
		"https://admin-shell.io/idta/AssetInterfacesDescription/1/1/IO-Link"
	setBase(aid, "InterfaceMODBUS", strings.Replace(master.URL, "http://", "iolink.http://", 1))
	definitions := child(child(itf["value"], "EndpointMetadata")["value"], "securityDefinitions")
	var basic map[string]any
	b, _ := json.Marshal(child(definitions["value"], "nosec_sc"))
	_ = json.Unmarshal(b, &basic)
	basic["idShort"] = "basic_sc"
	child(basic["value"], "scheme")["value"] = "basic"
	definitions["value"] = append(definitions["value"].([]any), basic)
	for _, r := range child(child(itf["value"], "EndpointMetadata")["value"], "security")["value"].([]any) {
		keys := r.(map[string]any)["value"].(map[string]any)["keys"].([]any)
		keys[len(keys)-1].(map[string]any)["value"] = "basic_sc"
	}
	properties := child(child(itf["value"], "InteractionMetadata")["value"], "properties")["value"]
	terms := func(property string, values map[string]string) {
		form := child(child(properties, property)["value"], "forms")
	next:
		for idShort, value := range values {
			for _, e := range form["value"].([]any) {
				if e := e.(map[string]any); e["idShort"] == idShort {
					e["value"] = value
					continue next
				}
			}
			form["value"] = append(form["value"].([]any), map[string]any{"modelType": "Property", "idShort": idShort, "valueType": "xs:string", "value": value})
		}
	}
	for i, p := range []string{"current_l1", "current_l2", "current_l3", "frequency"} {
		terms(p, map[string]string{"href": fmt.Sprintf("/iolink/v1/devices/master1port%d", i+1), "iolv_type": "float32"})
	}
	addProperty(aid, "InterfaceMODBUS", "current_l1", map[string]string{"href": "/iolink/v1/devices/master2port1"})
	properties = child(child(itf["value"], "InteractionMetadata")["value"], "properties")["value"]
	terms("setpoint", map[string]string{"iolv_type": "Integer16", "iolv_accessRights": "W"})
	child(child(properties, "setpoint")["value"], "type")["value"] = "integer"
	putJSON(t, http.DefaultClient, url, aidID, aid)

	aimc := getJSON(t, http.DefaultClient, url, aimcID)
	mappings := aimc["submodelElements"].([]any)[0].(map[string]any)
	mappings["value"] = append(mappings["value"].([]any), writeMapping(mappings["value"].([]any)[0], reference(setpointsID, "Setpoint"),
		[]sink{{"master", reference(aidID, "InterfaceMODBUS", "InteractionMetadata", "properties", "setpoint")}}))
	putJSON(t, http.DefaultClient, url, aimcID, aimc)

	t.Setenv("TEST_IOLINK_USER", "operator")
	t.Setenv("TEST_IOLINK_PASSWORD", "secret")
	out := startDataLink(t, fmt.Sprintf(`aas:
  submodelRepository: %[1]s
allowlist:
  - 127.0.0.1
polling:
  default: 500ms
credentials:
  - aid: %[2]s
    interface: InterfaceMODBUS
    scheme: basic_sc
    origin: %[3]s
    username: { env: TEST_IOLINK_USER }
    password: { env: TEST_IOLINK_PASSWORD }
devices:
  writes:
    allow:
      - aid: %[2]s
        interface: InterfaceMODBUS
        origin: %[3]s
        properties: [setpoint]
        from: [%[4]s]
events:
  source: feed
  feed:
    interval: 200ms
  resync: 10m
`, url, aidID, master.URL, setpointsID))

	// The Modbus mapping, #2, now reads the master.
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
	if got := master.Output("master2port1"); !slices.Equal(got, []byte{0xff, 0xfe}) {
		t.Errorf("the device's output is %v; log:\n%s", got, out.buf.String())
	}
}
