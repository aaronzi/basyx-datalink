// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aasclient

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// verifyAssertion checks the signature and claims of a client assertion
// as an identity provider does, and gives the claims.
func verifyAssertion(t *testing.T, assertion string, public crypto.PublicKey) map[string]any {
	t.Helper()
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWS: %q", assertion)
	}
	var header map[string]string
	var claims map[string]any
	for i, v := range []any{&header, &claims} {
		b, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil || json.Unmarshal(b, v) != nil {
			t.Fatalf("part %d: %v", i, err)
		}
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	switch k := public.(type) {
	case *rsa.PublicKey:
		if header["alg"] != "RS256" || rsa.VerifyPKCS1v15(k, crypto.SHA256, digest[:], signature) != nil {
			t.Fatalf("RS256 signature does not verify: %v", header)
		}
	case *ecdsa.PublicKey:
		r, s := new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])
		if header["alg"] != "ES256" || len(signature) != 64 || !ecdsa.Verify(k, digest[:], r, s) {
			t.Fatalf("ES256 signature does not verify: %v", header)
		}
	}
	if header["kid"] != "key-1" {
		t.Fatalf("kid %q", header["kid"])
	}
	return claims
}

// TestOIDCClientKey: with a key instead of a secret, the token request
// carries a signed assertion for the token endpoint and no secret.
func TestOIDCClientKey(t *testing.T) {
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pkcs8 := func(k any) string {
		b, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b}))
	}
	ecDER, _ := x509.MarshalECPrivateKey(ecKey)
	for name, key := range map[string]struct {
		pem    string
		public crypto.PublicKey
	}{
		"RSA in PKCS #8":   {pkcs8(rsaKey), &rsaKey.PublicKey},
		"RSA in PKCS #1":   {string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})), &rsaKey.PublicKey},
		"P-256 in PKCS #8": {pkcs8(ecKey), &ecKey.PublicKey},
		"P-256 in SEC 1":   {string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})), &ecKey.PublicKey},
	} {
		t.Run(name, func(t *testing.T) {
			var tokens *httptest.Server
			tokens = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, _, ok := r.BasicAuth(); ok || r.FormValue("client_secret") != "" || r.FormValue("client_id") != "datalink" ||
					r.FormValue("client_assertion_type") != assertionType {
					t.Errorf("token request: %v", r.Form)
				}
				claims := verifyAssertion(t, r.FormValue("client_assertion"), key.public)
				now := float64(time.Now().Unix())
				if claims["iss"] != "datalink" || claims["sub"] != "datalink" || claims["aud"] != tokens.URL ||
					claims["jti"] == "" || claims["exp"].(float64) <= now || claims["exp"].(float64) > now+120 {
					t.Errorf("claims %v", claims)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
			}))
			defer tokens.Close()
			aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			defer aas.Close()
			c := oidcClient(tokens, secrets.Origin(aas.URL))
			o := c.Transport.(*OIDC)
			o.Secret, o.Key, o.KeyID = nil, func() (string, error) { return key.pem, nil }, "key-1"
			resp, err := c.Get(aas.URL)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
		})
	}
}

// TestClientKeyRefused: a key that is not PEM, or of another kind, fails
// the token request with a clear error.
func TestClientKeyRefused(t *testing.T) {
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	edDER, _ := x509.MarshalPKCS8PrivateKey(edKey)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384DER, _ := x509.MarshalPKCS8PrivateKey(p384)
	for name, key := range map[string]string{
		"not PEM": "secret",
		"Ed25519": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: edDER})),
		"P-384":   string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p384DER})),
	} {
		if _, err := clientAssertion([]byte(key), "", "datalink", "https://idp/token", time.Now()); err == nil || !strings.Contains(err.Error(), "client key") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestOIDCAssertionAudience: the assertion is for the configured audience,
// such as Keycloak's issuer, instead of the token endpoint.
func TestOIDCAssertionAudience(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if aud := verifyAssertion(t, r.FormValue("client_assertion"), &key.PublicKey)["aud"]; aud != "https://idp.example/realms/basyx" {
			t.Errorf("aud %v", aud)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
	}))
	defer tokens.Close()
	aas := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer aas.Close()
	c := oidcClient(tokens, secrets.Origin(aas.URL))
	o := c.Transport.(*OIDC)
	o.Secret, o.KeyID, o.AssertionAudience = nil, "key-1", "https://idp.example/realms/basyx"
	o.Key = func() (string, error) {
		return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
	}
	resp, err := c.Get(aas.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}
