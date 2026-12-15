// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package secrets

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeVault serves one KV version 2 secret and the Kubernetes login.
type fakeVault struct {
	mu       sync.Mutex
	status   int    // of reads, if not 200
	token    string // the one reads take
	reads    int
	logins   int
	password string
	hang     chan struct{} // if set, requests wait for it
	noLookup bool          // tokens can not look themselves up
	asked    atomic.Int32  // requests, also hanging ones
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.asked.Add(1)
	f.mu.Lock()
	hang := f.hang
	f.mu.Unlock()
	if hang != nil {
		<-hang
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/v1/auth/token/lookup-self":
		if r.Header.Get("X-Vault-Token") != f.token || f.noLookup {
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"data":{}}`))
	case "/v1/auth/kubernetes/login":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["role"] != "datalink" || body["jwt"] != "service-account-jwt" {
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
			return
		}
		f.logins++
		_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": f.token, "lease_duration": 3600}})
	case "/v1/kv/data/datalink/pm?200":
		f.reads++
		switch {
		case r.Header.Get("X-Vault-Token") != f.token:
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
		case f.status != 0:
			http.Error(w, `{"errors":["sealed"]}`, f.status)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"data": map[string]any{"username": "meter", "password": f.password, "port": 8080}}})
		}
	case "/v1/kv/data/datalink/denied":
		f.reads++
		http.Error(w, `{"errors":["1 error occurred:\n\t* permission denied\n\n"]}`, http.StatusForbidden)
	default:
		http.Error(w, `{"errors":[]}`, http.StatusNotFound)
	}
}

func (f *fakeVault) count() (reads, logins int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads, f.logins
}

func TestVaultToken(t *testing.T) {
	fake := &fakeVault{token: "vault-token", password: "pm200-password"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	t.Setenv("VAULT_TOKEN_TEST", "vault-token")
	var logged bytes.Buffer
	UseVault(&Vault{Address: srv.URL, Mount: "kv", Token: Secret{Env: "VAULT_TOKEN_TEST"}, Client: srv.Client(),
		Log: slog.New(slog.NewTextHandler(&logged, nil))})
	defer UseVault(nil)
	password := Secret{Vault: VaultRef{Path: "datalink/pm?200", Key: "password"}}

	if v, err := password.Read(); err != nil || v != "pm200-password" {
		t.Fatalf("got %q, %v", v, err)
	}
	if v, err := (Secret{Vault: VaultRef{Path: "datalink/pm?200", Key: "username"}}).Read(); err != nil || v != "meter" {
		t.Fatalf("got %q, %v", v, err)
	}
	if reads, _ := fake.count(); reads != 1 {
		t.Errorf("%d reads, want 1 for both fields", reads)
	}
	for _, ref := range []VaultRef{{"datalink/pm?200", "port"}, {"datalink/pm?200", "missing"}, {"datalink/other", "password"}} {
		if _, err := (Secret{Vault: ref}).Read(); err == nil {
			t.Errorf("%v: no error", ref)
		}
	}

	// After a minute, a read gives the last value and Vault is asked apart;
	// while it is down the last value stays in use.
	v := vault.Load()
	settle := func() { // waits for the request apart
		v.asking.Lock()
		v.asking.Unlock() //nolint:staticcheck // an empty critical section on purpose
	}
	expire := func() {
		v.mu.Lock()
		c := v.cache["datalink/pm?200"]
		c.at = c.at.Add(-cacheFor)
		v.cache["datalink/pm?200"] = c
		v.mu.Unlock()
	}
	for _, status := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		fake.mu.Lock()
		fake.password, fake.status = "rotated", status
		fake.mu.Unlock()
		expire()
		if v, err := password.Read(); err != nil || v != "pm200-password" {
			t.Fatalf("while Vault answers %d: %q, %v", status, v, err)
		}
		settle()
		reads, _ := fake.count()
		if v, err := password.Read(); err != nil || v != "pm200-password" {
			t.Fatalf("after Vault answered %d: %q, %v", status, v, err)
		}
		settle()
		if again, _ := fake.count(); again != reads {
			t.Errorf("Vault was asked again right after it answered %d", status)
		}
	}
	if n := strings.Count(logged.String(), "the last value of a secret from Vault stays in use"); n != 3 || strings.Contains(logged.String(), "pm200-password") || !strings.Contains(logged.String(), "status 503 sealed") {
		t.Errorf("%d warnings in %s", n, logged.String())
	}
	fake.mu.Lock()
	fake.status = 0
	fake.mu.Unlock()
	expire()
	if v, err := password.Read(); err != nil || v != "pm200-password" {
		t.Fatalf("the read that asks Vault apart: %q, %v", v, err)
	}
	settle()
	if v, err := password.Read(); err != nil || v != "rotated" {
		t.Fatalf("after the rotation: %q, %v", v, err)
	}

	// A refused token is an error, not the last value.
	t.Setenv("VAULT_TOKEN_TEST", "revoked")
	expire()
	_, _ = password.Read()
	settle()
	if _, err := password.Read(); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("with a revoked token: %v", err)
	}
}

func TestVaultKubernetes(t *testing.T) {
	fake := &fakeVault{token: "first", password: "secret"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	jwt := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(jwt, []byte("service-account-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := &Vault{Address: srv.URL + "/", Mount: "kv", Role: "datalink", AuthMount: "kubernetes", JWTFile: jwt, Client: srv.Client()}
	ref := VaultRef{Path: "datalink/pm?200", Key: "password"}
	if s, err := v.read(ref); err != nil || s != "secret" {
		t.Fatalf("got %q, %v", s, err)
	}
	// The token is revoked: DataLink logs in again once.
	fake.mu.Lock()
	fake.token = "second"
	fake.mu.Unlock()
	v.cache = nil
	if s, err := v.read(ref); err != nil || s != "secret" {
		t.Fatalf("after the revocation: %q, %v", s, err)
	}
	if reads, logins := fake.count(); reads != 3 || logins != 2 {
		t.Errorf("%d reads and %d logins, want 3 and 2", reads, logins)
	}
	// The next login is due after 2/3 of the lease of an hour.
	if due := time.Until(v.expires); due < 39*time.Minute || due > 40*time.Minute {
		t.Errorf("next login in %v, want 40 minutes", due)
	}
	v.cache, v.expires = nil, time.Now()
	if s, err := v.read(ref); err != nil || s != "secret" {
		t.Fatalf("after the lease: %q, %v", s, err)
	}
	if reads, logins := fake.count(); reads != 4 || logins != 3 {
		t.Errorf("%d reads and %d logins, want 4 and 3", reads, logins)
	}
	v.Role, v.token, v.cache = "other", "", nil
	if _, err := v.read(ref); err == nil || !strings.Contains(err.Error(), "logging in as other") {
		t.Errorf("with another role: %v", err)
	}
}

// TestVaultRefused: a path the policy refuses costs one read per 10
// seconds, not per use, and no new login, and the error says why in one
// line.
func TestVaultRefused(t *testing.T) {
	fake := &fakeVault{token: "first"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	jwt := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(jwt, []byte("service-account-jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := &Vault{Address: srv.URL, Mount: "kv", Role: "datalink", AuthMount: "kubernetes", JWTFile: jwt, Client: srv.Client()}
	for range 5 {
		if _, err := v.read(VaultRef{"datalink/denied", "password"}); err == nil || !strings.HasSuffix(err.Error(), "status 403 1 error occurred: * permission denied") {
			t.Fatalf("got %v", err)
		}
	}
	if reads, logins := fake.count(); reads != 1 || logins != 1 {
		t.Errorf("%d reads and %d logins for 5 uses, want 1 and 1", reads, logins)
	}
}

// TestVaultNoDefaultPolicy: if the token can not look itself up, a path
// the policy refuses causes a login at most every 5 minutes, and a revoked
// token is replaced after them.
func TestVaultNoDefaultPolicy(t *testing.T) {
	fake := &fakeVault{token: "first", noLookup: true, password: "secret"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	jwt := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(jwt, []byte("service-account-jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := &Vault{Address: srv.URL, Mount: "kv", Role: "datalink", AuthMount: "kubernetes", JWTFile: jwt, Client: srv.Client()}
	denied := VaultRef{"datalink/denied", "password"}
	for range 3 {
		v.cache = nil // as after 10 seconds
		if _, err := v.read(denied); err == nil {
			t.Fatal("a refused path was read")
		}
	}
	if _, logins := fake.count(); logins != 2 {
		t.Errorf("%d logins, want 2", logins)
	}
	fake.mu.Lock()
	fake.token = "second" // revoked
	fake.mu.Unlock()
	v.cache = nil
	ref := VaultRef{"datalink/pm?200", "password"}
	if _, err := v.read(ref); err == nil {
		t.Error("read with a revoked token within 5 minutes of a login")
	}
	v.cache, v.forced = nil, v.forced.Add(-reloginAfter)
	if s, err := v.read(ref); err != nil || s != "secret" {
		t.Errorf("after 5 minutes: %q, %v", s, err)
	}
}

// TestVaultRetry: Vault is asked again 10 seconds after it was down or
// gave an error, and a refresh that finds a fresh entry does not ask it.
func TestVaultRetry(t *testing.T) {
	fake := &fakeVault{token: "vault-token", password: "secret"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	t.Setenv("VAULT_TOKEN_TEST", "vault-token")
	v := &Vault{Address: srv.URL, Mount: "kv", Token: Secret{Env: "VAULT_TOKEN_TEST"}, Client: srv.Client()}
	back := func(path string, d time.Duration) {
		v.mu.Lock()
		c := v.cache[path]
		c.at = c.at.Add(-d)
		v.cache[path] = c
		v.mu.Unlock()
	}
	asks := func(path string, want int32) {
		t.Helper()
		before := fake.asked.Load()
		v.refresh(path)
		if n := fake.asked.Load() - before; n != want {
			t.Errorf("%s: Vault asked %d times, want %d", path, n, want)
		}
	}
	ok, denied := "datalink/pm?200", "datalink/denied"
	asks(ok, 1)
	asks(ok, 0) // as for a reader that waited for another's request
	fake.mu.Lock()
	fake.status = http.StatusServiceUnavailable
	fake.mu.Unlock()
	back(ok, cacheFor)
	asks(ok, 1)
	back(ok, retryAfter-time.Second)
	asks(ok, 0)
	back(ok, time.Second)
	asks(ok, 1)
	asks(denied, 1)
	back(denied, retryAfter-time.Second)
	asks(denied, 0)
	back(denied, time.Second)
	asks(denied, 1)
}

// TestVaultOneAtATime: first reads at the same time make one login, not
// one each.
func TestVaultOneAtATime(t *testing.T) {
	hang := make(chan struct{})
	fake := &fakeVault{token: "first", password: "secret", hang: hang}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	jwt := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(jwt, []byte("service-account-jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := &Vault{Address: srv.URL, Mount: "kv", Role: "datalink", AuthMount: "kubernetes", JWTFile: jwt, Client: srv.Client()}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if s, err := v.read(VaultRef{"datalink/pm?200", "password"}); err != nil || s != "secret" {
				t.Errorf("got %q, %v", s, err)
			}
		})
	}
	for fake.asked.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // time for the others to ask too, if they could
	close(hang)
	wg.Wait()
	if reads, logins := fake.count(); reads != 1 || logins != 1 {
		t.Errorf("%d reads and %d logins, want 1 and 1", reads, logins)
	}
}

// TestVaultDown: the last value stays in use while Vault breaks its answer
// off or can not be reached at all.
func TestVaultDown(t *testing.T) {
	fake := &fakeVault{token: "vault-token", password: "secret"}
	var short atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if short.Load() {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"data":`))
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	t.Setenv("VAULT_TOKEN_TEST", "vault-token")
	v := &Vault{Address: srv.URL, Mount: "kv", Token: Secret{Env: "VAULT_TOKEN_TEST"}, Client: srv.Client()}
	ref := VaultRef{"datalink/pm?200", "password"}
	if _, err := v.read(ref); err != nil {
		t.Fatal(err)
	}
	for _, down := range []func(){func() { short.Store(true) }, srv.Close} {
		down()
		v.mu.Lock()
		c := v.cache[ref.Path]
		c.at = c.at.Add(-cacheFor)
		v.cache[ref.Path] = c
		v.mu.Unlock()
		if c := v.refresh(ref.Path); c.err != nil {
			t.Fatalf("the last value was dropped: %v", c.err)
		}
		if s, err := v.read(ref); err != nil || s != "secret" {
			t.Errorf("got %q, %v", s, err)
		}
	}
}

// TestVaultHangs: while Vault hangs, reads that have a last value give it
// at once, also the one that asks Vault.
func TestVaultHangs(t *testing.T) {
	fake := &fakeVault{token: "vault-token", password: "secret"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	t.Setenv("VAULT_TOKEN_TEST", "vault-token")
	v := &Vault{Address: srv.URL, Mount: "kv", Token: Secret{Env: "VAULT_TOKEN_TEST"}, Client: srv.Client()}
	ref := VaultRef{"datalink/pm?200", "password"}
	if _, err := v.read(ref); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	c := v.cache[ref.Path]
	c.at = c.at.Add(-cacheFor)
	v.cache[ref.Path] = c
	v.mu.Unlock()
	hang := make(chan struct{})
	fake.mu.Lock()
	fake.hang = hang
	fake.mu.Unlock()
	asked := fake.asked.Load()
	for i := range 2 {
		start := time.Now()
		if s, err := v.read(ref); err != nil || s != "secret" || time.Since(start) > time.Second {
			t.Errorf("read %d: %q, %v after %v while Vault hangs", i, s, err, time.Since(start))
		}
	}
	for deadline := time.Now().Add(5 * time.Second); fake.asked.Load() == asked; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Vault was not asked")
		}
	}
	close(hang)
	v.asking.Lock()   // the request apart ends
	v.asking.Unlock() //nolint:staticcheck // an empty critical section on purpose
	if n := fake.asked.Load() - asked; n != 1 {
		t.Errorf("Vault was asked %d times, want 1", n)
	}
}

// TestVaultRedirect: the token does not follow a redirect.
func TestVaultRedirect(t *testing.T) {
	var leaked atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		leaked.Store(r.Header.Get("X-Vault-Token") != "")
	}))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/v1/kv/data/p", http.StatusTemporaryRedirect))
	defer srv.Close()
	t.Setenv("VAULT_TOKEN_TEST", "vault-token")
	v := &Vault{Address: srv.URL, Mount: "kv", Token: Secret{Env: "VAULT_TOKEN_TEST"}, Client: &http.Client{}}
	if _, err := v.read(VaultRef{"p", "k"}); err == nil || leaked.Load() {
		t.Errorf("error %v, token sent along %v", err, leaked.Load())
	}
}

func TestSecretCheck(t *testing.T) {
	for _, s := range []Secret{
		{Env: "A", File: "/f"},
		{Env: "A", Vault: VaultRef{"p", "k"}},
		{Vault: VaultRef{Path: "p"}},
		{Vault: VaultRef{Path: "a/../b", Key: "k"}},
		{Vault: VaultRef{Path: "/a", Key: "k"}},
		{Vault: VaultRef{Key: "k"}},
	} {
		if s.Check() == nil {
			t.Errorf("%+v passed", s)
		}
	}
	for _, s := range []Secret{{}, {Env: "A"}, {File: "/f"}, {Vault: VaultRef{"datalink/pm-200", "password"}}} {
		if err := s.Check(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	if _, err := (Secret{Vault: VaultRef{"p", "k"}}).Read(); err == nil {
		t.Error("a vault secret was read without vault")
	}
}
