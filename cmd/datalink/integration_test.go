// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/eclipse-basyx/basyx-datalink/internal/config"
)

// The integration tests run DataLink against BaSyx Go with its event feed,
// in containers: go test -tags integration ./cmd/datalink/

const (
	aimcID      = "urn:studio:test:sm:asset-interfaces:aimc"
	operational = "urn:studio:test:sm:asset-interfaces:operational-data"
	aidID       = "urn:studio:test:sm:asset-interfaces:aid"
)

// basyx starts PostgreSQL, the schema migrations and the BaSyx Go AAS
// environment with the PM-200 demo and the event feed, and gives its URL.
// With registries, the environment registers its shells and submodels in
// its registries, and the URL is a proxy to it whose address the endpoints
// of the descriptors have: Docker picks the port on the host only at the
// start. With mqtt, it also publishes its events to a Mosquitto, whose
// address is in the result. With an identity provider, BaSyx Go accepts
// only its tokens, with ABAC rules that let DataLink's client do
// everything, and the result has the aas.auth section for DataLink.
func basyx(t *testing.T, registries, mqtt bool, provider idp) stack {
	t.Helper()
	ctx := context.Background()
	nw, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nw.Remove(context.Background()) })
	env := map[string]string{
		"POSTGRES_HOST": "postgres", "POSTGRES_PORT": "5432", "POSTGRES_USER": "basyx",
		"POSTGRES_PASSWORD": "basyx", "POSTGRES_DBNAME": "basyx", "SERVER_PORT": "5004",
	}
	start := func(image string, aliases []string, opts ...testcontainers.ContainerCustomizer) *testcontainers.DockerContainer {
		c, err := testcontainers.Run(ctx, image, append(opts, network.WithNetwork(aliases, nw))...)
		testcontainers.CleanupContainer(t, c)
		if err != nil {
			t.Fatalf("%s: %v", image, err)
		}
		return c
	}
	start("postgres:18", []string{"postgres"},
		testcontainers.WithEnv(map[string]string{"POSTGRES_USER": "basyx", "POSTGRES_PASSWORD": "basyx", "POSTGRES_DB": "basyx"}),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(time.Minute)))
	start("eclipsebasyx/basyxconfigurationservice-go:1.1.6", nil,
		testcontainers.WithEnv(env),
		testcontainers.WithWaitStrategy(wait.ForExit().WithExitTimeout(2*time.Minute)))
	server := map[string]string{
		"ABAC_ENABLED":                                "false",
		"GENERAL_AAS_PRECONFIG_PATHS":                 "/app/preconfiguration",
		"BASYX_EVENTING_FEED_ENABLED":                 "true",
		"BASYX_EVENTING_FEED_PUBLISH_INTERVAL_MILLIS": "100",
	}
	for k, v := range env {
		server[k] = v
	}
	var files []testcontainers.ContainerFile
	st := stack{tokens: &atomic.Int32{}, refuse: &atomic.Int32{}, rejected: &atomic.Int32{}}
	if provider != noProvider {
		dir := t.TempDir()
		write := func(name string, v any) string {
			b, ok := v.([]byte)
			if !ok {
				var err error
				if b, err = json.Marshal(v); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, b, 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		}
		var endpoint, issuer, tokenPath string
		var formula map[string]any
		switch provider {
		case keycloak, keycloakKey:
			client := map[string]any{"clientAuthenticatorType": "client-secret", "secret": "datalink-secret"}
			st.auth = "clientSecret: { env: DATALINK_SECRET }"
			t.Setenv("DATALINK_SECRET", "datalink-secret")
			if provider == keycloakKey {
				key, err := rsa.GenerateKey(rand.Reader, 2048)
				if err != nil {
					t.Fatal(err)
				}
				der, _ := x509.MarshalPKCS8PrivateKey(key)
				pemPath := write("datalink.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
				jwks, _ := json.Marshal(map[string]any{"keys": []map[string]string{{
					"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "datalink-1",
					"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
					"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
				}}})
				client = map[string]any{"clientAuthenticatorType": "client-jwt", "attributes": map[string]string{
					"use.jwks.string": "true", "jwks.string": string(jwks), "token.endpoint.auth.signing.alg": "RS256",
				}}
				// Keycloak 26 wants its issuer as the audience of the
				// assertion.
				st.auth = fmt.Sprintf("clientKey: { file: %s }, keyId: datalink-1, assertionAudience: \"http://keycloak:8080/realms/basyx\"", pemPath)
			}
			// The issuer is the same for DataLink on the host and BaSyx Go
			// in the network, which checks it and fetches the keys from it.
			// The token endpoint answers on whatever address it is called,
			// which is the audience of a client assertion.
			kc := start("keycloak/keycloak:26.8.1", []string{"keycloak"},
				testcontainers.WithCmd("start-dev", "--import-realm", "--hostname=http://keycloak:8080", "--hostname-backchannel-dynamic=true"),
				testcontainers.WithFiles(testcontainers.ContainerFile{
					HostFilePath: write("realm.json", keycloakRealm(client)), ContainerFilePath: "/opt/keycloak/data/import/basyx.json", FileMode: 0o644,
				}),
				testcontainers.WithExposedPorts("8080/tcp"),
				testcontainers.WithWaitStrategy(wait.ForHTTP("/realms/basyx").WithPort("8080/tcp").WithStartupTimeout(3*time.Minute)))
			var err error
			if endpoint, err = kc.PortEndpoint(ctx, "8080/tcp", "http"); err != nil {
				t.Fatal(err)
			}
			issuer, tokenPath = "http://keycloak:8080/realms/basyx", "/realms/basyx/protocol/openid-connect/token"
			formula = map[string]any{"$contains": []any{
				map[string]any{"$attribute": map[string]any{"CLAIMPATH": "/realm_access/roles"}}, map[string]any{"$strVal": "datalink"},
			}}
		case hydra:
			h := start("oryd/hydra:v26.2.0", []string{"hydra"},
				testcontainers.WithCmd("serve", "all", "--dev"),
				testcontainers.WithEnv(map[string]string{
					"DSN": "memory", "URLS_SELF_ISSUER": "http://hydra:4444", "STRATEGIES_ACCESS_TOKEN": "jwt",
					"SECRETS_SYSTEM": "datalink-integration-test-system-secret", "TTL_ACCESS_TOKEN": "15s",
				}),
				testcontainers.WithExposedPorts("4444/tcp", "4445/tcp"),
				testcontainers.WithWaitStrategy(wait.ForHTTP("/health/ready").WithPort("4444/tcp").WithStartupTimeout(time.Minute)))
			var err error
			if endpoint, err = h.PortEndpoint(ctx, "4444/tcp", "http"); err != nil {
				t.Fatal(err)
			}
			admin, err := h.PortEndpoint(ctx, "4445/tcp", "http")
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(map[string]any{
				"client_id": "datalink", "client_secret": "datalink-secret", "grant_types": []string{"client_credentials"},
				"token_endpoint_auth_method": "client_secret_basic", "audience": []string{"basyx-api"},
			})
			resp, err := http.Post(admin+"/admin/clients", "application/json", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("creating the Hydra client: %s", resp.Status)
			}
			t.Setenv("DATALINK_SECRET", "datalink-secret")
			// Hydra puts the requested audience in the token.
			st.auth = "clientSecret: { env: DATALINK_SECRET }, audience: basyx-api"
			issuer, tokenPath = "http://hydra:4444", "/oauth2/token"
			formula = map[string]any{"$eq": []any{
				map[string]any{"$attribute": map[string]any{"CLAIM": "sub"}}, map[string]any{"$strVal": "datalink"},
			}}
		}
		// DataLink gets its tokens through a proxy that counts them.
		target, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		forward := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host
		}}
		tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == tokenPath {
				st.tokens.Add(1)
			}
			forward.ServeHTTP(w, r)
		}))
		t.Cleanup(tokens.Close)
		st.auth = fmt.Sprintf("  auth:\n    oidc: { tokenUrl: %s%s, clientId: datalink, %s }\n", tokens.URL, tokenPath, st.auth)
		files = append(files,
			testcontainers.ContainerFile{HostFilePath: write("trustlist.json", []map[string]any{
				{"issuer": issuer, "audience": "basyx-api"},
			}), ContainerFilePath: "/app/security/trustlist.json", FileMode: 0o644},
			testcontainers.ContainerFile{HostFilePath: write("access-rules.json", accessRules(formula)),
				ContainerFilePath: "/app/security/access-rules.json", FileMode: 0o644})
		server["ABAC_ENABLED"] = "true"
		server["OIDC_TRUSTLISTPATH"] = "/app/security/trustlist.json"
		server["ABAC_MODELPATH"] = "/app/security/access-rules.json"
	}
	if mqtt {
		m := start("eclipse-mosquitto:2", []string{"mosquitto"},
			testcontainers.WithFiles(testcontainers.ContainerFile{
				HostFilePath: "../../examples/pm-200/mosquitto.conf", ContainerFilePath: "/mosquitto/config/mosquitto.conf", FileMode: 0o644,
			}),
			testcontainers.WithExposedPorts("1883/tcp"),
			testcontainers.WithWaitStrategy(wait.ForListeningPort("1883/tcp")))
		endpoint, err := m.PortEndpoint(ctx, "1883/tcp", "mqtt")
		if err != nil {
			t.Fatal(err)
		}
		st.broker = endpoint
		server["BASYX_EVENTING_ENABLED"] = "true"
		server["BASYX_EVENTING_OUTBOX_ENABLED"] = "true"
		server["BASYX_EVENTING_SINKS"] = "mqtt"
		server["BASYX_EVENTING_MQTT_BROKER"] = "mqtt://mosquitto:1883"
		server["BASYX_EVENTING_MQTT_CLIENT_ID"] = "basyx"
		server["BASYX_EVENTING_MQTT_SINK_ID"] = "mqtt"
	}
	var target atomic.Pointer[url.URL]
	var proxy *httptest.Server
	if registries {
		forward := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target.Load())
			r.Out.Host = r.In.Host // so that BaSyx Go's links stay on the proxy
		}, ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode == http.StatusUnauthorized {
				st.rejected.Add(1)
			}
			return nil
		}}
		// It refuses as many writes as refuse says, and from then on every
		// request with their tokens, as a gateway would after revoking them.
		var mu sync.Mutex
		revoked := map[string]bool{}
		proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			mu.Lock()
			if auth != "" && r.Method == http.MethodPatch && st.refuse.Add(-1) >= 0 {
				revoked[auth] = true
			}
			refused := revoked[auth]
			mu.Unlock()
			if refused {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			forward.ServeHTTP(w, r)
		}))
		t.Cleanup(proxy.Close)
		server["GENERAL_AASREGISTRYINTEGRATION"] = "true"
		server["GENERAL_SUBMODELREGISTRYINTEGRATION"] = "true"
		server["GENERAL_EXTERNALURL"] = proxy.URL
	}
	c := start("eclipsebasyx/aasenvironment-go:1.1.6", nil,
		testcontainers.WithCmd("/app/aasenvironmentservice"),
		testcontainers.WithEnv(server),
		testcontainers.WithFiles(append(files, testcontainers.ContainerFile{
			HostFilePath: "../../testdata/pm-200.json", ContainerFilePath: "/app/preconfiguration/pm-200.json", FileMode: 0o644,
		})...),
		testcontainers.WithExposedPorts("5004/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/description").WithPort("5004/tcp").WithStartupTimeout(2*time.Minute)))
	endpoint, err := c.PortEndpoint(ctx, "5004/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	if proxy == nil {
		st.url = endpoint
		return st
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	target.Store(u)
	st.url = proxy.URL
	return st
}

// idp is an identity provider of BaSyx Go's examples, which BaSyx Go
// trusts in a test: Keycloak with a client secret or a client key, or Ory
// Hydra. Their tokens expire after 15 seconds, so that DataLink replaces
// them within a test.
type idp string

const (
	noProvider  idp = ""
	keycloak    idp = "Keycloak"
	keycloakKey idp = "Keycloak with a client key"
	hydra       idp = "Ory Hydra"
)

// stack is what basyx started.
type stack struct {
	url, broker string
	auth        string        // the aas.auth section of DataLink's configuration
	tokens      *atomic.Int32 // token requests
	refuse      *atomic.Int32 // writes the proxy still refuses with 401
	rejected    *atomic.Int32 // 401s from BaSyx Go itself
}

// keycloakRealm has the confidential client datalink, authenticated as
// client says, whose service account has the realm role datalink, and
// whose tokens have the audience basyx-api that the trustlist asks for.
func keycloakRealm(client map[string]any) map[string]any {
	c := map[string]any{
		"clientId": "datalink", "publicClient": false, "serviceAccountsEnabled": true,
		"standardFlowEnabled": false, "directAccessGrantsEnabled": false,
		"protocolMappers": []map[string]any{{
			"name": "audience", "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper",
			"config": map[string]string{"included.custom.audience": "basyx-api", "access.token.claim": "true"},
		}},
	}
	for k, v := range client {
		c[k] = v
	}
	return map[string]any{
		"realm": "basyx", "enabled": true, "accessTokenLifespan": 15,
		"roles":   map[string]any{"realm": []map[string]any{{"name": "datalink"}}},
		"clients": []map[string]any{c},
		"users": []map[string]any{{
			"username": "service-account-datalink", "enabled": true, "serviceAccountClientId": "datalink",
			"realmRoles": []string{"datalink"},
		}},
	}
}

// accessRules let a caller for whom formula holds do everything; anyone
// may read only the description, which the start waits for.
func accessRules(formula map[string]any) map[string]any {
	return map[string]any{"AllAccessPermissionRules": map[string]any{
		"DEFATTRIBUTES": []map[string]any{
			{"name": "anonymous", "attributes": []map[string]any{{"GLOBAL": "ANONYMOUS"}}},
			{"name": "claims", "attributes": []map[string]any{{"CLAIM": "sub"}}},
		},
		"DEFACLS": []map[string]any{
			{"name": "read", "acl": map[string]any{"USEATTRIBUTES": "anonymous", "RIGHTS": []string{"READ"}, "ACCESS": "ALLOW"}},
			{"name": "all", "acl": map[string]any{"USEATTRIBUTES": "claims", "RIGHTS": []string{"CREATE", "READ", "UPDATE", "DELETE"}, "ACCESS": "ALLOW"}},
		},
		"DEFFORMULAS": []map[string]any{
			{"name": "always", "formula": map[string]any{"$boolean": true}},
			{"name": "datalink", "formula": formula},
		},
		"rules": []map[string]any{
			{"USEACL": "read", "OBJECTS": []map[string]any{{"ROUTE": "/description"}}, "USEFORMULA": "always"},
			{"USEACL": "all", "OBJECTS": []map[string]any{{"ROUTE": "*"}}, "USEFORMULA": "datalink"},
		},
	}}
}

// logs collects DataLink's JSON log records.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// count gives how many records have the message, and the plan if not empty.
func (l *logs) count(msg, plan string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range strings.Split(l.buf.String(), "\n") {
		var r struct{ Msg, Plan string }
		if json.Unmarshal([]byte(line), &r) == nil && r.Msg == msg && (plan == "" || r.Plan == plan) {
			n++
		}
	}
	return n
}

func (l *logs) waitFor(t *testing.T, msg, plan string, n int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for l.count(msg, plan) < n {
		if time.Now().After(deadline) {
			l.mu.Lock()
			defer l.mu.Unlock()
			t.Fatalf("no %q for %q after 20s; log:\n%s", msg, plan, l.buf.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// settle waits until no record with the message came for 2s, longer than
// a feed poll and the debounce together.
func (l *logs) settle(t *testing.T, msg string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for n := l.count(msg, ""); ; {
		time.Sleep(2 * time.Second)
		m := l.count(msg, "")
		if m == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q still logged after 20s", msg)
		}
		n = m
	}
}

// startDataLink runs DataLink with the configuration until the test ends.
func startDataLink(t *testing.T, config string) *logs {
	t.Helper()
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	out := &logs{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, path, slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("DataLink stopped: %v", err)
		}
	})
	return out
}

// TestRegistries: DataLink finds the AIMCs through BaSyx Go's registries,
// reads them at the endpoints of their descriptors, writes sinks there, and
// follows the feed.
func TestRegistries(t *testing.T) { registries(t, noProvider) }

// TestAuthenticated: the same against a BaSyx Go that accepts only tokens
// of an identity provider, as most installations do, with each provider of
// BaSyx Go's examples that runs in a container. DataLink replaces expiring
// tokens, and gets a new one when a write is refused with 401.
func TestAuthenticated(t *testing.T) {
	for _, provider := range []idp{keycloak, keycloakKey, hydra} {
		t.Run(string(provider), func(t *testing.T) { registries(t, provider) })
	}
}

func registries(t *testing.T, provider idp) {
	st := basyx(t, true, false, provider)
	url := st.url
	aasClient := http.DefaultClient
	if provider != noProvider {
		// The test calls BaSyx Go with DataLink's identity.
		path := filepath.Join(t.TempDir(), "identity.yaml")
		if err := os.WriteFile(path, []byte("aas:\n  submodelRepository: "+url+"\n"+st.auth), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		aasClient = aasHTTPClient(cfg)
		// Without a token, BaSyx Go refuses.
		resp, err := http.Get(submodelURL(url, aidID))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			t.Fatalf("without a token: %s", resp.Status)
		}
	}
	// The PM-200's voltages, at a device in the test that the AID points to.
	var voltage atomic.Int32
	voltage.Store(230)
	device := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, voltage.Load())
	}))
	t.Cleanup(device.Close)
	ctx := context.Background()
	server := client.Server{HTTPClient: aasClient, BaseURL: url}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		// BaSyx Go imports the demo after it answers.
		if _, err := submodelrepository.GetSubmodelByID(ctx, server, aidID, nil); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	aid := getJSON(t, aasClient, url, aidID)
	b, err := json.Marshal(aid)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(b), "http://pm-200.local:8080/api/", device.URL+"/api/")), &aid); err != nil {
		t.Fatal(err)
	}
	putJSON(t, aasClient, url, aidID, aid)

	t.Setenv("PM200_USER", "user")
	t.Setenv("PM200_PASSWORD", "password")
	out := startDataLink(t, fmt.Sprintf(`aas:
  aasRegistry: %[1]s
  submodelRegistry: %[1]s
%[4]sallowlist:
  - 127.0.0.1
credentials:
  - aid: %[2]s
    interface: InterfaceHTTP
    scheme: basic_sc
    origin: %[3]s
    username: { env: PM200_USER }
    password: { env: PM200_PASSWORD }
events:
  source: feed
  feed:
    url: %[1]s
    interval: 200ms
  resync: 10m
`, url, aidID, device.URL, st.auth))
	plan0, plan1 := aimcID+"#0", aimcID+"#1"
	out.waitFor(t, "plan started", plan0, 1)
	out.waitFor(t, "plan started", plan1, 1)
	if n := out.count("plan is invalid and does not run", aimcID+"#0") + out.count("plan is invalid and does not run", aimcID+"#1"); n != 0 {
		t.Errorf("%d invalid plans", n)
	}

	// The voltage mapping writes the average to the sink at its endpoint.
	average := func(want string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, err := submodelrepository.GetSubmodelElementByPathValueOnly(ctx, server, operational, "Voltage.Average", nil)
			if err == nil && fmt.Sprint(v) == want {
				return
			}
			if time.Now().After(deadline) {
				out.mu.Lock()
				log := out.buf.String()
				out.mu.Unlock()
				t.Fatalf("Voltage.Average is %v (%v), want %s; log:\n%s", v, err, want, log)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	average("230")

	if provider != noProvider {
		// The tokens expire after 15 seconds, so DataLink replaces them
		// while it runs, before BaSyx Go would refuse them.
		n := st.tokens.Load()
		for deadline := time.Now().Add(time.Minute); st.tokens.Load() < n+2; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d token requests in a minute", st.tokens.Load()-n)
			}
		}
		// A write refused with 401 is sent again with a new token, so the
		// writer never sees the refusal; the old token stays refused.
		n = st.tokens.Load()
		st.refuse.Store(1)
		voltage.Store(231)
		average("231")
		if st.refuse.Load() > 0 {
			t.Fatal("no write was refused")
		}
		if st.tokens.Load() == n {
			t.Error("no new token after the refusal")
		}
		if failed := out.count("writing a value failed; retrying", "") + out.count("the AAS server refused a value", ""); failed != 0 {
			t.Errorf("%d failed writes", failed)
		}
		if n := st.rejected.Load(); n != 0 {
			t.Errorf("BaSyx Go refused %d expired or invalid tokens", n)
		}
	}

	if err := submodelrepository.DeleteSubmodelByID(ctx, server, aimcID); err != nil {
		t.Fatal(err)
	}
	out.waitFor(t, "plan stopped", plan0, 1)
	out.waitFor(t, "plan stopped", plan1, 1)
}

// TestMQTTEvents: DataLink follows BaSyx Go's events over MQTT.
func TestMQTTEvents(t *testing.T) {
	st := basyx(t, false, true, noProvider)
	url, broker := st.url, st.broker
	out := startDataLink(t, fmt.Sprintf("aas:\n  submodelRepository: %s\nevents:\n  source: mqtt\n  mqtt:\n    broker: %s\n  resync: 10m\n", url, broker))
	plan0, plan1 := aimcID+"#0", aimcID+"#1"
	out.waitFor(t, "plan started", plan0, 1)
	out.waitFor(t, "plan started", plan1, 1)
	out.waitFor(t, "following the events", "", 1)
	// Only the MQTT event logs the recompile, also if the full discovery
	// of the subscription stops the plans first.
	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}
	if err := submodelrepository.DeleteSubmodelByID(context.Background(), server, aimcID); err != nil {
		t.Fatal(err)
	}
	out.waitFor(t, "plan stopped", plan0, 1)
	out.waitFor(t, "plan stopped", plan1, 1)
	if n := out.count("recompiled an AIMC after an event", ""); n == 0 {
		t.Error("the plans stopped without an event")
	}
}

func TestEventsReconfigure(t *testing.T) {
	url := basyx(t, false, false, noProvider).url
	out := startDataLink(t, fmt.Sprintf("aas:\n  submodelRepository: %s\nevents:\n  source: feed\n  feed:\n    interval: 200ms\n  resync: 10m\n", url))
	ctx := context.Background()

	plan0, plan1 := aimcID+"#0", aimcID+"#1"
	out.waitFor(t, "plan started", plan0, 1)
	out.waitFor(t, "plan started", plan1, 1)
	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}

	// The feed starts a minute back, so the events of BaSyx Go's import of
	// the demo recompile its AIMCs, without restarting a plan.
	out.waitFor(t, "recompiled an AIMC after an event", "", 1)
	out.settle(t, "recompiled an AIMC after an event")
	if n := out.count("plan stopped", ""); n != 0 {
		t.Fatalf("%d plans stopped after the start", n)
	}

	t.Run("writes to sinks change nothing", func(t *testing.T) {
		recompiles := out.count("recompiled an AIMC after an event", "")
		for i := range 3 {
			value := fmt.Sprint(1000 + i)
			total := types.NewProperty(types.DataTypeDefXSDDouble)
			idShort := "Total"
			total.SetIDShort(&idShort)
			total.SetValue(&value)
			if err := submodelrepository.PatchSubmodelElementByPathValueOnly(ctx, server, operational, "Power.Total", total); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(3 * time.Second) // several feed polls and debounces
		if n := out.count("plan stopped", ""); n != 0 {
			t.Errorf("%d plans stopped", n)
		}
		if n := out.count("recompiled an AIMC after an event", "") - recompiles; n != 0 {
			t.Errorf("%d recompiles", n)
		}
	})

	t.Run("a changed mapping restarts only its plan", func(t *testing.T) {
		sm := getJSON(t, http.DefaultClient, url, aimcID)
		mapping := sm["submodelElements"].([]any)[0].(map[string]any)["value"].([]any)[1].(map[string]any)
		for _, c := range mapping["value"].([]any) {
			if c := c.(map[string]any); c["idShort"] == "Transformation" {
				lua, _ := base64.StdEncoding.DecodeString(c["value"].(string))
				c["value"] = base64.StdEncoding.EncodeToString(append(lua, "\n-- changed\n"...))
			}
		}
		putJSON(t, http.DefaultClient, url, aimcID, sm)
		out.waitFor(t, "plan stopped", plan1, 1)
		out.waitFor(t, "plan started", plan1, 2)
		if n := out.count("plan stopped", plan0); n != 0 {
			t.Errorf("the unchanged plan stopped %d times", n)
		}
	})

	t.Run("a deleted AIMC stops its plans", func(t *testing.T) {
		if err := submodelrepository.DeleteSubmodelByID(ctx, server, aimcID); err != nil {
			t.Fatal(err)
		}
		out.waitFor(t, "plan stopped", plan0, 1)
		out.waitFor(t, "plan stopped", plan1, 2)
	})
}

func submodelURL(base, id string) string {
	return base + "/submodels/" + base64.RawURLEncoding.EncodeToString([]byte(id))
}

func getJSON(t *testing.T, c *http.Client, base, id string) map[string]any {
	t.Helper()
	resp, err := c.Get(submodelURL(base, id) + "?extent=withBlobValue")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var sm map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&sm); err != nil {
		t.Fatal(err)
	}
	return sm
}

func putJSON(t *testing.T, c *http.Client, base, id string, sm map[string]any) {
	t.Helper()
	b, _ := json.Marshal(sm)
	req, _ := http.NewRequest(http.MethodPut, submodelURL(base, id), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("PUT %s: %s %s", id, resp.Status, body)
	}
}
