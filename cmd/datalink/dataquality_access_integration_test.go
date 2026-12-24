// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
)

const (
	qualityID    = "https://example.org/quality"
	readingID    = "https://example.org/data"
	readingValue = "89247.125"
)

var hiddenFields = []string{"MaxSilenceNs", "ValidUntil", "Failed", "Reason", "PropertyCount", "Quality", "Value", "Target", "SourceTime", "MaxSourceAgeNs", "ServerTime", "LastUsable", "RequireGood"}

// Each service account gets one view. Only the fixture owner can provision
// submodels. The publisher can replace only the pre-provisioned slot.
func qualityAccessRules(realm map[string]any) map[string]any {
	type object = map[string]any
	subject := func(name string) object {
		return object{"$eq": []object{{"$attribute": object{"CLAIM": "azp"}}, {"$strVal": name}}}
	}
	config := accessRules(subject("datalink"))
	policy := config["AllAccessPermissionRules"].(object)
	acl := policy["DEFACLS"].([]object)
	for _, right := range []string{"READ", "UPDATE"} {
		acl = append(acl, object{"name": "quality" + right, "acl": object{"USEATTRIBUTES": "claims", "RIGHTS": []string{right}, "ACCESS": "ALLOW"}})
	}
	policy["DEFACLS"] = acl
	clients := realm["clients"].([]object)
	formulas := policy["DEFFORMULAS"].([]object)
	rules := policy["rules"].([]object)
	users := realm["users"].([]object)
	addClient := func(name string) {
		c := maps.Clone(clients[0])
		c["clientId"] = name
		clients = append(clients, c)
		users = append(users, object{"username": "service-account-" + name, "enabled": true, "serviceAccountClientId": name})
	}
	addClient("denied")
	reader := func(name string) object {
		addClient(name)
		formulas = append(formulas, object{"name": name, "formula": subject(name)})
		rule := object{"USEACL": "qualityREAD", "OBJECTS": []object{{"ROUTE": "*"}}, "USEFORMULA": name}
		rules = append(rules, rule)
		return rule
	}
	exclude := func(field string) object {
		return object{"$not": object{"$eq": []object{{"$field": "$sme#idShort"}, {"$strVal": field}}}}
	}
	filter := func(condition object) object {
		return object{"FRAGMENT": "$sme", "MATCH": true, "CONDITION": condition}
	}
	reader("publisher")
	rules = append(rules, object{"USEACL": "qualityUPDATE", "OBJECTS": []object{{"REFERABLE": `$sme("` + qualityID + `").Meter.Snapshot`}}, "USEFORMULA": "publisher"})
	reader("complete")
	reader("scalar")["OBJECTS"] = []object{{"IDENTIFIABLE": `$sm("` + readingID + `")`}}
	reader("control")["FILTER"] = filter(exclude("Reading"))
	reader("restricted")["FILTER"] = filter(object{"$and": []object{exclude("Reading"), exclude("Value")}})
	reader("masked")["FILTERLIST"] = []object{
		{"FRAGMENT": "$sme.Reading#value", "CONDITION": object{"$boolean": false}},
		{"FRAGMENT": "$sme.Meter.Snapshot.Record.Written.Value#value", "CONDITION": object{"$boolean": false}},
	}
	for _, field := range hiddenFields {
		reader("hide" + field)["FILTER"] = filter(exclude(field))
	}
	realm["clients"], realm["users"] = clients, users
	policy["DEFFORMULAS"], policy["rules"] = formulas, rules
	return config
}

func TestDataQualityAccessFilters(t *testing.T) {
	st := basyx(t, false, "", keycloakFilters)
	ctx := t.Context()
	account := func(name string) *http.Client {
		cfg := clientcredentials.Config{ClientID: name, ClientSecret: "datalink-secret", TokenURL: st.idp + "/realms/basyx/protocol/openid-connect/token"}
		c := cfg.Client(ctx)
		c.Timeout = 10 * time.Second
		return c
	}
	owner := account("datalink")
	b, err := os.ReadFile("../../examples/dataquality/instance.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct{ Submodels []map[string]any }
	if err = json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	companion := env.Submodels[0]
	companion["submodelElements"] = companion["submodelElements"].([]any)[:1] // Meter
	putJSON(t, owner, st.url, readingID, map[string]any{"modelType": "Submodel", "id": readingID, "idShort": "Data", "submodelElements": []map[string]any{
		{"modelType": "Property", "idShort": "Reading", "valueType": "xs:double", "value": readingValue},
	}})
	putJSON(t, owner, st.url, qualityID, companion)
	accounts := map[string]*http.Client{}
	repository := func(name string) aasclient.Repository {
		if accounts[name] == nil {
			accounts[name] = dq.Client(account(name))
		}
		return aasclient.Repository{Server: client.Server{BaseURL: st.url, HTTPClient: accounts[name]}}
	}
	writer := repository("publisher")
	replace := func(s dq.Snapshot) error {
		v, ok := s.Element()
		if !ok {
			return errors.New("invalid test snapshot")
		}
		return writer.Replace(ctx, qualityID, "Meter.Snapshot", v)
	}
	addr := dq.Address{Submodel: readingID, Path: "Reading"}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	in := dq.Input{Quality: "Good", ReceivedAt: now, SourceTime: now, ServerTime: now, MaxSilence: 5 * time.Second, MaxSourceAge: 10 * time.Second}
	observation := func(input dq.Input) dq.Observation {
		return dq.Observation{Inputs: []dq.Input{input}, Quality: input.Quality, Freshness: "fresh", ReceivedAt: now, SourceTime: input.SourceTime, EvaluatedAt: now, ValidUntil: now.Add(input.MaxSilence)}
	}
	snapshot := func(o dq.Observation) dq.Snapshot {
		return dq.Snapshot{Target: addr, ValueType: "xs:double", Current: o, LastUsable: &o, SameValue: true, Written: &dq.Success{Observation: o, WrittenAt: now, Value: readingValue}, PublishedAt: now, RequireGood: o.Quality == "Good"}
	}
	fresh := snapshot(observation(in))
	failed := fresh
	failed.Failed = failed.LastUsable
	rejected := fresh
	in.Quality = "Bad"
	rejected.Current, rejected.Reason = observation(in), "rejectedQuality"
	renewed := snapshot(observation(dq.Input{Quality: "Unknown", ReceivedAt: now, MaxSilence: 5 * time.Second}))

	quality, scalar := submodelURL(st.url, qualityID), submodelURL(st.url, readingID)
	slot, original := quality+"/submodel-elements/Meter.Snapshot", scalar+"/submodel-elements/Reading"
	copied := slot + ".Record.Written.Value"
	get := func(role, url string, status int, visible bool) []byte {
		t.Helper()
		resp, err := repository(role).Server.HTTPClient.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status || bytes.Contains(body, []byte(readingValue)) != visible {
			t.Fatalf("%s GET %s: %d, want %d with reading visible=%t", role, url, resp.StatusCode, status, visible)
		}
		return body
	}
	// Check the raw responses separately. An unknown verdict cannot prevent
	// disclosure if an operator protects just the original.
	checkViews := func() {
		t.Helper()
		for _, url := range []string{
			quality, scalar, slot, copied, original, quality + "/submodel-elements", st.url + "/submodels",
			quality + "/$value", slot + "/$value", copied + "/$value", original + "/$value",
		} {
			get("complete", url, 200, true)
			get("denied", url, 403, false)
			get("masked", url, 200, false)
			status := 200
			if url == original || url == copied || url == original+"/$value" || url == copied+"/$value" {
				status = 404
			}
			get("restricted", url, status, false)
		}
		get("control", scalar, 200, false)
		get("control", quality, 200, true)
		get("scalar", scalar, 200, true)
		get("scalar", quality, 403, false)
	}
	// Read once per identity and advance the consumer clock without a write.
	checkReader := func(role string, snapshot *dq.Snapshot, want string) {
		t.Helper()
		repo := repository(role)
		sm, err := repo.Get(ctx, qualityID, false)
		if err != nil {
			t.Fatalf("%s companion: %v", role, err)
		}
		target, err := repo.Get(ctx, readingID, false)
		if err != nil {
			t.Fatalf("%s target: %v", role, err)
		}
		entries, ok := dq.Entries(sm, qualityID)
		if ok != (role != "hideTarget") {
			t.Fatalf("%s unexpected entry validity %t", role, ok)
		}
		for _, at := range []time.Time{now, fresh.Current.ValidUntil} {
			expected := "unknown"
			if snapshot != nil {
				expected = want
				if at.After(now) {
					expected = "stale"
				}
			}
			got := dq.Read(entries["Meter"], target, addr, at, 0)
			if got.State != expected || got.ScalarIdentity != "unknown" || !reflect.DeepEqual(got.Snapshot, snapshot) {
				t.Fatalf("%s at %s: %s, snapshot=%t, want %s, snapshot=%t", role, at, got.State, got.Snapshot != nil, expected, snapshot != nil)
			}
		}
	}
	for _, tc := range []struct {
		name     string
		snapshot dq.Snapshot
		want     string
	}{
		{"fresh", fresh, "usableSnapshot"},
		{"failed", failed, "unknown"},
		{"rejected", rejected, "unknown"},
		{"renewed", renewed, "usableSnapshot"},
	} {
		t.Log(tc.name)
		if err := replace(tc.snapshot); err != nil {
			t.Fatal(err)
		}
		checkViews()
		checkReader("complete", &tc.snapshot, tc.want)
		for _, role := range []string{"masked", "restricted", "control"} {
			checkReader(role, nil, tc.want)
		}
		for _, field := range hiddenFields {
			role := "hide" + field
			absent := field == "Failed" && tc.snapshot.Failed == nil || field == "Reason" && tc.snapshot.Reason == "" ||
				(field == "SourceTime" || field == "ServerTime" || field == "MaxSourceAgeNs") && tc.name == "renewed"
			body := get(role, quality, 200, field != "Value")
			if bytes.Contains(body, []byte(`"`+field+`"`)) || !bytes.Contains(body, []byte(`"Freshness"`)) {
				t.Fatalf("%s: expected partial evidence without %s", role, field)
			}
			// A filter on an absent optional field leaves a complete record.
			var expected *dq.Snapshot
			if absent {
				expected = &tc.snapshot
			}
			checkReader(role, expected, tc.want)
		}
	}

	// Compare each response with that reader's two known projections, including
	// the reader who cannot see the optional Failed collection.
	roles := []string{"complete", "masked", "restricted", "hideMaxSilenceNs", "hideFailed"}
	view := func(role string) any {
		t.Helper()
		data := get(role, slot, 200, role != "masked" && role != "restricted")
		var v any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	pair := []dq.Snapshot{failed, renewed}
	expected := map[string][]any{}
	for _, s := range pair {
		if err := replace(s); err != nil {
			t.Fatal(err)
		}
		for _, role := range roles {
			expected[role] = append(expected[role], view(role))
		}
	}
	for i := range 40 {
		done := make(chan error, 1)
		go func() { done <- replace(pair[i%2]) }()
		for j := range roles {
			role := roles[(i+j)%len(roles)]
			got := view(role)
			if !reflect.DeepEqual(got, expected[role][0]) && !reflect.DeepEqual(got, expected[role][1]) {
				t.Fatalf("unexpected %s view during replacement %d", role, i)
			}
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
