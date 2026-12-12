// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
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
	discovery atomic.Int32 // discovery requests
	fetches   atomic.Int32 // key requests
	down      atomic.Bool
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
		if is.down.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			is.discovery.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": is.URL, "jwks_uri": is.URL + "/certs",
				"id_token_signing_alg_values_supported": []string{"RS256", "ES256"}})
		case "/certs":
			is.fetches.Add(1)
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
				{Key: rk.Public(), KeyID: "RS256", Algorithm: "RS256", Use: "sig"},
				{Key: ek.Public(), KeyID: "ES256", Algorithm: "ES256", Use: "sig"},
			}})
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
	// One fetch: the forged token came within refetch of it.
	if n, f := is.discovery.Load(), is.fetches.Load(); n != 1 || f != 1 {
		t.Errorf("%d discoveries, %d fetches", n, f)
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

	if f := is.discovery.Load() + is.fetches.Load(); f != 0 {
		t.Errorf("%d requests to the provider while down", f)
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
	if n := is.discovery.Load(); n != 0 {
		t.Errorf("%d discoveries", n)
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
