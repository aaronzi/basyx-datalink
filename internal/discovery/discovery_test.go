// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package discovery

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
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
func repository(t *testing.T, status map[string]int) aasclient.Repository {
	return edited(t, status, nil)
}

// edited is repository with the demo's submodels changed first, by ID.
func edited(t *testing.T, status map[string]int, change map[string]func(map[string]any)) aasclient.Repository {
	t.Helper()
	b, err := os.ReadFile("../../testdata/pm-200.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Shells    []map[string]any `json:"assetAdministrationShells"`
		Submodels []map[string]any
	}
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
		if registry(w, r, env.Shells, env.Submodels, status, decode) {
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
	return aasclient.Repository{Server: client.Server{HTTPClient: srv.Client(), BaseURL: srv.URL}}
}

// registry answers as the AAS and submodel registries of BaSyx Go with
// registry integration, for the repository at the request's host: shell
// descriptors whose submodel descriptors have no semantic ID, and submodel
// descriptors that have it. The registries answer a status of "registry".
func registry(w http.ResponseWriter, r *http.Request, shells, submodels []map[string]any, status map[string]int, decode func(string) string) bool {
	endpointOf := func(id string) []any {
		return []any{map[string]any{"interface": "SUBMODEL-3.2", "protocolInformation": map[string]any{
			"href": "http://" + r.Host + "/submodels/" + base64.RawURLEncoding.EncodeToString([]byte(id))}}}
	}
	descriptor := func(sm map[string]any) map[string]any {
		return map[string]any{"id": sm["id"], "semanticId": sm["semanticId"], "endpoints": endpointOf(sm["id"].(string))}
	}
	page := func(result []any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "paging_metadata": map[string]any{}})
	}
	if (r.URL.Path == "/shell-descriptors" || strings.HasPrefix(r.URL.Path, "/submodel-descriptors")) && status["registry"] != 0 {
		w.WriteHeader(status["registry"])
		return true
	}
	switch {
	case r.URL.Path == "/shell-descriptors":
		var result []any
		for _, shell := range shells {
			var embedded []any
			for _, ref := range shell["submodels"].([]any) {
				id := dig(ref.(map[string]any), "keys", 0, "value")
				embedded = append(embedded, map[string]any{"id": id, "endpoints": endpointOf(id)})
			}
			result = append(result, map[string]any{"id": shell["id"], "submodelDescriptors": embedded})
		}
		page(result)
	case r.URL.Path == "/submodel-descriptors":
		// Two pages, so that the cursor is followed.
		var result []any
		for i, sm := range submodels {
			if (r.URL.Query().Get("cursor") == "") == (i%2 == 0) {
				result = append(result, descriptor(sm))
			}
		}
		if r.URL.Query().Get("cursor") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "paging_metadata": map[string]any{"cursor": "next"}})
			return true
		}
		page(result)
	case strings.HasPrefix(r.URL.Path, "/submodel-descriptors/"):
		id := decode(strings.TrimPrefix(r.URL.Path, "/submodel-descriptors/"))
		for _, sm := range submodels {
			if sm["id"] == id {
				_ = json.NewEncoder(w).Encode(descriptor(sm))
				return true
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		return false
	}
	return true
}

// registries is the fake repository found through its registries.
func registries(repo aasclient.Repository, aas, sm bool, origins ...string) *aasclient.Registries {
	r := &aasclient.Registries{Origins: origins}
	if origins == nil {
		r.Origins = []string{repo.Server.BaseURL}
	}
	if aas {
		r.AAS = repo.Server
	}
	if sm {
		r.Submodel = repo.Server
	}
	return r
}

// TestPlansThroughRegistries: the registries give the same plans as the
// repository, also when a submodel is listed only in a shell descriptor
// without its semantic ID.
func TestPlansThroughRegistries(t *testing.T) {
	ctx := context.Background()
	want, err := flat(Plans(ctx, repository(t, nil), options, everyone))
	if err != nil {
		t.Fatal(err)
	}
	same := func(got []plan.Plan) bool {
		return slices.EqualFunc(got, want, func(a, b plan.Plan) bool {
			return a.Fingerprint == b.Fingerprint && slices.Equal(a.Findings, b.Findings)
		})
	}
	for _, c := range []struct {
		name    string
		aas, sm bool
	}{{"both", true, true}, {"submodel registry", false, true}} {
		got, err := flat(Plans(ctx, registries(repository(t, nil), c.aas, c.sm), options, everyone))
		if err != nil || !same(got) {
			t.Errorf("%s: %+v, %v", c.name, got, err)
		}
	}

	// Endpoints outside the origins are findings of the mappings, not a
	// failed discovery.
	got, err := flat(Plans(ctx, registries(repository(t, nil), true, true, "http://other.example"), options, everyone))
	if err != nil || len(got) != 2 || !strings.Contains(strings.Join(got[0].Findings, ""), "not in aas.origins") {
		t.Errorf("other origin: %+v, %v", got, err)
	}

	// With only an AAS registry, BaSyx Go's shell descriptors give no
	// semantic IDs: nothing is found, which a warning says.
	var logged bytes.Buffer
	onlyAAS := registries(repository(t, nil), true, false)
	onlyAAS.Log = slog.New(slog.NewTextHandler(&logged, nil))
	if got, err := flat(Plans(ctx, onlyAAS, options, everyone)); err != nil || len(got) != 0 || !strings.Contains(logged.String(), "needs aas.submodelRegistry") {
		t.Errorf("only the AAS registry: %+v, %v, %q", got, err, logged.String())
	}

	// An endpoint that can not be reached fails only the AIMC there. A
	// redirect out of the origins is a finding of the AIMC, not an outage,
	// and a descriptor's semantic ID does not make a submodel an AIMC.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	redirect := httptest.NewServer(http.RedirectHandler("http://other.example/sm", http.StatusFound))
	t.Cleanup(redirect.Close)
	partly := registries(repository(t, nil), false, true)
	descriptor := func(id, href string, semanticID ...string) map[string]any {
		return map[string]any{"id": id, "semanticId": map[string]any{"type": "ExternalReference",
			"keys": []any{map[string]any{"type": "GlobalReference", "value": append(semanticID, aimc.SemanticID)[0]}}},
			"endpoints": []any{map[string]any{"interface": "SUBMODEL-3.2", "protocolInformation": map[string]any{"href": href}}}}
	}
	shells := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{map[string]any{"id": "urn:x:shell", "submodelDescriptors": []any{
			descriptor("urn:x:dead", dead.URL+"/sm"),
			descriptor("urn:x:redirect", redirect.URL+"/sm"),
			descriptor(sinkSubmodel, partly.Submodel.BaseURL+"/submodels/"+base64.RawURLEncoding.EncodeToString([]byte(sinkSubmodel))),
			// A stale descriptor of the AIMC 2.0 with the semantic ID of 1.0.
			descriptor("urn:studio:test:sm:asset-interfaces:aimc", "http://unused.example", aimc.SemanticID10),
		}}}, "paging_metadata": map[string]any{}})
	}))
	t.Cleanup(shells.Close)
	partly.AAS = client.Server{BaseURL: shells.URL}
	partly.Origins = append(partly.Origins, dead.URL, redirect.URL)
	byAIMC, err := Plans(ctx, partly, options, everyone)
	var unreadable *Unreadable
	got, _ = flat(byAIMC, nil)
	if !errors.As(err, &unreadable) || !slices.Equal(unreadable.AIMCs, []string{"urn:x:dead"}) || len(got) != len(want)+1 ||
		!same(got[:len(want)]) || !strings.Contains(strings.Join(got[len(want)].Findings, ""), "not in aas.origins") {
		for _, p := range got {
			t.Logf("%s %v", p.Fingerprint, p.Findings)
		}
		t.Errorf("a dead endpoint: %v", err)
	}

	// A registry that can not be read fails the discovery.
	if _, err := flat(Plans(ctx, registries(repository(t, map[string]int{"registry": http.StatusServiceUnavailable}), true, true), options, everyone)); err == nil {
		t.Error("registry unavailable: no error")
	}

	// After an event, an AIMC that no listing saw yet is found in the
	// submodel registry; one it does not list has no plans.
	fresh := registries(repository(t, nil), true, true)
	if plans, err := AIMC(ctx, fresh, "urn:studio:test:sm:asset-interfaces:aimc", options); err != nil || len(plans) != 4 || len(plans[0].Findings) != 0 {
		t.Errorf("one AIMC: %+v, %v", plans, err)
	}
	if plans, err := AIMC(ctx, fresh, "urn:example:gone", options); err != nil || plans != nil {
		t.Errorf("unregistered: %+v, %v", plans, err)
	}
	// An endpoint outside the origins is a finding after an event too, not
	// a deleted AIMC.
	elsewhere := registries(repository(t, nil), true, true, "http://other.example")
	if plans, err := AIMC(ctx, elsewhere, "urn:studio:test:sm:asset-interfaces:aimc", options); err != nil || len(plans) != 1 || !strings.Contains(strings.Join(plans[0].Findings, ""), "not in aas.origins") {
		t.Errorf("other origin after an event: %+v, %v", plans, err)
	}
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

func everyone(string) bool { return true }

// TestOnlyOwnedAIMCsAreRead: an AIMC that another replica owns is not read.
func TestOnlyOwnedAIMCsAreRead(t *testing.T) {
	server := repository(t, nil)
	clear(reads)
	plans, err := Plans(context.Background(), server, options, func(string) bool { return false })
	if err != nil || len(plans) != 0 || len(reads) != 0 {
		t.Errorf("got %v, %v, after reads %v", plans, err, reads)
	}
}

func TestPlans(t *testing.T) {
	plans, err := flat(Plans(context.Background(), repository(t, nil), options, everyone))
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
	plans, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: http.StatusForbidden}), options, everyone))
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
		if _, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: code}), options, everyone)); err == nil {
			t.Errorf("status %d: no error", code)
		}
	}
}

func TestBrokenAIMCFailsAlone(t *testing.T) {
	broken := func(sm map[string]any) { sm["kind"] = "Type" } // not a valid ModellingKind
	server := edited(t, nil, map[string]func(map[string]any){
		"urn:studio:test:sm:asset-interfaces:aimc-1-0": broken,
	})
	if plans, err := flat(Plans(context.Background(), server, options, everyone)); err != nil || len(plans) != 5 {
		t.Fatalf("a broken AIMC 1.0: %d plans, %v", len(plans), err)
	}
	server = edited(t, nil, map[string]func(map[string]any){
		"urn:studio:test:sm:asset-interfaces:aimc": broken,
	})
	plans, err := flat(Plans(context.Background(), server, options, everyone))
	if err != nil || len(plans) != 2 || plans[0].Fingerprint != "invalid:urn:studio:test:sm:asset-interfaces:aimc" {
		t.Fatalf("a broken AIMC 2.0: %+v, %v", plans, err)
	}
}

func TestRateLimitIsAnOutage(t *testing.T) {
	if _, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: http.StatusTooManyRequests}), options, everyone)); err == nil {
		t.Fatal("no error")
	}
}

func TestBrokenConnectionIsAnOutage(t *testing.T) {
	if _, err := flat(Plans(context.Background(), repository(t, map[string]int{sinkSubmodel: closeConnection}), options, everyone)); err == nil {
		t.Fatal("a broken connection made the plans invalid")
	}
}

func TestNoReadsAfterAnOutage(t *testing.T) {
	clear(reads)
	const aid = "urn:studio:test:sm:asset-interfaces:aid"
	if _, err := flat(Plans(context.Background(), repository(t, map[string]int{aid: http.StatusServiceUnavailable}), options, everyone)); err == nil {
		t.Fatal("no error")
	}
	if reads[aid] != 1 || reads[sinkSubmodel] != 0 {
		t.Fatalf("reads after the AID failed: %v", reads)
	}
}

func TestOnlyAIMCsAreReadWithBlobs(t *testing.T) {
	clear(blobReads)
	if _, err := flat(Plans(context.Background(), repository(t, nil), options, everyone)); err != nil {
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
