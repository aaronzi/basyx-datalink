// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"go.yaml.in/yaml/v3"
)

const token = "0123456789abcdef"

// fakeBrowser records the browse and answers with err, or one node, or
// none if empty.
type fakeBrowser struct {
	server     *aid.OPCUA
	node, path string
	err        error
	empty      bool
	wait       chan struct{} // if set, browses wait for it
	entered    chan struct{} // and tell they started waiting
}

func (f *fakeBrowser) BrowseOPCUA(_ context.Context, server *aid.OPCUA, node, path string) ([]endpoint.Node, bool, error) {
	if f.wait != nil {
		f.entered <- struct{}{}
		<-f.wait
		return nil, false, nil
	}
	f.server, f.node, f.path = server, node, path
	if f.err != nil || f.empty {
		return nil, false, f.err
	}
	return []endpoint.Node{{NodeID: "ns=2;s=T", NodeClass: "Variable", Type: "number"}}, true, nil
}

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// handler serves the API with the static token and no plans.
func handler(b Browser) http.Handler {
	return API{Auth: Token(token), Browser: b, Plans: func() []runtime.Status { return nil }, Ready: func() bool { return true }, Reload: func() {}, Log: discard}.Handler()
}

func call(h http.Handler, auth, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/browse", strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestBrowse(t *testing.T) {
	f := &fakeBrowser{}
	h := handler(f)

	w := call(h, "Bearer "+token, `{"base": "opc.tcp://PM-200.local/ua/"}`)
	var resp browseResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(resp.Nodes) != 1 || resp.Nodes[0].NodeID != "ns=2;s=T" || !resp.Truncated {
		t.Errorf("response %+v", resp)
	}
	if *f.server != (aid.OPCUA{Endpoint: "opc.tcp://pm-200.local:4840/ua", Host: "pm-200.local:4840"}) || f.node != "i=85" || f.path != "/Objects" {
		t.Errorf("browsed %+v %q %q", f.server, f.node, f.path)
	}
	// A node without a path, and one with.
	call(h, "Bearer "+token, `{"base": "opc.tcp://h", "node": "ns=2;s=D"}`)
	if f.node != "ns=2;s=D" || f.path != "" {
		t.Errorf("browsed %q %q", f.node, f.path)
	}
	call(h, "Bearer "+token, `{"base": "opc.tcp://h", "node": "ns=2;s=D", "browsePath": "/Objects/2:D"}`)
	if f.path != "/Objects/2:D" {
		t.Errorf("browsed %q %q", f.node, f.path)
	}

	for _, c := range []struct {
		name, auth, body string
		err              error
		status           int
	}{
		{"no token", "", `{"base": "opc.tcp://h"}`, nil, http.StatusUnauthorized},
		{"wrong token", "Bearer " + token + "x", `{"base": "opc.tcp://h"}`, nil, http.StatusUnauthorized},
		{"not bearer", "Basic " + token, `{"base": "opc.tcp://h"}`, nil, http.StatusUnauthorized},
		{"no JSON", "Bearer " + token, `base`, nil, http.StatusBadRequest},
		{"too large", "Bearer " + token, `{"base": "opc.tcp://h", "pad": "` + strings.Repeat("a", 70<<10) + `"}`, nil, http.StatusBadRequest},
		{"no base", "Bearer " + token, `{}`, nil, http.StatusBadRequest},
		{"HTTP base", "Bearer " + token, `{"base": "http://h"}`, nil, http.StatusBadRequest},
		{"bad node", "Bearer " + token, `{"base": "opc.tcp://h", "node": "ns=x"}`, nil, http.StatusBadRequest},
		{"namespace URI", "Bearer " + token, `{"base": "opc.tcp://h", "node": "nsu=urn:a;s=T"}`, nil, http.StatusBadRequest}, // not yet
		{"relative path", "Bearer " + token, `{"base": "opc.tcp://h", "node": "i=85", "browsePath": "Objects"}`, nil, http.StatusBadRequest},
		{"denied", "Bearer " + token, `{"base": "opc.tcp://h"}`, fmt.Errorf("h:4840: %w", netguard.ErrDenied), http.StatusForbidden},
		{"unknown node", "Bearer " + token, `{"base": "opc.tcp://h"}`, fmt.Errorf("x: %w", endpoint.ErrUnknownNode), http.StatusNotFound},
		{"unreachable", "Bearer " + token, `{"base": "opc.tcp://h"}`, errors.New("connection refused"), http.StatusBadGateway},
	} {
		f.err, f.server = c.err, nil
		w := call(h, c.auth, c.body)
		var e map[string]string
		if w.Code != c.status || json.Unmarshal(w.Body.Bytes(), &e) != nil || e["error"] == "" {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.status)
		}
		if strings.HasSuffix(c.name, "URI") && !strings.Contains(e["error"], "not supported yet") {
			t.Errorf("%s: %s", c.name, e["error"])
		}
		if c.name == "denied" && strings.Contains(e["error"], "h:4840") {
			t.Errorf("%s: the error tells the address: %s", c.name, e["error"])
		}
		if c.status == http.StatusUnauthorized && (!strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Bearer") || f.server != nil) {
			t.Errorf("%s: browsed without the token", c.name)
		}
	}
}

// TestBrowseLimit: at most maxBrowses run at once; more are refused.
func TestBrowseLimit(t *testing.T) {
	f := &fakeBrowser{wait: make(chan struct{}), entered: make(chan struct{})}
	h := handler(f)
	done := make(chan int)
	for range maxBrowses {
		go func() { done <- call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`).Code }()
		<-f.entered
	}
	if w := call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`); w.Code != http.StatusTooManyRequests {
		t.Errorf("one more: %d", w.Code)
	}
	close(f.wait)
	for range maxBrowses {
		if code := <-done; code != http.StatusOK {
			t.Errorf("a waiting browse: %d", code)
		}
	}
}

func TestBrowseNothing(t *testing.T) {
	h := handler(&fakeBrowser{empty: true})
	w := call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"nodes":[],"truncated":false}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestOpenAPI(t *testing.T) {
	h := handler(&fakeBrowser{})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil))
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]any
		}
	}
	if err := yaml.Unmarshal(w.Body.Bytes(), &doc); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %v", w.Code, err)
	}
	// Each route of the handler is described.
	for path, method := range map[string]string{"/healthz": "get", "/readyz": "get", "/mappings": "get", "/mappings/{id}": "get", "/reload": "post", "/browse": "post"} {
		op, ok := doc.Paths[path][method]
		if !ok {
			t.Errorf("%s %s is not described", method, path)
		}
		// The answers of require.
		for _, code := range []string{"401", "403", "503"} {
			if _, ok := op.Responses[code]; !ok && path != "/healthz" && path != "/readyz" {
				t.Errorf("%s %s has no %s", method, path, code)
			}
		}
	}
	// Other methods and paths are not served.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/browse", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /browse: %d", w.Code)
	}
}

// TestEndpoints: the probes need no token, the status needs the viewer
// role and a discovery the operator role; without authentication, only
// the probes are served.
func TestEndpoints(t *testing.T) {
	ready, reloads := false, 0
	plans := []runtime.Status{{ID: "urn:x/aimc#0", State: "running"}, {ID: "urn:x/aimc#1", State: "invalid", Findings: []string{"f"}}}
	api := API{Plans: func() []runtime.Status { return plans }, Ready: func() bool { return ready }, Reload: func() { reloads++ }, Log: discard}
	is := newIssuer(t)
	api.Auth = is.auth()
	h := api.Handler()
	viewerToken := is.token(t, "RS256", viewer(Viewer))
	operatorToken := is.token(t, "RS256", viewer(Operator))

	if w := get(h, "/healthz", ""); w.Code != http.StatusOK {
		t.Errorf("healthz: %d", w.Code)
	}
	if w := get(h, "/readyz", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("readyz before the discovery: %d", w.Code)
	}
	ready = true
	if w := get(h, "/readyz", ""); w.Code != http.StatusOK {
		t.Errorf("readyz: %d", w.Code)
	}

	w := get(h, "/mappings", viewerToken)
	var list struct{ Mappings []runtime.Status }
	if err := json.Unmarshal(w.Body.Bytes(), &list); w.Code != http.StatusOK || err != nil || len(list.Mappings) != 2 || list.Mappings[1].Findings[0] != "f" {
		t.Fatalf("mappings: %d %s", w.Code, w.Body)
	}
	id := base64.RawURLEncoding.EncodeToString([]byte("urn:x/aimc#0"))
	var one runtime.Status
	if w := get(h, "/mappings/"+id, viewerToken); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &one) != nil || one.State != "running" {
		t.Errorf("one mapping: %d %s", w.Code, w.Body)
	}
	for path, want := range map[string]int{
		"/mappings/" + base64.RawURLEncoding.EncodeToString([]byte("urn:y")): http.StatusNotFound,
		"/mappings/" + base64.URLEncoding.EncodeToString([]byte("urn:y")):    http.StatusNotFound, // padded
		"/mappings/" + id + "=":   http.StatusBadRequest,
		"/mappings/" + id + "%2F": http.StatusBadRequest,
	} {
		if w := get(h, path, viewerToken); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
	if w := get(h, "/mappings", operatorToken); w.Code != http.StatusForbidden {
		t.Errorf("mappings as operator: %d", w.Code)
	}
	if w := get(h, "/mappings", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("mappings without a token: %d", w.Code)
	}

	post := func(token string) int {
		r := httptest.NewRequest(http.MethodPost, "/reload", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := post(viewerToken); code != http.StatusForbidden || reloads != 0 {
		t.Errorf("reload as viewer: %d, %d reloads", code, reloads)
	}
	if code := post(operatorToken); code != http.StatusAccepted || reloads != 1 {
		t.Errorf("reload as operator: %d, %d reloads", code, reloads)
	}
	if w := call(h, "Bearer "+viewerToken, `{"base": "opc.tcp://h"}`); w.Code != http.StatusForbidden {
		t.Errorf("browse as viewer: %d", w.Code)
	}

	// No plans give an empty list, and without authentication only the
	// probes and the description are there.
	plans = nil
	if w := get(h, "/mappings", viewerToken); strings.TrimSpace(w.Body.String()) != `{"mappings":[]}` {
		t.Errorf("no plans: %s", w.Body)
	}
	api.Auth = nil
	h = api.Handler()
	for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusOK, "/openapi.yaml": http.StatusOK, "/mappings": http.StatusNotFound} {
		if w := get(h, path, viewerToken); w.Code != want {
			t.Errorf("without authentication, %s: %d, want %d", path, w.Code, want)
		}
	}
}
