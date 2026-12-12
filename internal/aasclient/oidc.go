// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aasclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// OIDC is a transport that sends a bearer token from the client credentials
// grant, but only to the origins of the AAS servers: a redirect elsewhere,
// such as to the external file of a File element, goes without it. It
// fetches a new token before the old one expires, and once again after a
// 401, since the identity provider may revoke a token at any time. This is
// the recipe of the AAS client's design (Token Revocation).
type OIDC struct {
	Base     http.RoundTripper
	Origins  []string // in the form of secrets.Origin
	TokenURL string
	ClientID string
	Scopes   []string
	// Audience and Resource are sent if set, for identity providers that
	// need them: Auth0 the audience, ADFS the resource (RFC 8707).
	Audience string
	Resource string
	// Secret reads the client secret, for every new token, so that a
	// rotated secret is used without a restart. Without a Secret, Key reads
	// the private key in PEM with which the client signs an assertion
	// instead (private_key_jwt), and KeyID names it to the identity provider.
	// Without either, the client certificate of TokenClient's TLS
	// connection authenticates the client (tls_client_auth, RFC 8705).
	Secret func() (string, error)
	Key    func() (string, error)
	KeyID  string
	// AssertionAudience is the audience of the assertion: the token
	// endpoint if empty, as RFC 7523 says and Okta and Entra ID expect; the
	// issuer for providers that follow its update, such as Keycloak 26.
	AssertionAudience string
	// TokenClient calls the token endpoint; it must have a timeout.
	TokenClient *http.Client

	mu       sync.Mutex
	token    *oauth2.Token
	fetching *fetch // nil if no token request is in flight
	// After a failed token request, requests fail with its error until
	// failedUntil; after a refused token, the next refusal fetches a new
	// one only from refetchAt. Both waits double up to maxBackoff, so that
	// a broken setup does not cost a token request per AAS request.
	failed        error
	failedUntil   time.Time
	failBackoff   time.Duration
	refetchAt     time.Time
	refuseBackoff time.Duration
}

// Backoff after failed token requests and refused tokens.
const (
	minBackoff = time.Second
	maxBackoff = time.Minute
)

func grow(d time.Duration) time.Duration {
	return min(max(2*d, minBackoff), maxBackoff)
}

// RoundTrip sends the request, with the token if it goes to an AAS server.
func (o *OIDC) RoundTrip(req *http.Request) (*http.Response, error) {
	if !slices.Contains(o.Origins, secrets.Origin(req.URL.String())) {
		return o.Base.RoundTrip(req)
	}
	resp, token, err := o.send(req)
	// A request without a body, such as a GET, has no GetBody either.
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	if err != nil || resp.StatusCode != http.StatusUnauthorized || !replayable || !o.invalidate(token) {
		return resp, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	retry := req.Clone(req.Context())
	if req.GetBody != nil {
		if retry.Body, err = req.GetBody(); err != nil {
			return nil, err
		}
	}
	resp, _, err = o.send(retry)
	if err == nil && resp.StatusCode != http.StatusUnauthorized {
		o.mu.Lock()
		o.refuseBackoff, o.refetchAt = 0, time.Time{} // the new token works
		o.mu.Unlock()
	}
	return resp, err
}

func (o *OIDC) send(req *http.Request) (*http.Response, string, error) {
	token, err := o.Token(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close() // as the Base would have
		}
		return nil, "", err
	}
	withToken := req.Clone(req.Context())
	withToken.Header.Set("Authorization", "Bearer "+token)
	resp, err := o.Base.RoundTrip(withToken)
	return resp, token, err
}

// Token gives the current access token, or waits for a new one, but no
// longer than ctx allows: a stalled identity provider must not hold up a
// request past its own deadline. Requests share one fetch at a time.
func (o *OIDC) Token(ctx context.Context) (string, error) {
	o.mu.Lock()
	if o.token.Valid() { // until shortly before it expires
		token := o.token.AccessToken
		o.mu.Unlock()
		return token, nil
	}
	if o.failed != nil && time.Now().Before(o.failedUntil) {
		err := o.failed
		o.mu.Unlock()
		return "", err
	}
	f := o.fetching
	if f == nil {
		f = &fetch{done: make(chan struct{})}
		o.fetching = f
		go o.fetch(f)
	}
	o.mu.Unlock()
	select {
	case <-f.done:
		return f.token, f.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// fetch is a token request in flight; token and err are set before done
// is closed.
type fetch struct {
	done  chan struct{}
	token string
	err   error
}

func (o *OIDC) fetch(f *fetch) {
	token, err := o.retrieve()
	o.mu.Lock()
	if err == nil {
		o.token, f.token = token, token.AccessToken
		o.failed, o.failBackoff = nil, 0
	} else {
		o.failBackoff = grow(o.failBackoff)
		o.failed, o.failedUntil = err, time.Now().Add(o.failBackoff)
	}
	f.err = err
	o.fetching = nil
	o.mu.Unlock()
	close(f.done)
}

// retrieve asks the identity provider for a token. It runs for no single
// request, so it has its own deadline in case TokenClient has none.
func (o *OIDC) retrieve() (*oauth2.Token, error) {
	// The secret goes in the header only (client_secret_basic, which every
	// server supports), never on to where a redirect points: oauth2 would
	// otherwise send it again in the body after a failure, and Go keeps the
	// header on a redirect to another port of the same host. The same holds
	// for an assertion, which goes in the body.
	client := *o.TokenClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	config := clientcredentials.Config{ClientID: o.ClientID, TokenURL: o.TokenURL, Scopes: o.Scopes,
		AuthStyle: oauth2.AuthStyleInHeader, EndpointParams: url.Values{}}
	switch {
	case o.Secret != nil:
		secret, err := o.Secret()
		if err != nil {
			return nil, fmt.Errorf("aas.auth.oidc.clientSecret: %w", err)
		}
		config.ClientSecret = secret
	case o.Key == nil:
		config.AuthStyle = oauth2.AuthStyleInParams // client_id, and the certificate
	default:
		key, err := o.Key()
		if err != nil {
			return nil, fmt.Errorf("aas.auth.oidc.clientKey: %w", err)
		}
		audience := o.AssertionAudience
		if audience == "" {
			audience = o.TokenURL
		}
		assertion, err := clientAssertion([]byte(key), o.KeyID, o.ClientID, audience, time.Now())
		if err != nil {
			return nil, fmt.Errorf("aas.auth.oidc.clientKey: %w", err)
		}
		config.AuthStyle = oauth2.AuthStyleInParams // client_id, and no secret
		config.EndpointParams.Set("client_assertion_type", assertionType)
		config.EndpointParams.Set("client_assertion", assertion)
	}
	if o.Audience != "" {
		config.EndpointParams.Set("audience", o.Audience)
	}
	if o.Resource != "" {
		config.EndpointParams.Set("resource", o.Resource)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	token, err := config.Token(context.WithValue(ctx, oauth2.HTTPClient, &client))
	if err != nil {
		return nil, fmt.Errorf("getting a token from %s: %w", o.TokenURL, err)
	}
	return token, nil
}

// invalidate drops the token after a 401 and tells whether to send the
// request again. If another request has replaced the token already, the
// request goes again with that one, so that many requests refused at once
// fetch one new token, not one each. If the server refuses new tokens too,
// such as with a wrong audience, it gets the refusal until refetchAt.
func (o *OIDC) invalidate(refused string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.token == nil || o.token.AccessToken != refused {
		return true
	}
	if time.Now().Before(o.refetchAt) {
		return false
	}
	o.token = nil
	o.refuseBackoff = grow(o.refuseBackoff)
	o.refetchAt = time.Now().Add(o.refuseBackoff)
	return true
}
