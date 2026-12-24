// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
)

// Part 2 v3.2.1 SSP-001, PutSubmodelElementByPath. Exercise the repository's
// child reconciliation, including removal and reintroduction of optional data.
func TestDataQualityReplacement(t *testing.T) {
	base := basyx(t, false, "", noProvider).url
	const id = "https://example.org/quality"
	data, err := os.ReadFile("../../examples/dataquality/instance.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct{ Submodels []map[string]any }
	if err = json.Unmarshal(data, &env); err != nil {
		t.Fatal(err)
	}
	for _, sm := range env.Submodels {
		putJSON(t, http.DefaultClient, base, sm["id"].(string), sm)
	}
	repo := aasclient.Repository{Server: client.Server{BaseURL: base, HTTPClient: dq.Client(&http.Client{Timeout: 5 * time.Second})}}
	ctx := t.Context()
	addr := dq.Address{Submodel: "https://example.org/meter/β?slot=1#lab", Path: "Channels[0].Reading"}
	target, err := repo.Get(ctx, addr.Submodel, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 1, 0, time.UTC)
	read := func() dq.Snapshot {
		t.Helper()
		sm, err := repo.Get(ctx, id, false)
		if err != nil {
			t.Fatal(err)
		}
		entries, ok := dq.Entries(sm, id)
		if !ok {
			t.Fatal("invalid companion")
		}
		got := dq.Read(entries["Other"], target, addr, now, 0)
		if got.State != "usableSnapshot" || got.ScalarIdentity != "unknown" {
			t.Fatal(got)
		}
		return *got.Snapshot
	}
	first := read()
	at := now.Add(-123456789 * time.Nanosecond)
	in := dq.Input{Quality: "Good", ReceivedAt: at, SourceTime: at, MaxSilence: 5 * time.Second}
	o := dq.Observation{Inputs: []dq.Input{in, in}, ReceivedAt: at, SourceTime: at, EvaluatedAt: now, ValidUntil: at.Add(in.MaxSilence), Quality: "Good", Freshness: "fresh"}
	next := dq.Snapshot{Target: addr, ValueType: "xs:double", Current: o, LastUsable: &o, SameValue: true, Written: &dq.Success{Observation: o, WrittenAt: now, Value: "22"}, PublishedAt: now}
	for _, want := range []dq.Snapshot{next, first, next} {
		element, ok := want.Element()
		if !ok {
			t.Fatal("cannot encode")
		}
		if err := repo.Replace(ctx, id, "Other.Snapshot", element); err != nil {
			t.Fatal(err)
		}
		if got := read(); !reflect.DeepEqual(got, want) {
			t.Fatalf("incomplete replacement: %+v", got)
		}
	}
}
