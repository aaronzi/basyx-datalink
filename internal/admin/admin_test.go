// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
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
	h := Handler(token, f, slog.New(slog.NewTextHandler(io.Discard, nil)))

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
		if c.status == http.StatusUnauthorized && (w.Header().Get("WWW-Authenticate") != "Bearer" || f.server != nil) {
			t.Errorf("%s: browsed without the token", c.name)
		}
	}
}

// TestBrowseLimit: at most maxBrowses run at once; more are refused.
func TestBrowseLimit(t *testing.T) {
	f := &fakeBrowser{wait: make(chan struct{}), entered: make(chan struct{})}
	h := Handler(token, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	h := Handler(token, &fakeBrowser{empty: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w := call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"nodes":[],"truncated":false}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestOpenAPI(t *testing.T) {
	h := Handler(token, &fakeBrowser{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/browse:") {
		t.Fatalf("%d", w.Code)
	}
	// Other methods and paths are not served.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/browse", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /browse: %d", w.Code)
	}
}
