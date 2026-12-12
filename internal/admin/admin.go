// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package admin serves DataLink's admin API: the probes, the status of the
// plans, a full discovery on request, and POST /browse, which lists the
// nodes of an OPC UA server for Studio. Callers other than probes need a
// bearer token with the role of the request.
package admin

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
)

//go:embed openapi.yaml
var openAPI []byte

// browseTimeout bounds one browse, connecting included.
const browseTimeout = 15 * time.Second

// maxBrowses is the most browses that run at once; each may connect a
// session of its own to a device.
const maxBrowses = 4

// Browser lists the nodes of an OPC UA server; the endpoint pool.
type Browser interface {
	BrowseOPCUA(ctx context.Context, server *aid.OPCUA, node, path string) ([]endpoint.Node, bool, error)
}

// API is what the admin API serves.
type API struct {
	Auth    Auth // nil serves only the probes and the OpenAPI description
	Browser Browser
	Plans   func() []runtime.Status
	Ready   func() bool // whether the first discovery was applied
	Reload  func()      // starts a full discovery
	Log     *slog.Logger
}

// Handler serves the API.
func (a API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(openAPI)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !a.Ready() {
			reply(w, http.StatusServiceUnavailable, map[string]string{"status": "the first discovery has not finished"})
			return
		}
		reply(w, http.StatusOK, map[string]string{"status": "ready"})
	})
	if a.Auth == nil {
		return mux
	}
	mux.Handle("POST /browse", require(a.Auth, Device, browse(a.Browser, a.Log)))
	mux.Handle("GET /mappings", require(a.Auth, Viewer, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plans := a.Plans()
		if plans == nil {
			plans = []runtime.Status{}
		}
		reply(w, http.StatusOK, map[string]any{"mappings": plans})
	})))
	mux.Handle("GET /mappings/{id}", require(a.Auth, Viewer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Padding is optional, as in BaSyx Go.
		enc, raw := base64.RawURLEncoding.Strict(), r.PathValue("id")
		if strings.HasSuffix(raw, "=") {
			enc = base64.URLEncoding.Strict()
		}
		id, err := enc.DecodeString(raw)
		if err != nil {
			fail(w, http.StatusBadRequest, "the ID must be base64url-encoded")
			return
		}
		for _, p := range a.Plans() {
			if p.ID == string(id) {
				reply(w, http.StatusOK, p)
				return
			}
		}
		fail(w, http.StatusNotFound, "no mapping has this ID on this replica")
	})))
	mux.Handle("POST /reload", require(a.Auth, Operator, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.Log.Info("a full discovery was requested through the admin API")
		a.Reload()
		reply(w, http.StatusAccepted, map[string]string{"status": "a full discovery runs"})
	})))
	return mux
}

type browseRequest struct {
	Base       string `json:"base"`       // the AID interface's base, such as opc.tcp://pm-200.local:4840
	Node       string `json:"node"`       // the node to list; the Objects folder if empty
	BrowsePath string `json:"browsePath"` // the node's browse path, if known
}

type browseResponse struct {
	Nodes     []endpoint.Node `json:"nodes"`
	Truncated bool            `json:"truncated"`
}

func browse(browser Browser, log *slog.Logger) http.Handler {
	running := make(chan struct{}, maxBrowses)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req browseRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			fail(w, http.StatusBadRequest, "the body is not a browse request: "+err.Error())
			return
		}
		server, err := aid.OPCUAServer(req.Base)
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.Node == "" {
			req.Node, req.BrowsePath = "i=85", "/Objects"
		}
		if err := aid.CheckNodeID(req.Node); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.BrowsePath != "" && !strings.HasPrefix(req.BrowsePath, "/") {
			fail(w, http.StatusBadRequest, "browsePath must start with /")
			return
		}
		select {
		case running <- struct{}{}:
			defer func() { <-running }()
		default:
			fail(w, http.StatusTooManyRequests, "too many browses at once; try again")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), browseTimeout)
		defer cancel()
		nodes, truncated, err := browser.BrowseOPCUA(ctx, server, req.Node, req.BrowsePath)
		if err == nil {
			if nodes == nil {
				nodes = []endpoint.Node{}
			}
			reply(w, http.StatusOK, browseResponse{Nodes: nodes, Truncated: truncated})
			return
		}
		log.Info("browse failed", "base", req.Base, "node", req.Node, "error", err)
		switch {
		case errors.Is(err, netguard.ErrDenied):
			// Not the error itself: it has the address the name resolved to.
			fail(w, http.StatusForbidden, "the server's address is not on the allowlist")
		case errors.Is(err, endpoint.ErrUnknownNode):
			fail(w, http.StatusNotFound, err.Error())
		default:
			fail(w, http.StatusBadGateway, err.Error())
		}
	})
}

func fail(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]string{"error": message})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
