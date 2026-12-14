// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package admin

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/go-jose/go-jose/v4"
)

// issuer is an identity provider in the test that serves its discovery
// document and keys, an RSA and an EC one, and signs tokens.
type issuer struct {
	*httptest.Server
	rsa, ec   crypto.Signer
	discovery atomic.Int32 // discovery requests, also while down
	fetches   atomic.Int32 // key requests, also while down
	down      atomic.Bool
	hang      chan struct{}     // if set before requests, key requests wait for it
	extra     []json.RawMessage // keys published besides the issuer's
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	is := &issuer{rsa: rk, ec: ek}
	is.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			is.discovery.Add(1)
		case "/certs":
			is.fetches.Add(1)
			if is.hang != nil {
				<-is.hang
			}
		}
		if is.down.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": is.URL, "jwks_uri": is.URL + "/certs",
				"id_token_signing_alg_values_supported": []string{"RS256", "ES256"}})
		case "/certs":
			keys := slices.Clone(is.extra)
			for _, k := range []jose.JSONWebKey{
				{Key: is.rsa.Public(), KeyID: "RS256", Algorithm: "RS256", Use: "sig"},
				{Key: ek.Public(), KeyID: "ES256", Algorithm: "ES256", Use: "sig"},
			} {
				b, _ := k.MarshalJSON()
				keys = append(keys, b)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(is.Close)
	return is
}

// token signs the claims with the key for the algorithm, with the issuer,
// audience datalink and an expiry in a minute unless the claims set them.
// "none" gives an unsigned token.
func (is *issuer) token(t *testing.T, alg string, claims map[string]any) string {
	t.Helper()
	all := map[string]any{"iss": is.URL, "aud": "datalink", "sub": "studio", "exp": time.Now().Add(time.Minute).Unix()}
	maps.Copy(all, claims)
	payload, _ := json.Marshal(all)
	if alg == "none" {
		return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
	}
	key := is.rsa
	if alg == "ES256" {
		key = is.ec
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.SignatureAlgorithm(alg), Key: jose.JSONWebKey{Key: key, KeyID: alg}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	out, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// hs256 signs the claims with HMAC, the key being the audience.
func (is *issuer) hs256(t *testing.T, claims map[string]any) string {
	t.Helper()
	all := map[string]any{"iss": is.URL, "aud": "datalink", "exp": time.Now().Add(time.Minute).Unix()}
	maps.Copy(all, claims)
	payload, _ := json.Marshal(all)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte("datalink-datalink-datalink-datal")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	jws, _ := signer.Sign(payload)
	out, _ := jws.CompactSerialize()
	return out
}

func (is *issuer) auth() *OIDC {
	return &OIDC{Issuer: is.URL, Audience: "datalink", RolesClaim: "realm_access.roles", Client: is.Client(), Log: discard}
}

func viewer(roles ...string) map[string]any {
	r := make([]any, len(roles))
	for i, s := range roles {
		r[i] = s
	}
	return map[string]any{"realm_access": map[string]any{"roles": r}}
}

func get(h http.Handler, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestOIDC: a token of the issuer for the audience, signed with its key and
// not expired, gets in with its roles; any other does not.
func TestOIDC(t *testing.T) {
	is := newIssuer(t)
	h := API{Auth: is.auth(), Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	forger := newIssuer(t) // signs with another key
	for _, c := range []struct {
		name   string
		token  string
		status int
	}{
		{"viewer", is.token(t, "RS256", viewer(Viewer)), http.StatusOK},
		{"audience in a list", is.token(t, "RS256", map[string]any{"aud": []string{"other", "datalink"}, "realm_access": viewer(Viewer)["realm_access"]}), http.StatusOK},
		{"other role", is.token(t, "RS256", viewer(Operator, "viewer")), http.StatusForbidden},
		{"no roles", is.token(t, "RS256", nil), http.StatusForbidden},
		{"other audience", is.token(t, "RS256", map[string]any{"aud": "other", "realm_access": viewer(Viewer)["realm_access"]}), http.StatusUnauthorized},
		{"other issuer", is.token(t, "RS256", map[string]any{"iss": "https://elsewhere", "realm_access": viewer(Viewer)["realm_access"]}), http.StatusUnauthorized},
		{"expired", is.token(t, "RS256", map[string]any{"exp": time.Now().Add(-time.Minute).Unix(), "realm_access": viewer(Viewer)["realm_access"]}), http.StatusUnauthorized},
		{"ES256", is.token(t, "ES256", viewer(Viewer)), http.StatusOK},
		{"HS256", is.hs256(t, viewer(Viewer)), http.StatusUnauthorized},
		{"none", is.token(t, "none", viewer(Viewer)), http.StatusUnauthorized},
		{"other key", forger.token(t, "RS256", map[string]any{"iss": is.URL, "realm_access": viewer(Viewer)["realm_access"]}), http.StatusUnauthorized},
		{"not a JWT", "abc", http.StatusUnauthorized},
	} {
		if w := get(h, "/mappings", c.token); w.Code != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.status)
		}
	}
	// The scheme is case-insensitive.
	r := httptest.NewRequest(http.MethodGet, "/mappings", nil)
	r.Header.Set("Authorization", "bearer "+is.token(t, "RS256", viewer(Viewer)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("lowercase scheme: %d %s", w.Code, w.Body)
	}
	// One fetch: the forged token came within refetch of it.
	if n, f := is.discovery.Load(), is.fetches.Load(); n != 1 || f != 1 {
		t.Errorf("%d discoveries, %d fetches", n, f)
	}
}

// TestRefusalsLogged: each refusal is logged with its reason, the route and,
// for a missing role, the roles the token has; the token never is, and what
// the caller sends does not make the line long.
func TestRefusalsLogged(t *testing.T) {
	is := newIssuer(t)
	var buf bytes.Buffer
	h := API{Auth: is.auth(), Plans: func() []runtime.Status { return nil }, Log: slog.New(slog.NewTextHandler(&buf, nil))}.Handler()
	operator := is.token(t, "RS256", viewer(Operator, "viewer"))
	expired := is.token(t, "RS256", map[string]any{"exp": time.Now().Add(-time.Minute).Unix(), "realm_access": viewer(Viewer)["realm_access"]})
	for _, c := range []struct {
		name, token string
		want        []string
	}{
		{"no token", "", []string{"status=401", `reason="a bearer token is required"`}},
		{"expired", expired, []string{"status=401", `reason="the bearer token is not valid"`, "expired"}},
		{"other role", operator, []string{"status=403", `reason="the role ` + Viewer + ` is required"`, `roles="[` + Operator + ` viewer]"`}},
	} {
		buf.Reset()
		get(h, "/mappings", c.token)
		line := buf.String()
		for _, want := range append(c.want, `msg="admin API request refused"`, `route="GET /mappings"`) {
			if !strings.Contains(line, want) {
				t.Errorf("%s: %q lacks %q", c.name, line, want)
			}
		}
		if c.token != "" && strings.Contains(line, c.token) {
			t.Errorf("%s: the token is logged", c.name)
		}
	}
	// A long path and a long algorithm name in the token's header.
	long := strings.Repeat("a", 100000)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"` + long + `"}`))
	buf.Reset()
	get(h, "/mappings/"+long, header+".e30.c2ln")
	if line := buf.String(); len(line) > 1000 || !strings.Contains(line, `route="GET /mappings/{id}"`) || !strings.Contains(line, "status=401") {
		t.Errorf("%d bytes: %.300s", len(line), line)
	}
	buf.Reset()
	get(h, "/mappings", is.token(t, "RS256", viewer(Viewer)))
	if buf.Len() != 0 {
		t.Errorf("an accepted request is logged: %s", buf.String())
	}
}

// TestForgedTokens: tokens that no key verifies do not each make DataLink
// fetch the keys, also when they come at once.
func TestForgedTokens(t *testing.T) {
	is, forger := newIssuer(t), newIssuer(t)
	h := API{Auth: is.auth(), Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	if w := get(h, "/mappings", is.token(t, "RS256", viewer(Viewer))); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	forged := forger.token(t, "RS256", map[string]any{"iss": is.URL, "realm_access": viewer(Viewer)["realm_access"]})
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if w := get(h, "/mappings", forged); w.Code != http.StatusUnauthorized {
				t.Errorf("forged: %d", w.Code)
			}
		})
	}
	wg.Wait()
	if f := is.fetches.Load(); f != 1 {
		t.Errorf("%d fetches", f)
	}
	if w := get(h, "/mappings", is.token(t, "ES256", viewer(Viewer))); w.Code != http.StatusOK {
		t.Errorf("after the forged tokens: %d %s", w.Code, w.Body)
	}
}

// TestCancelledCaller: a caller that gives up does not fail the fetch for
// the others.
func TestCancelledCaller(t *testing.T) {
	is := newIssuer(t)
	h := API{Auth: is.auth(), Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mappings", nil)
	r.Header.Set("Authorization", "Bearer "+is.token(t, "RS256", viewer(Viewer)))
	h.ServeHTTP(httptest.NewRecorder(), r)
	if w := get(h, "/mappings", is.token(t, "RS256", viewer(Viewer))); w.Code != http.StatusOK {
		t.Errorf("after a cancelled caller: %d %s", w.Code, w.Body)
	}
}

// TestOIDCUnavailable: without the provider, requests fail with 503 and do
// not each ask it again; with jwksUrl, there is no discovery.
func TestOIDCUnavailable(t *testing.T) {
	is := newIssuer(t)
	is.down.Store(true)
	h := API{Auth: is.auth(), Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	for range 3 {
		if w := get(h, "/mappings", is.token(t, "RS256", viewer(Viewer))); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	}
	if w := get(h, "/mappings", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", w.Code)
	}

	// One discovery, then none within refetch.
	if n, f := is.discovery.Load(), is.fetches.Load(); n != 1 || f != 0 {
		t.Errorf("%d discoveries and %d fetches while down", n, f)
	}

	// With jwksUrl and the provider down, also 503.
	a := is.auth()
	a.JWKSURL = is.URL + "/certs"
	h = API{Auth: a, Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	if w := get(h, "/mappings", is.token(t, "RS256", viewer(Viewer))); w.Code != http.StatusServiceUnavailable {
		t.Errorf("jwksUrl while down: %d %s", w.Code, w.Body)
	}

	is.down.Store(false)
	a = is.auth()
	a.Issuer, a.JWKSURL = "http://keycloak:8080/realms/basyx", is.URL+"/certs"
	h = API{Auth: a, Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	if w := get(h, "/mappings", is.token(t, "RS256", map[string]any{"iss": a.Issuer, "realm_access": viewer(Viewer)["realm_access"]})); w.Code != http.StatusOK {
		t.Errorf("with jwksUrl: %d %s", w.Code, w.Body)
	}
	if n := is.discovery.Load(); n != 1 {
		t.Errorf("%d discoveries", n)
	}
}

// backdate makes the last fetch of the keys older than refetch.
func backdate(k *keySet) {
	k.mu.Lock()
	k.fetched = k.fetched.Add(-refetch)
	k.mu.Unlock()
}

// TestRecoveryAndRotation: after the provider was down, and after it
// rotated its keys, the keys are fetched again once refetch has passed.
func TestRecoveryAndRotation(t *testing.T) {
	is := newIssuer(t)
	k := &keySet{issuer: is.URL, client: is.Client(), log: discard}
	ctx := context.Background()
	is.down.Store(true)
	if _, err := k.VerifySignature(ctx, is.token(t, "RS256", nil)); !errors.Is(err, errUnavailable) {
		t.Fatalf("while down: %v", err)
	}
	is.down.Store(false)
	if _, err := k.VerifySignature(ctx, is.token(t, "RS256", nil)); !errors.Is(err, errUnavailable) {
		t.Fatalf("within refetch of the failure: %v", err)
	}
	backdate(k)
	if _, err := k.VerifySignature(ctx, is.token(t, "RS256", nil)); err != nil {
		t.Fatalf("after the outage: %v", err)
	}

	rotated, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	is.rsa = rotated
	if _, err := k.VerifySignature(ctx, is.token(t, "RS256", nil)); err == nil || errors.Is(err, errUnavailable) {
		t.Fatalf("a new key within refetch: %v", err)
	}
	backdate(k)
	if _, err := k.VerifySignature(ctx, is.token(t, "RS256", nil)); err != nil {
		t.Fatalf("after the rotation: %v", err)
	}
	if f := is.fetches.Load(); f != 2 {
		t.Errorf("%d fetches", f)
	}
}

// TestUnusableKeys: keys DataLink can not use do not spoil the others.
func TestUnusableKeys(t *testing.T) {
	is := newIssuer(t)
	is.extra = []json.RawMessage{
		[]byte(`{"kty":"OKP","crv":"Ed448","x":"AAAA","kid":"ed448"}`),
		[]byte(`{"kty":"EC","crv":"secp256k1","x":"AAAA","y":"AAAA","kid":"k1","alg":"ES256K"}`),
	}
	// Keycloak's encryption key, here the issuer's own RSA key: tokens
	// signed with it do not get in.
	enc, _ := jose.JSONWebKey{Key: is.rsa.Public(), KeyID: "RS256", Algorithm: "RSA-OAEP", Use: "enc"}.MarshalJSON()
	is.extra = append(is.extra, enc)
	k := &keySet{issuer: is.URL, client: is.Client(), log: discard}
	keys, err := k.load()
	if err != nil || len(keys) != 2 {
		t.Fatalf("%d keys, %v", len(keys), err)
	}
	h := API{Auth: is.auth(), Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	if w := get(h, "/mappings", is.token(t, "RS256", viewer(Viewer))); w.Code != http.StatusOK {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// TestWaitingCallerGivesUp: a caller that waits for a slow fetch returns at
// its own deadline.
func TestWaitingCallerGivesUp(t *testing.T) {
	is := newIssuer(t)
	is.hang = make(chan struct{})
	defer close(is.hang)
	h := API{Auth: is.auth(), Plans: func() []runtime.Status { return nil }, Log: discard}.Handler()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mappings", nil)
	r.Header.Set("Authorization", "Bearer "+is.token(t, "RS256", viewer(Viewer)))
	start := time.Now()
	h.ServeHTTP(httptest.NewRecorder(), r)
	if d := time.Since(start); d > time.Second {
		t.Errorf("returned after %v", d)
	}
}

func TestRoles(t *testing.T) {
	claims := map[string]any{
		"realm_access":           map[string]any{"roles": []any{"a", 1, "b"}},
		"https://example.com/r":  []any{"c"},
		"scope":                  "d e",
		"resource_access":        map[string]any{"datalink": map[string]any{"roles": []any{"f"}}},
		"realm_access.roles.not": "x",
	}
	for claim, want := range map[string][]string{
		"realm_access.roles":             {"a", "b"},
		"https://example.com/r":          {"c"},
		"scope":                          {"d", "e"},
		"resource_access.datalink.roles": {"f"},
		"missing.path":                   nil,
		"realm_access":                   nil,
	} {
		if got := roles(claims, claim); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", claim, got, want)
		}
	}
}

// TestToken: the static token has every role.
func TestToken(t *testing.T) {
	got, err := Token(token).Roles(context.Background(), token)
	if err != nil || !slices.Equal(got, []string{Viewer, Operator, Device}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := Token(token).Roles(context.Background(), strings.ToUpper(token)); err == nil {
		t.Fatal("another token was accepted")
	}
}

// TestKeysOverHTTPS: keys do not come over http from a remote host, neither
// by discovery nor by a redirect.
func TestKeysOverHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": "https://" + r.Host, "jwks_uri": "http://192.0.2.1/certs"})
		case "/certs":
			http.Redirect(w, r, "http://192.0.2.1/certs", http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	for name, k := range map[string]*keySet{
		"discovery": {issuer: srv.URL, client: srv.Client(), log: discard},
		"redirect":  {issuer: srv.URL, url: srv.URL + "/certs", client: srv.Client(), log: discard},
	} {
		if _, err := k.load(); err == nil || !strings.Contains(err.Error(), "not https") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestOneFetchAtATime: callers that need a fetch while one runs wait for
// it instead of starting their own.
func TestOneFetchAtATime(t *testing.T) {
	is, forger := newIssuer(t), newIssuer(t)
	k := &keySet{issuer: is.URL, client: is.Client(), log: discard}
	ctx := context.Background()
	if _, err := k.VerifySignature(ctx, is.token(t, "RS256", nil)); err != nil {
		t.Fatal(err)
	}
	backdate(k)
	is.hang = make(chan struct{})
	forged := forger.token(t, "RS256", nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { _, _ = k.VerifySignature(ctx, forged) })
	}
	for deadline := time.Now().Add(5 * time.Second); is.fetches.Load() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no fetch")
		}
	}
	time.Sleep(50 * time.Millisecond) // for any further fetch to start
	close(is.hang)
	wg.Wait()
	if f := is.fetches.Load(); f != 2 {
		t.Errorf("%d fetches", f)
	}
}
