// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package admin serves DataLink's admin API. Its first slice is POST
// /browse, which lists the nodes of an OPC UA server for Studio, behind a
// static bearer token until OIDC.
package admin

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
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

// Handler serves the admin API to the caller with the token.
func Handler(token string, browser Browser, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(openAPI)
	})
	mux.Handle("POST /browse", authorized(token, browse(browser, log)))
	return mux
}

func authorized(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, "a valid bearer token is required")
			return
		}
		next.ServeHTTP(w, r)
	})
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
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(browseResponse{Nodes: nodes, Truncated: truncated})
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
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
