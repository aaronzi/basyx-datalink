// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aasclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
)

func semantic(id string) map[string]any {
	return map[string]any{"type": "ExternalReference", "keys": []any{map[string]any{"type": "GlobalReference", "value": id}}}
}

// counting counts the requests of a client.
type counting struct{ n atomic.Int32 }

func (c *counting) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

func endpoints(pairs ...string) []any {
	var out []any
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, map[string]any{"interface": pairs[i], "protocolInformation": map[string]any{"href": pairs[i+1]}})
	}
	return out
}

// fake serves registries with the given descriptors and records the other
// requests, which go to the endpoints. /sm/{name} is the submodel
// urn:x:{name}, also as $metadata, and /redirect redirects to redirect.
type fake struct {
	shells, submodels []any
	status            int // for the descriptor of an unknown submodel
	redirect          string
	mu                sync.Mutex
	requests          []string
}

func (f *fake) start(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		page := func(result []any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "paging_metadata": map[string]any{}})
		}
		switch {
		case r.URL.Path == "/shell-descriptors":
			page(f.shells)
		case r.URL.Path == "/submodel-descriptors":
			page(f.submodels)
		case strings.HasPrefix(r.URL.Path, "/submodel-descriptors/"):
			w.WriteHeader(f.status)
		default:
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.requests = append(f.requests, r.Method+" "+r.URL.Path+" "+string(body))
			f.mu.Unlock()
			if strings.HasPrefix(r.URL.Path, "/redirect/") {
				http.Redirect(w, r, f.redirect, http.StatusTemporaryRedirect)
				return
			}
			if name, ok := strings.CutPrefix(strings.TrimSuffix(r.URL.Path, "/$metadata"), "/sm/"); ok && !strings.Contains(name, "/") {
				_ = json.NewEncoder(w).Encode(map[string]any{"modelType": "Submodel", "id": "urn:x:" + name})
				return
			}
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`41.5`))
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRegistries(t *testing.T) {
	const aimc, aimc10, aid = "urn:x:aimc", "urn:x:aimc-1-0", "urn:x:aid"
	f := &fake{status: http.StatusNotFound}
	srv := f.start(t)
	f.shells = []any{map[string]any{"id": "urn:x:shell", "submodelDescriptors": []any{
		// In the shell without its semantic ID, as BaSyx Go writes it, and
		// at another endpoint: the submodel registry's counts.
		map[string]any{"id": aimc, "endpoints": endpoints("SUBMODEL-3.2", srv.URL+"/sm/shell-copy")},
		// Only in shells: the first usable endpoint, and any semantic ID.
		map[string]any{"id": "urn:x:twice", "semanticId": semantic("urn:other"), "endpoints": endpoints("SUBMODEL-3.2", "https://elsewhere.example/sm")},
		map[string]any{"id": "urn:x:twice", "semanticId": semantic("urn:aimc"), "endpoints": endpoints("SUBMODEL-3.2", srv.URL+"/sm/twice")},
		map[string]any{"id": aid, "semanticId": semantic("urn:aid"), "endpoints": endpoints("SUBMODEL-3.0", srv.URL+"/sm/aid")},
		map[string]any{"id": "urn:x:other-origin", "semanticId": semantic("urn:aimc"),
			"endpoints": endpoints("SUBMODEL-3.2", "https://elsewhere.example/sm", "SUBMODEL-3.2", "file:///etc/passwd")},
		map[string]any{"id": "urn:x:shell-interface", "semanticId": semantic("urn:aimc"),
			"endpoints": endpoints("AAS-3.2", srv.URL+"/shells/x")},
		// A query, fragment or user info would pin every request to one
		// resource, or send credentials along.
		map[string]any{"id": "urn:x:pinned", "endpoints": endpoints(
			"SUBMODEL-3.2", srv.URL+"/sm/victim/submodel-elements/Setpoint/$value#",
			"SUBMODEL-3.2", srv.URL+"/sm/victim?a=b",
			"SUBMODEL-3.2", strings.Replace(srv.URL, "://", "://user:pw@", 1)+"/sm/victim")},
		map[string]any{"id": "urn:x:soap", "endpoints": []any{map[string]any{"interface": "SUBMODEL-3.2",
			"protocolInformation": map[string]any{"href": srv.URL + "/sm/soap", "subprotocol": "OPC UA Basic SOAP"}}}},
		// The submodel registry's descriptor counts, also without a usable
		// endpoint.
		map[string]any{"id": "urn:x:registered", "endpoints": endpoints("SUBMODEL-3.2", srv.URL+"/sm/registered")},
		// An endpoint of another submodel.
		map[string]any{"id": "urn:x:claims", "endpoints": endpoints("SUBMODEL-3.2", srv.URL+"/sm/victim")},
		map[string]any{"id": "urn:x:redirect", "endpoints": endpoints("SUBMODEL-3.2", srv.URL+"/redirect")},
	}}}
	f.submodels = []any{
		map[string]any{"id": aimc, "semanticId": semantic("urn:aimc"), "endpoints": endpoints("SUBMODEL-3.2", srv.URL+"/sm/aimc")},
		map[string]any{"id": "urn:x:registered", "endpoints": endpoints("SUBMODEL-3.2", "https://elsewhere.example/sm")},
		map[string]any{"id": aimc10, "semanticId": semantic("urn:aimc-1-0"),
			"endpoints": endpoints("SUBMODEL-3.2", "https://elsewhere.example/sm", "SUBMODEL-3.1", srv.URL+"/sm/aimc-1-0")},
	}
	transport := &counting{}
	r := &Registries{AAS: client.Server{BaseURL: srv.URL}, Submodel: client.Server{BaseURL: srv.URL},
		HTTPClient: &http.Client{Transport: transport}, Origins: []string{srv.URL}}
	ctx := context.Background()

	listed, err := r.List(ctx, "urn:aimc", "urn:aimc-1-0")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(listed["urn:aimc"])
	if want := []string{aimc, "urn:x:other-origin", "urn:x:shell-interface", "urn:x:twice"}; !slices.Equal(listed["urn:aimc"], want) || !slices.Equal(listed["urn:aimc-1-0"], []string{aimc10}) {
		t.Fatalf("listed %v", listed)
	}

	// Each submodel at the first usable endpoint of its descriptors.
	for id, want := range map[string]string{aimc: "/sm/aimc", aid: "/sm/aid", aimc10: "/sm/aimc-1-0", "urn:x:twice": "/sm/twice"} {
		if got := r.Endpoint(id); got != srv.URL+want {
			t.Errorf("resolved %s to %q, want %s", id, got, srv.URL+want)
		}
		if _, err := r.Value(ctx, id, "a.b"); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		if got := f.requests[len(f.requests)-1]; !strings.HasPrefix(got, "GET "+want+"/submodel-elements/a.b/$value") {
			t.Errorf("%s: %s", id, got)
		}
	}
	if err := r.Patch(ctx, aimc, "a.b", types.NewProperty(types.DataTypeDefXSDDouble)); err != nil || !strings.HasPrefix(f.requests[len(f.requests)-1], "PATCH /sm/aimc/submodel-elements/a.b/$value") {
		t.Errorf("patch: %v, %s", err, f.requests[len(f.requests)-1])
	}
	if sm, err := r.Get(ctx, aimc, false); err != nil || sm.ID() != aimc {
		t.Errorf("get: %v", err)
	}
	if transport.n.Load() == 0 {
		t.Error("the endpoints were not called with HTTPClient")
	}

	// No usable endpoint is ErrNoEndpoint, and says why.
	for id, why := range map[string]string{
		"urn:x:other-origin":    "https://elsewhere.example, file:///etc/passwd not usable or not in aas.origins",
		"urn:x:shell-interface": "no SUBMODEL-3.x endpoint",
		"urn:x:pinned":          "$value#, " + srv.URL + "/sm/victim?a=b, http://user:pw@",
		"urn:x:soap":            "no SUBMODEL-3.x endpoint",
		"urn:x:claims":          srv.URL + "/sm/victim serves the submodel urn:x:victim",
		"urn:x:registered":      "https://elsewhere.example not usable",
	} {
		requests := len(f.requests)
		_, err := r.Get(ctx, id, false)
		if !errors.Is(err, ErrNoEndpoint) || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", id, err)
		}
		if id != "urn:x:claims" && len(f.requests) != requests {
			t.Errorf("%s: an endpoint was called", id)
		}
	}

	// Elements are read and written only at an endpoint that serves the
	// submodel of the descriptor.
	requests := len(f.requests)
	if err := r.Patch(ctx, "urn:x:claims", "a", types.NewProperty(types.DataTypeDefXSDDouble)); !errors.Is(err, ErrNoEndpoint) {
		t.Errorf("patch at another submodel: %v", err)
	}
	if _, err := r.Value(ctx, "urn:x:claims", "a"); !errors.Is(err, ErrNoEndpoint) {
		t.Errorf("value at another submodel: %v", err)
	}
	for _, req := range f.requests[requests:] {
		if !strings.HasSuffix(req, "/$metadata ") {
			t.Errorf("request to another submodel: %s", req)
		}
	}

	// A redirect to another origin is not followed.
	other := &fake{}
	f.redirect = other.start(t).URL + "/sm/x"
	if err := r.Patch(ctx, "urn:x:redirect", "a", types.NewProperty(types.DataTypeDefXSDDouble)); !errors.Is(err, ErrNoEndpoint) || len(other.requests) != 0 {
		t.Errorf("redirect: %v, %v", err, other.requests)
	}
	if _, err := r.Get(ctx, "urn:x:unregistered", false); !errors.Is(err, ErrNotRegistered) || errors.Is(err, ErrNoEndpoint) {
		t.Errorf("unregistered: %v", err)
	}
	requests = len(f.requests)
	f.status = http.StatusInternalServerError
	if _, err := r.Get(ctx, "urn:x:new", false); err == nil || errors.Is(err, ErrNoEndpoint) || errors.Is(err, ErrNotRegistered) {
		t.Errorf("registry error: %v", err)
	}
	if len(f.requests) != requests {
		t.Error("an endpoint was called without a descriptor")
	}

	// A listing forgets the verified endpoints of submodels it does not see.
	f.shells, f.submodels = []any{}, []any{}
	if _, err := r.List(ctx); err != nil || len(r.verified) != 0 {
		t.Errorf("verified after an empty listing: %v, %v", r.verified, err)
	}

	// Without a submodel registry, a submodel no listing saw is not found.
	onlyAAS := &Registries{AAS: client.Server{BaseURL: srv.URL}, Origins: []string{srv.URL}}
	if _, err := onlyAAS.Get(ctx, aimc, false); !errors.Is(err, ErrNotRegistered) {
		t.Errorf("only the AAS registry: %v", err)
	}
}
