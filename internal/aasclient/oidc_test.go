// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aasclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// tokenServer issues the tokens t1, t2, ... valid for expiresIn seconds to
// the client datalink with the secret s3cret.
func tokenServer(t *testing.T, expiresIn int) (*httptest.Server, *atomic.Int32) {
	var issued atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, ok := r.BasicAuth()
		if !ok || id != "datalink" || secret != "s3cret" || r.FormValue("grant_type") != "client_credentials" ||
			r.FormValue("scope") != "aas" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"t%d","token_type":"Bearer","expires_in":%d}`, issued.Add(1), expiresIn)
	}))
	t.Cleanup(server.Close)
	return server, &issued
}

func oidcClient(tokens *httptest.Server, origins ...string) *http.Client {
	return &http.Client{Transport: &OIDC{Base: http.DefaultTransport, Origins: origins, TokenURL: tokens.URL,
		ClientID: "datalink", Scopes: []string{"aas"}, Secret: func() (string, error) { return "s3cret", nil },
		TokenClient: tokens.Client()}}
}

// TestOIDCOnlyToTheOrigins: the AAS server gets the token, reused across
// requests; a host it redirects to does not.
func TestOIDCOnlyToTheOrigins(t *testing.T) {
	tokens, issued := tokenServer(t, 3600)
	elsewhere := make(chan string, 1)
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		elsewhere <- r.Header.Get("Authorization")
	}))
	defer other.Close()
	var seen []string
	var mu sync.Mutex
	aas := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.URL.Path == "/file" {
			http.Redirect(w, r, other.URL+"/manual.pdf", http.StatusFound)
		}
	}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	for _, path := range []string{"/a", "/b", "/file"} {
		resp, err := c.Get(aas.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if got := strings.Join(seen, ","); got != "Bearer t1,Bearer t1,Bearer t1" {
		t.Fatalf("the AAS server saw %q", got)
	}
	if got := <-elsewhere; got != "" {
		t.Fatalf("the other host got %q", got)
	}
	if n := issued.Load(); n != 1 {
		t.Fatalf("%d tokens", n)
	}
}

// TestOIDCRevoked: after a 401 the request is sent once more, body and all,
// with a new token; requests refused at once fetch one new token together.
func TestOIDCRevoked(t *testing.T) {
	tokens, issued := tokenServer(t, 3600)
	aas := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer t1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	if _, err := c.Get(aas.URL); err != nil { // t1, refused, then t2
		t.Fatal(err)
	}
	issued.Store(0) // t1 again
	c = oidcClient(tokens, secrets.Origin(aas.URL))
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			want := fmt.Sprint("value ", i)
			resp, err := c.Post(aas.URL, "text/plain", strings.NewReader(want))
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			if got, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || string(got) != want {
				t.Errorf("%d %q, want %q", resp.StatusCode, got, want)
			}
		})
	}
	wg.Wait()
	if n := issued.Load(); n != 2 {
		t.Fatalf("%d tokens for 20 refused requests", n)
	}
}

// TestOIDCExpiry: a token that is about to expire is replaced before use.
func TestOIDCExpiry(t *testing.T) {
	tokens, issued := tokenServer(t, 5) // within the margin of oauth2
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	for range 3 {
		resp, err := c.Get(aas.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if n := issued.Load(); n != 3 {
		t.Fatalf("%d tokens", n)
	}
}

// TestOIDCErrors: a refused client or an unreadable secret fails the
// request without calling the AAS server.
func TestOIDCErrors(t *testing.T) {
	tokens, _ := tokenServer(t, 3600)
	var calls atomic.Int32
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer aas.Close()
	for name, secret := range map[string]func() (string, error){
		"wrong secret":      func() (string, error) { return "wrong", nil },
		"unreadable secret": func() (string, error) { return "", errors.New("no such file") },
	} {
		c := oidcClient(tokens, secrets.Origin(aas.URL))
		c.Transport.(*OIDC).Secret = secret
		_, err := c.Get(aas.URL)
		if err == nil || !strings.Contains(err.Error(), "token") && !strings.Contains(err.Error(), "clientSecret") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the AAS server was called %d times", n)
	}
}

// TestOIDCTokenEndpointFails: a token endpoint that redirects or fails is
// asked once, and the secret goes nowhere else.
func TestOIDCTokenEndpointFails(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer other.Close()
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer aas.Close()
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/token", http.StatusTemporaryRedirect)
		},
		"failure": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
	} {
		var asked atomic.Int32
		tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			answer(w, r)
		}))
		c := oidcClient(tokens, secrets.Origin(aas.URL))
		if _, err := c.Get(aas.URL); err == nil {
			t.Errorf("%s: no error", name)
		}
		tokens.Close()
		if n := asked.Load(); n != 1 {
			t.Errorf("%s: the token endpoint was asked %d times", name, n)
		}
	}
	if n := elsewhere.Load(); n != 0 {
		t.Fatalf("the other host got %d token requests", n)
	}
}

// TestOIDCStalled: while the identity provider does not answer, a request
// gives up at its own deadline, and the fetch still serves the others.
func TestOIDCStalled(t *testing.T) {
	asked, release := make(chan struct{}, 4), make(chan struct{})
	var issued atomic.Int32
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		issued.Add(1)
		asked <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
	}))
	defer tokens.Close()
	defer close(release)
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	first := make(chan error, 1)
	go func() {
		resp, err := c.Get(aas.URL)
		if err == nil {
			_ = resp.Body.Close()
		}
		first <- err
	}()
	<-asked
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, aas.URL, nil)
	begin := time.Now()
	if _, err := c.Do(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("waited %v for a deadline of 100ms", d)
	}
	release <- struct{}{}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if n := issued.Load(); n != 1 {
		t.Fatalf("%d token requests", n)
	}
}

// onceReader is a body that can not be read again.
type onceReader struct{ io.Reader }

// TestOIDCNotReplayable: a refused request whose body can not be sent
// again gives the 401 instead of a retry without the body.
func TestOIDCNotReplayable(t *testing.T) {
	tokens, issued := tokenServer(t, 3600)
	aas := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	req, _ := http.NewRequest(http.MethodPost, aas.URL, onceReader{strings.NewReader("v")})
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || issued.Load() != 1 {
		t.Fatalf("%d after %d tokens", resp.StatusCode, issued.Load())
	}
}

// TestOIDCParameters: audience and resource reach the token endpoint only
// if set.
func TestOIDCParameters(t *testing.T) {
	got := make(chan url.Values, 2)
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got <- r.PostForm
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
	}))
	defer tokens.Close()
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer aas.Close()
	for _, set := range []bool{false, true} {
		c := oidcClient(tokens, secrets.Origin(aas.URL))
		if set {
			c.Transport.(*OIDC).Audience, c.Transport.(*OIDC).Resource = "https://basyx.example/api", "urn:basyx:aas"
		}
		resp, err := c.Get(aas.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		form := <-got
		audience, resource := form.Get("audience"), form.Get("resource")
		if set && (audience != "https://basyx.example/api" || resource != "urn:basyx:aas") ||
			!set && (form.Has("audience") || form.Has("resource")) || form.Get("scope") != "aas" {
			t.Errorf("set %v: %v", set, form)
		}
	}
}

// TestOIDCRefusedAlways: a server that refuses every token, such as after
// a wrong audience, costs a new token only after a growing wait, not one
// per request.
func TestOIDCRefusedAlways(t *testing.T) {
	tokens, issued := tokenServer(t, 3600)
	var calls atomic.Int32
	aas := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	get := func() {
		t.Helper()
		resp, err := c.Get(aas.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("got %s", resp.Status)
		}
	}
	for range 50 {
		get()
	}
	if n, m := issued.Load(), calls.Load(); n != 2 || m != 51 {
		t.Fatalf("%d tokens and %d calls for 50 requests", n, m)
	}
	time.Sleep(1100 * time.Millisecond)
	get()
	if n := issued.Load(); n != 3 {
		t.Fatalf("%d tokens after the wait", n)
	}
}

// TestOIDCFetchBackoff: after a failed token request, requests fail at
// once with its error for a while instead of each asking again.
func TestOIDCFetchBackoff(t *testing.T) {
	var asked atomic.Int32
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tokens.Close()
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	for range 10 {
		if _, err := c.Get(aas.URL); err == nil || !strings.Contains(err.Error(), "getting a token") {
			t.Fatalf("got %v", err)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the token endpoint was asked %d times", n)
	}
}

// closeCounter is a request body that counts its closes.
type closeCounter struct {
	io.Reader
	closed *atomic.Int32
}

func (c closeCounter) Close() error {
	c.closed.Add(1)
	return nil
}

// TestOIDCClosesBody: a request that fails for want of a token has its body
// closed, as http.Client expects of a transport.
func TestOIDCClosesBody(t *testing.T) {
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tokens.Close()
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer aas.Close()
	var closed atomic.Int32
	req, _ := http.NewRequest(http.MethodPost, aas.URL, closeCounter{strings.NewReader("v"), &closed})
	if _, err := oidcClient(tokens, secrets.Origin(aas.URL)).Transport.RoundTrip(req); err == nil {
		t.Fatal("no error")
	}
	if n := closed.Load(); n != 1 {
		t.Fatalf("closed %d times", n)
	}
}

// TestOIDCRevokedAgain: once a new token works, the next revocation gets a
// new token at once again.
func TestOIDCRevokedAgain(t *testing.T) {
	tokens, issued := tokenServer(t, 3600)
	revoked := map[string]bool{"Bearer t1": true}
	var mu sync.Mutex
	aas := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if revoked[r.Header.Get("Authorization")] {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	for i, want := range []string{"t2 after t1", "t2 again", "t3 after t2"} {
		if i == 2 {
			mu.Lock()
			revoked["Bearer t2"] = true
			mu.Unlock()
		}
		resp, err := c.Get(aas.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s after %d tokens", want, resp.Status, issued.Load())
		}
	}
}
