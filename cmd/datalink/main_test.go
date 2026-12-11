// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
)

func TestServeAdmin(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := endpoint.NewPool(netguard.New(nil), nil, aasclient.Repository{}, log)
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

// TestStopAdmin: stopping the admin API ends a browse that still runs, here
// on a server that accepts the connection and never answers.
func TestStopAdmin(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := silent.Accept(); err == nil {
			accepted <- c
		}
	}()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := endpoint.NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), nil, aasclient.Repository{}, log)
	defer pool.Close()
	cfg := &config.Config{}
	cfg.Admin.Listen, cfg.Admin.Token.File = "127.0.0.1:0", filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(cfg.Admin.Token.File, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, stop, err := serveAdmin(cfg, pool, log)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/browse", strings.NewReader(`{"base": "opc.tcp://`+silent.Addr().String()+`"}`))
		req.Header.Set("Authorization", "Bearer 0123456789abcdef")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
		close(done)
	}()
	select {
	case c := <-accepted:
		defer func() { _ = c.Close() }()
	case <-time.After(5 * time.Second):
		t.Fatal("the browse did not connect")
	}

	start := time.Now()
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the browse still runs")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("stopping took %v", d)
	}
}

// TestAASIdentity: the token goes to the configured AAS servers and the
// feed, and to nothing else.
func TestAASIdentity(t *testing.T) {
	var parameters string
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parameters = r.FormValue("audience") + " " + r.FormValue("resource")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
	}))
	defer tokens.Close()
	got := map[string]string{}
	server := func(name string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got[name] = r.Header.Get("Authorization")
		}))
		t.Cleanup(s.Close)
		return s
	}
	registry, endpoint, feed, other := server("registry"), server("endpoint"), server("feed"), server("other")
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	text := fmt.Sprintf("aas:\n  submodelRegistry: %s/api\n  origins: [%s]\n  auth:\n    oidc: { tokenUrl: %s, clientId: d, clientSecret: { file: %s }, audience: a, resource: urn:r }\nevents:\n  source: feed\n  feed: { url: %s }\n",
		registry.URL, endpoint.URL, tokens.URL, secret, feed.URL)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c := aasHTTPClient(cfg)
	for _, s := range []*httptest.Server{registry, endpoint, feed, other} {
		resp, err := c.Get(s.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	want := map[string]string{"registry": "Bearer t", "endpoint": "Bearer t", "feed": "Bearer t", "other": ""}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if parameters != "a urn:r" {
		t.Fatalf("audience and resource %q", parameters)
	}
}
