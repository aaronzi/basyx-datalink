// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/go-jose/go-jose/v4"
)

// The roles of the admin API's callers, as the identity provider names
// them.
const (
	Viewer   = "datalink-viewer"   // reads the status of the plans
	Operator = "datalink-operator" // runs a full discovery
	Device   = "datalink-device"   // reaches devices, such as by browsing
)

// errUnavailable: the identity provider could not be asked for its keys.
var errUnavailable = errors.New("the identity provider is not reachable")

// Auth gives the roles of the caller with a bearer token.
type Auth interface {
	Roles(ctx context.Context, token string) ([]string, error)
}

// Token is the static token, which has every role.
type Token string

// Roles gives every role for the token, and an error for any other.
func (t Token) Roles(_ context.Context, token string) ([]string, error) {
	if subtle.ConstantTimeCompare([]byte(token), []byte(t)) != 1 {
		return nil, errors.New("not the admin token")
	}
	return []string{Viewer, Operator, Device}, nil
}

// OIDC accepts the access tokens of an issuer for an audience, with the
// roles in a claim.
type OIDC struct {
	Issuer   string
	Audience string
	JWKSURL  string // found by discovery at the issuer if empty
	// RolesClaim is a claim, or a path of claims split by dots such as
	// realm_access.roles.
	RolesClaim string
	Client     *http.Client // toward the identity provider
	Log        *slog.Logger

	once     sync.Once
	verifier *oidc.IDTokenVerifier
}

// algorithms are the asymmetric ones; HS256 would make the audience's
// shared secret a key.
var algorithms = []string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "PS256", "PS384", "PS512", "EdDSA"}

// unavailableKey carries a flag that the key set sets when it could not
// fetch the keys, since go-oidc does not wrap the key set's errors.
type unavailableKey struct{}

// Roles verifies the token and gives the roles in its claim.
func (o *OIDC) Roles(ctx context.Context, token string) ([]string, error) {
	o.once.Do(func() {
		keys := &keySet{issuer: o.Issuer, url: o.JWKSURL, client: o.Client, log: o.Log}
		o.verifier = oidc.NewVerifier(o.Issuer, keys, &oidc.Config{ClientID: o.Audience, SupportedSigningAlgs: algorithms})
	})
	var down atomic.Bool
	idToken, err := o.verifier.Verify(context.WithValue(ctx, unavailableKey{}, &down), token)
	if down.Load() {
		return nil, errUnavailable
	}
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		return nil, err
	}
	return roles(claims, o.RolesClaim), nil
}

// refetch is the least time between two fetches of the keys, so that
// forged tokens do not make DataLink ask the provider for each.
const refetch = 10 * time.Second

// keySet holds the issuer's keys. It fetches them, after discovery if it
// has no URL for them, at the first token and when no key verifies a
// token, at most once per refetch, and independent of the caller's
// request.
type keySet struct {
	issuer, url string
	client      *http.Client
	log         *slog.Logger

	mu       sync.Mutex
	keys     []jose.JSONWebKey
	fetched  time.Time     // when the last attempt ended
	failed   bool          // the last attempt
	inflight chan struct{} // closed when the running fetch ends
}

func (k *keySet) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	algs := make([]jose.SignatureAlgorithm, len(algorithms))
	for i, a := range algorithms {
		algs[i] = jose.SignatureAlgorithm(a)
	}
	jws, err := jose.ParseSignedCompact(jwt, algs)
	if err != nil {
		return nil, err
	}
	for started := false; ; {
		k.mu.Lock()
		keys, at := k.keys, k.fetched
		k.mu.Unlock()
		if payload, ok := verifyWith(jws, keys); ok {
			return payload, nil
		}
		k.mu.Lock()
		if !k.fetched.Equal(at) {
			k.mu.Unlock()
			continue // new keys meanwhile
		}
		failed, wait := k.failed, k.inflight
		if wait == nil && !started && time.Since(at) >= refetch {
			wait, started = make(chan struct{}), true
			k.inflight = wait
			go k.refresh(wait)
		}
		k.mu.Unlock()
		if wait == nil {
			// No fetch now: answer with the keys there are.
			return nil, k.unavailable(ctx, failed)
		}
		// Waiting is up to the caller; the fetch goes on without it.
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// refresh fetches the keys and closes done.
func (k *keySet) refresh(done chan struct{}) {
	keys, err := k.load()
	if err != nil {
		k.log.Warn("fetching the keys of the admin API's identity provider failed", "issuer", k.issuer, "error", err, "retry", refetch.String())
	}
	k.mu.Lock()
	k.fetched, k.failed, k.inflight = time.Now(), err != nil, nil
	if err == nil {
		k.keys = keys
	}
	k.mu.Unlock()
	close(done)
}

// unavailable flags the caller's request if the keys could not be fetched.
func (k *keySet) unavailable(ctx context.Context, failed bool) error {
	if !failed {
		return errors.New("no key of the issuer verifies the token")
	}
	if down, ok := ctx.Value(unavailableKey{}).(*atomic.Bool); ok {
		down.Store(true)
	}
	return errUnavailable
}

func verifyWith(jws *jose.JSONWebSignature, keys []jose.JSONWebKey) ([]byte, bool) {
	kid := jws.Signatures[0].Header.KeyID
	for _, key := range keys {
		if kid == "" || key.KeyID == kid {
			if payload, err := jws.Verify(&key); err == nil {
				return payload, true
			}
		}
	}
	return nil, false
}

// load fetches the keys, after discovery if needed.
func (k *keySet) load() ([]jose.JSONWebKey, error) {
	// The keys decide every role, so they come over https, also after a
	// redirect or from discovery.
	client := *k.client
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !config.SecureURL(req.URL.String()) {
			return fmt.Errorf("redirected to %s, which is not https", req.URL.Redacted())
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(context.Background(), &client), 10*time.Second)
	defer cancel()
	url := k.url
	if url == "" {
		p, err := oidc.NewProvider(ctx, k.issuer)
		if err != nil {
			return nil, err
		}
		var meta struct {
			JWKSURL string `json:"jwks_uri"`
		}
		if err := p.Claims(&meta); err != nil || meta.JWKSURL == "" {
			return nil, fmt.Errorf("the issuer's discovery has no jwks_uri: %v", err)
		}
		url = meta.JWKSURL
		if !config.SecureURL(url) {
			return nil, fmt.Errorf("the issuer's jwks_uri %s is not https", url)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	var set struct{ Keys []json.RawMessage }
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	// Keys DataLink can not use are left out (RFC 7517, section 5), such
	// as encryption keys or those of curves go-jose does not know.
	var keys []jose.JSONWebKey
	for _, raw := range set.Keys {
		var key jose.JSONWebKey
		if json.Unmarshal(raw, &key) != nil || (key.Use != "" && key.Use != "sig") ||
			(key.Algorithm != "" && !slices.Contains(algorithms, key.Algorithm)) {
			continue
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// roles reads the roles at the claim: a claim of that name, else the path
// of claims split by dots. A list of strings or one string with roles
// split by spaces.
func roles(claims map[string]any, claim string) []string {
	v, ok := claims[claim]
	if !ok {
		var cur any = claims
		for part := range strings.SplitSeq(claim, ".") {
			m, _ := cur.(map[string]any)
			cur = m[part]
		}
		v = cur
	}
	switch v := v.(type) {
	case string:
		return strings.Fields(v)
	case []any:
		var out []string
		for _, r := range v {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// require serves next to callers with the role. Refusals are logged with
// the route and the reason, never the token, so that a wrong role mapping at
// the identity provider shows in DataLink's log and not only at the caller.
// The route is the pattern, not the path, and errors are cut, so that a
// caller without a token can not write long lines into the log.
func (a API) require(role string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refuse := func(status int, message string, attrs ...any) {
			a.Log.Info("admin API request refused", append([]any{"route", r.Pattern, "status", status, "reason", message}, attrs...)...)
			fail(w, status, message)
		}
		// The scheme is case-insensitive (RFC 9110, section 11.1).
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			refuse(http.StatusUnauthorized, "a bearer token is required")
			return
		}
		got, err := a.Auth.Roles(r.Context(), token)
		switch {
		case errors.Is(err, errUnavailable):
			refuse(http.StatusServiceUnavailable, "the identity provider is not reachable; try again")
			return
		case err != nil:
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			refuse(http.StatusUnauthorized, "the bearer token is not valid", "error", cut(err.Error(), 256))
			return
		}
		if slices.Contains(got, role) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
		refuse(http.StatusForbidden, "the role "+role+" is required", "roles", got)
	})
}

// cut shortens s to at most n bytes.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
