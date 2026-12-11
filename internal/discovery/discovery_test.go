// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package discovery

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"

	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

const sinkSubmodel = "urn:studio:test:sm:asset-interfaces:operational-data"

var options = plan.Options{
	DefaultPolling: 10 * time.Second,
	MinimumPolling: 100 * time.Millisecond,
	Lua:            luasandbox.Limits{Timeout: time.Second, CallStackSize: 256, RegistryMaxSize: 65536},
}

// closeConnection as a status closes the connection instead of answering.
const closeConnection = -1

// blobReads counts the reads with Blob values per submodel ID.
var blobReads = map[string]int{}

// reads counts the reads of each submodel.
var reads = map[string]int{}

// repository serves the submodels of Studio's PM-200 demo. status gives a
// status code to answer instead for a submodel ID.
func repository(t *testing.T, status map[string]int) client.Server {
	return edited(t, status, nil)
}

// edited is repository with the demo's submodels changed first, by ID.
func edited(t *testing.T, status map[string]int, change map[string]func(map[string]any)) client.Server {
	t.Helper()
	b, err := os.ReadFile("../../testdata/pm-200.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct{ Submodels []map[string]any }
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, sm := range env.Submodels {
		byID[sm["id"].(string)] = sm
		if f := change[sm["id"].(string)]; f != nil {
			f(sm)
		}
	}
	decode := func(s string) string {
		d, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
		if err != nil {
			t.Errorf("decoding %q: %v", s, err)
		}
		return string(d)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/submodels/$reference" {
			semanticID := decode(r.URL.Query().Get("semanticId"))
			result := []any{}
			for _, sm := range env.Submodels {
				if strings.Contains(semanticID, dig(sm, "semanticId", "keys", 0, "value")) {
					result = append(result, map[string]any{"type": "ModelReference",
						"keys": []any{map[string]any{"type": "Submodel", "value": sm["id"]}}})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "paging_metadata": map[string]any{}})
			return
		}
		id := decode(strings.TrimPrefix(r.URL.Path, "/submodels/"))
		reads[id]++
		if r.URL.Query().Get("extent") == "withBlobValue" {
			blobReads[id]++
		}
		if status[id] == closeConnection {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		if code := status[id]; code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"messages":[]}`))
			return
		}
		if sm, ok := byID[id]; ok {
			if r.URL.Query().Get("extent") != "withBlobValue" {
				sm = withoutBlobValues(sm) // as AAS servers do by default
			}
			_ = json.NewEncoder(w).Encode(sm)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return client.Server{HTTPClient: srv.Client(), BaseURL: srv.URL}
}

// withoutBlobValues gives a copy of the submodel without the values of its
// Blobs.
func withoutBlobValues(sm map[string]any) map[string]any {
	b, _ := json.Marshal(sm)
	var copied map[string]any
	_ = json.Unmarshal(b, &copied)
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if v["modelType"] == "Blob" {
				delete(v, "value")
			}
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(copied)
	return copied
}

func dig(m map[string]any, path ...any) string {
	var v any = m
	for _, p := range path {
		switch p := p.(type) {
		case int:
			v = v.([]any)[p]
		case string:
			v = v.(map[string]any)[p]
		}
	}
	return v.(string)
}

// flat gives the plans of Plans in the order of their AIMC IDs.
func flat(byAIMC map[string][]plan.Plan, err error) ([]plan.Plan, error) {
	var plans []plan.Plan
	for _, id := range slices.Sorted(maps.Keys(byAIMC)) {
		plans = append(plans, byAIMC[id]...)
	}
	return plans, err
}

func TestPlans(t *testing.T) {
	plans, err := flat(Plans(context.Background(), repository(t, nil), options))
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 5 {
		t.Fatalf("got %d plans, want 4 of the AIMC 2.0 and 1 for the AIMC 1.0", len(plans))
	}
	if len(plans[0].Findings) != 0 || len(plans[1].Findings) != 0 {
		t.Fatalf("findings %v, %v", plans[0].Findings, plans[1].Findings)
	}
	if old := plans[4]; !strings.Contains(strings.Join(old.Findings, ""), "AIMC 1.0") {
		t.Fatalf("AIMC 1.0 submodel: %+v", old)
	}
}

func TestUnusableSubmodelFailsOnlyItsMappings(t *testing.T) {
	plans, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: http.StatusForbidden}), options))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans[:2] {
		if !strings.Contains(strings.Join(p.Findings, ""), "403") {
			t.Errorf("%s: findings %v, want the refused sink submodel", p.ID, p.Findings)
		}
	}
}

func TestUnavailableRepositoryFails(t *testing.T) {
	for _, code := range []int{http.StatusInternalServerError, http.StatusUnauthorized} {
		if _, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: code}), options)); err == nil {
			t.Errorf("status %d: no error", code)
		}
	}
}

func TestBrokenAIMCFailsAlone(t *testing.T) {
	broken := func(sm map[string]any) { sm["kind"] = "Type" } // not a valid ModellingKind
	server := edited(t, nil, map[string]func(map[string]any){
		"urn:studio:test:sm:asset-interfaces:aimc-1-0": broken,
	})
	if plans, err := flat(Plans(context.Background(), server, options)); err != nil || len(plans) != 5 {
		t.Fatalf("a broken AIMC 1.0: %d plans, %v", len(plans), err)
	}
	server = edited(t, nil, map[string]func(map[string]any){
		"urn:studio:test:sm:asset-interfaces:aimc": broken,
	})
	plans, err := flat(Plans(context.Background(), server, options))
	if err != nil || len(plans) != 2 || plans[0].Fingerprint != "invalid:urn:studio:test:sm:asset-interfaces:aimc" {
		t.Fatalf("a broken AIMC 2.0: %+v, %v", plans, err)
	}
}

func TestRateLimitIsAnOutage(t *testing.T) {
	if _, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: http.StatusTooManyRequests}), options)); err == nil {
		t.Fatal("no error")
	}
}

func TestBrokenConnectionIsAnOutage(t *testing.T) {
	if _, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: closeConnection}), options)); err == nil {
		t.Fatal("a broken connection made the plans invalid")
	}
}

func TestNoReadsAfterAnOutage(t *testing.T) {
	clear(reads)
	const aid = "urn:studio:test:sm:asset-interfaces:aid"
	if _, err := flat(Plans(context.Background(), repository(t, map[string]int{aid: http.StatusServiceUnavailable}), options)); err == nil {
		t.Fatal("no error")
	}
	if reads[aid] != 1 || reads[sinkSubmodel] != 0 {
		t.Fatalf("reads after the AID failed: %v", reads)
	}
}

func TestOnlyAIMCsAreReadWithBlobs(t *testing.T) {
	clear(blobReads)
	if _, err := flat(Plans(context.Background(), repository(t, nil), options)); err != nil {
		t.Fatal(err)
	}
	if blobReads[sinkSubmodel] != 0 || blobReads["urn:studio:test:sm:asset-interfaces:aimc"] != 1 {
		t.Fatalf("reads with Blob values: %v", blobReads)
	}
}

func TestOneAIMC(t *testing.T) {
	const aimcID = "urn:studio:test:sm:asset-interfaces:aimc"
	ctx := context.Background()
	server := repository(t, nil)
	plans, err := AIMC(ctx, server, aimcID, options)
	if err != nil || len(plans) != 4 || len(plans[0].Findings) != 0 {
		t.Fatalf("the AIMC: %+v, %v", plans, err)
	}
	// The AIMC and the AID that its device sources describe, not the sinks.
	if want := []string{aimcID, "urn:studio:test:sm:asset-interfaces:aid"}; !slices.Equal(plans[0].Reads, want) {
		t.Errorf("reads %v, want %v", plans[0].Reads, want)
	}
	if plans, err := AIMC(ctx, server, "urn:studio:test:sm:asset-interfaces:aimc-1-0", options); err != nil || len(plans) != 1 || plans[0].Fingerprint[:9] != "aimc-1.0:" {
		t.Errorf("an AIMC 1.0: %+v, %v", plans, err)
	}
	for _, id := range []string{sinkSubmodel, "urn:example:gone"} {
		if plans, err := AIMC(ctx, server, id, options); err != nil || plans != nil {
			t.Errorf("%s: %+v, %v, want no plans", id, plans, err)
		}
	}
	if plans, err := AIMC(ctx, repository(t, map[string]int{aimcID: http.StatusForbidden}), aimcID, options); err != nil || len(plans) != 1 || len(plans[0].Findings) == 0 {
		t.Errorf("a refused AIMC: %+v, %v, want one invalid plan", plans, err)
	}
	for _, id := range []string{aimcID, sinkSubmodel} {
		if _, err := AIMC(ctx, repository(t, map[string]int{id: http.StatusServiceUnavailable}), aimcID, options); err == nil {
			t.Errorf("%s unavailable: no error", id)
		}
	}
}
