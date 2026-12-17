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
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/gosnmp/gosnmp"

	"github.com/eclipse-basyx/basyx-datalink/internal/snmpsim"
)

// TestSNMP: DataLink polls an SNMP agent into the AAS and sets an object
// of it when an AAS element changes, with the community bound to the
// interface's psk scheme.
func TestSNMP(t *testing.T) {
	url := basyx(t, false, "", noProvider).url
	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}
	waitForDemo(t, server)
	agent := snmpsim.New(t, "plant-ro", "plant-rw")
	for i, v := range []int{12, 13, 14, 50} {
		agent.Set(fmt.Sprintf("1.3.6.1.4.1.1.%d.0", i+1), gosnmp.Integer, v, false)
	}
	agent.Set("1.3.6.1.4.1.1.9.0", gosnmp.Integer, 0, true)
	postSubmodel(t, url+"/submodels", map[string]any{
		"modelType": "Submodel", "id": setpointsID, "idShort": "Setpoints",
		"submodelElements": []any{map[string]any{"modelType": "Property", "idShort": "Setpoint", "valueType": "xs:double", "value": "1"}},
	})

	// The demo's Modbus interface becomes an SNMP one, with a psk scheme,
	// and gets a writable property, setpoint.
	aid := getJSON(t, http.DefaultClient, url, aidID)
	itf := child(aid["submodelElements"], "InterfaceMODBUS")
	itf["supplementalSemanticIds"].([]any)[0].(map[string]any)["keys"].([]any)[0].(map[string]any)["value"] =
		"https://admin-shell.io/idta/AssetInterfacesDescription/1/2/SNMP"
	setBase(aid, "InterfaceMODBUS", "snmp://"+agent.Addr)
	definitions := child(child(itf["value"], "EndpointMetadata")["value"], "securityDefinitions")
	var psk map[string]any
	b, _ := json.Marshal(child(definitions["value"], "nosec_sc"))
	_ = json.Unmarshal(b, &psk)
	psk["idShort"] = "psk_sc"
	child(psk["value"], "scheme")["value"] = "psk"
	definitions["value"] = append(definitions["value"].([]any), psk)
	for _, r := range child(child(itf["value"], "EndpointMetadata")["value"], "security")["value"].([]any) {
		keys := r.(map[string]any)["value"].(map[string]any)["keys"].([]any)
		keys[len(keys)-1].(map[string]any)["value"] = "psk_sc"
	}
	properties := child(child(itf["value"], "InteractionMetadata")["value"], "properties")["value"]
	for i, p := range []string{"current_l1", "current_l2", "current_l3", "frequency"} {
		child(child(child(properties, p)["value"], "forms")["value"], "href")["value"] = fmt.Sprintf("1.3.6.1.4.1.1.%d.0", i+1)
	}
	addProperty(aid, "InterfaceMODBUS", "current_l1", map[string]string{"href": "1.3.6.1.4.1.1.9.0"})
	putJSON(t, http.DefaultClient, url, aidID, aid)

	aimc := getJSON(t, http.DefaultClient, url, aimcID)
	mappings := aimc["submodelElements"].([]any)[0].(map[string]any)
	mappings["value"] = append(mappings["value"].([]any), writeMapping(mappings["value"].([]any)[0], reference(setpointsID, "Setpoint"),
		[]sink{{"agent", reference(aidID, "InterfaceMODBUS", "InteractionMetadata", "properties", "setpoint")}}))
	putJSON(t, http.DefaultClient, url, aimcID, aimc)

	t.Setenv("TEST_SNMP_COMMUNITY", "plant-rw")
	out := startDataLink(t, fmt.Sprintf(`aas:
  submodelRepository: %[1]s
allowlist:
  - 127.0.0.1
polling:
  default: 500ms
credentials:
  - aid: %[2]s
    interface: InterfaceMODBUS
    scheme: psk_sc
    origin: snmp://%[3]s
    key: { env: TEST_SNMP_COMMUNITY }
devices:
  writes:
    allow:
      - aid: %[2]s
        interface: InterfaceMODBUS
        origin: snmp://%[3]s
        properties: [setpoint]
        from: [%[4]s]
events:
  source: feed
  feed:
    interval: 200ms
  resync: 10m
`, url, aidID, agent.Addr, setpointsID))

	// The Modbus mapping, #2, now reads the agent.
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
	patchSetpoint(t, url, setpointsID, "21")
	out.waitFor(t, "device write", write, 1)
	if got := agent.Value("1.3.6.1.4.1.1.9.0"); got != 21 {
		t.Errorf("the agent's setpoint is %v; log:\n%s", got, out.buf.String())
	}
}
