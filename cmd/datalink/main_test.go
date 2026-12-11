// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"

	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
)

func TestServeAdmin(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := endpoint.NewPool(netguard.New(nil), nil, client.Server{}, log)
	file := filepath.Join(t.TempDir(), "token")
	cfg := &config.Config{}
	cfg.Admin.Listen, cfg.Admin.Token.File = "127.0.0.1:0", file

	for _, short := range []string{"", "too-short\n"} {
		if err := os.WriteFile(file, []byte(short), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := serveAdmin(cfg, pool, log); err == nil || !strings.Contains(err.Error(), "16 characters") {
			t.Errorf("token %q: %v", short, err)
		}
	}
	cfg.Admin.Token.File = filepath.Join(t.TempDir(), "missing")
	if _, _, err := serveAdmin(cfg, pool, log); err == nil {
		t.Error("missing token file accepted")
	}

	// A good token serves the API, which wants it, and reaches devices
	// through the pool, whose empty allowlist denies them.
	cfg.Admin.Token.File = file
	if err := os.WriteFile(file, []byte("0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, stop, err := serveAdmin(cfg, pool, log)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for auth, want := range map[string]int{"": http.StatusUnauthorized, "Bearer 0123456789abcdef": http.StatusForbidden} {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/browse", strings.NewReader(`{"base": "opc.tcp://127.0.0.1:1"}`))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("token %q: %d, want %d", auth, resp.StatusCode, want)
		}
	}
}
