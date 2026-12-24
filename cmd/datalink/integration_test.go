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
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/moby/moby/api/types/container"
	dockernet "github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"golang.org/x/oauth2/clientcredentials"
	"google.golang.org/protobuf/proto"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// The integration tests run DataLink against BaSyx Go with its event feed,
// in containers: go test -timeout 15m -tags integration ./cmd/datalink/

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
// start. With a broker (mqtt, amqp or kafka), it also publishes its events
// to a Mosquitto, a RabbitMQ or a Kafka, and the result has the events
// section for DataLink. With an identity provider, BaSyx Go accepts
// only its tokens, with ABAC rules that let DataLink's client do
// everything, and the result has the aas.auth section for DataLink.
func basyx(t *testing.T, registries bool, broker string, provider idp) stack {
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
	start("eclipsebasyx/basyxconfigurationservice-go:latest", nil,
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
	st := stack{tokens: &atomic.Int32{}, refuse: &atomic.Int32{}, forbid: &atomic.Bool{}, rejected: &atomic.Int32{}}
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
	if provider != noProvider {
		var endpoint, issuer, tokenPath string
		var formula, rules map[string]any
		switch provider {
		case keycloak, keycloakKey, keycloakCert, keycloakFilters:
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
			cmd := []string{"start-dev", "--import-realm", "--hostname=http://keycloak:8080", "--hostname-backchannel-dynamic=true"}
			ports := []string{"8080/tcp"}
			var kcFiles []testcontainers.ContainerFile
			if provider == keycloakCert {
				// Keycloak also serves HTTPS, where it authenticates
				// DataLink by its client certificate, as the AAS proxy
				// does. One CA signs both servers' certificates.
				var cert, key string
				st.ca, cert, key = testCertificates(t, t.TempDir(), "keycloak")
				st.clientCA, st.clientCert, st.clientKey = testCertificates(t, t.TempDir())
				client = map[string]any{"clientAuthenticatorType": "client-x509", "attributes": map[string]string{"x509.subjectdn": "CN=broker"}}
				cmd = append(cmd, "--https-certificate-file=/certs/cert.pem", "--https-certificate-key-file=/certs/key.pem",
					"--https-client-auth=request", "--truststore-paths=/certs/client-ca.pem")
				ports = append(ports, "8443/tcp")
				kcFiles = append(kcFiles,
					testcontainers.ContainerFile{HostFilePath: cert, ContainerFilePath: "/certs/cert.pem", FileMode: 0o644},
					testcontainers.ContainerFile{HostFilePath: key, ContainerFilePath: "/certs/key.pem", FileMode: 0o644},
					testcontainers.ContainerFile{HostFilePath: st.clientCA, ContainerFilePath: "/certs/client-ca.pem", FileMode: 0o644})
			}
			// The issuer is the same for DataLink on the host and BaSyx Go
			// in the network, which checks it and fetches the keys from it.
			// The token endpoint answers on whatever address it is called,
			// which is the audience of a client assertion.
			realm := keycloakRealm(client)
			if provider == keycloakFilters {
				rules = qualityAccessRules(realm)
			}
			kc := start("keycloak/keycloak:26.8.1", []string{"keycloak"},
				testcontainers.WithCmd(cmd...),
				testcontainers.WithFiles(append(kcFiles, testcontainers.ContainerFile{
					HostFilePath: write("realm.json", realm), ContainerFilePath: "/opt/keycloak/data/import/basyx.json", FileMode: 0o644,
				})...),
				testcontainers.WithExposedPorts(ports...),
				testcontainers.WithWaitStrategy(wait.ForHTTP("/realms/basyx").WithPort("8080/tcp").WithStartupTimeout(3*time.Minute)))
			var err error
			if endpoint, err = kc.PortEndpoint(ctx, "8080/tcp", "http"); err != nil {
				t.Fatal(err)
			}
			if provider == keycloakCert {
				if st.secureIDP, err = kc.PortEndpoint(ctx, "8443/tcp", "https"); err != nil {
					t.Fatal(err)
				}
			}
			st.idp = endpoint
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
		if provider == keycloakCert {
			// No proxy can count these token requests, since Keycloak must
			// see the certificate; the AAS proxy counts new tokens instead.
			st.auth = fmt.Sprintf("  tls: { ca: %s, certificate: %s, key: %s }\n  auth:\n    oidc: { tokenUrl: \"%s%s\", clientId: datalink }\n",
				st.ca, st.clientCert, st.clientKey, st.secureIDP, tokenPath)
		}
		if rules == nil {
			rules = accessRules(formula)
		}
		files = append(files,
			testcontainers.ContainerFile{HostFilePath: write("trustlist.json", []map[string]any{
				{"issuer": issuer, "audience": "basyx-api"},
			}), ContainerFilePath: "/app/security/trustlist.json", FileMode: 0o644},
			testcontainers.ContainerFile{HostFilePath: write("access-rules.json", rules),
				ContainerFilePath: "/app/security/access-rules.json", FileMode: 0o644})
		server["ABAC_ENABLED"] = "true"
		server["OIDC_TRUSTLISTPATH"] = "/app/security/trustlist.json"
		server["ABAC_MODELPATH"] = "/app/security/access-rules.json"
	}
	// With +tls, DataLink connects over TLS, and to Kafka with SCRAM too,
	// trusting a CA of the test. Each broker requires a client certificate,
	// for which DataLink sends the brokers' own; BaSyx Go keeps its plain
	// connection.
	broker, secure := strings.CutSuffix(broker, "+tls")
	var ca, cert, key string
	if secure {
		ca, cert, key = testCertificates(t, t.TempDir(), "mosquitto", "rabbitmq", "kafka")
	}
	// tlsFiles puts the broker's certificate, key and CA into dir.
	tlsFiles := func(dir string, more ...testcontainers.ContainerFile) testcontainers.CustomizeRequestOption {
		if secure {
			more = append(more,
				testcontainers.ContainerFile{HostFilePath: cert, ContainerFilePath: dir + "/cert.pem", FileMode: 0o644},
				testcontainers.ContainerFile{HostFilePath: key, ContainerFilePath: dir + "/key.pem", FileMode: 0o644},
				testcontainers.ContainerFile{HostFilePath: ca, ContainerFilePath: dir + "/ca.pem", FileMode: 0o644})
		}
		return testcontainers.WithFiles(more...)
	}
	if broker != "" {
		server["BASYX_EVENTING_ENABLED"] = "true"
		server["BASYX_EVENTING_OUTBOX_ENABLED"] = "true"
		server["BASYX_EVENTING_SINKS"] = broker
	}
	switch broker {
	case "mqtt":
		conf, port, scheme := "listener 1883\nallow_anonymous true\n", "1883/tcp", "mqtt"
		if secure {
			conf += "listener 8883\ncertfile /mosquitto/config/cert.pem\nkeyfile /mosquitto/config/key.pem\n" +
				"cafile /mosquitto/config/ca.pem\nrequire_certificate true\n"
			port, scheme = "8883/tcp", "mqtts"
		}
		m := start("eclipse-mosquitto:2", []string{"mosquitto"},
			tlsFiles("/mosquitto/config",
				testcontainers.ContainerFile{HostFilePath: write("mosquitto.conf", []byte(conf)), ContainerFilePath: "/mosquitto/config/mosquitto.conf", FileMode: 0o644}),
			testcontainers.WithExposedPorts(port),
			testcontainers.WithWaitStrategy(wait.ForListeningPort(port)))
		endpoint, err := m.PortEndpoint(ctx, port, scheme)
		if err != nil {
			t.Fatal(err)
		}
		st.events = fmt.Sprintf("  source: mqtt\n  mqtt:\n    broker: %s\n", endpoint)
		if secure {
			st.events += fmt.Sprintf("    ca: %s\n    certificate: %s\n    key: %s\n", ca, cert, key)
		}
		server["BASYX_EVENTING_MQTT_BROKER"] = "mqtt://mosquitto:1883"
		server["BASYX_EVENTING_MQTT_CLIENT_ID"] = "basyx"
		server["BASYX_EVENTING_MQTT_SINK_ID"] = "mqtt"
	case "amqp":
		// BaSyx Go publishes to a fanout exchange, from which DataLink's own
		// queue gets every event, as the docs ask for. Each user may only
		// do its part. Both select the virtual host basyx by the hostname,
		// which TLS must not check the certificate against.
		conf, port, scheme := "definitions.import_backend = local_filesystem\ndefinitions.local.path = /etc/rabbitmq/definitions.json\n", "5672/tcp", "amqp"
		if secure {
			conf += "listeners.ssl.default = 5671\nssl_options.certfile = /etc/rabbitmq/cert.pem\nssl_options.keyfile = /etc/rabbitmq/key.pem\n" +
				"ssl_options.cacertfile = /etc/rabbitmq/ca.pem\nssl_options.verify = verify_peer\nssl_options.fail_if_no_peer_cert = true\n"
			port, scheme = "5671/tcp", "amqps"
		}
		r := start("rabbitmq:4.2.0", []string{"rabbitmq"},
			tlsFiles("/etc/rabbitmq",
				testcontainers.ContainerFile{HostFilePath: write("rabbitmq.conf", []byte(conf)), ContainerFilePath: "/etc/rabbitmq/rabbitmq.conf", FileMode: 0o644},
				testcontainers.ContainerFile{HostFilePath: write("definitions.json", rabbitDefinitions()), ContainerFilePath: "/etc/rabbitmq/definitions.json", FileMode: 0o644}),
			testcontainers.WithExposedPorts(port),
			testcontainers.WithWaitStrategy(wait.ForLog("Server startup complete").WithStartupTimeout(2*time.Minute)))
		endpoint, err := r.PortEndpoint(ctx, port, scheme)
		if err != nil {
			t.Fatal(err)
		}
		st.events = fmt.Sprintf("  source: amqp\n  amqp:\n    broker: %s\n    address: /queues/datalink.events\n    hostName: vhost:basyx\n"+
			"    username: { file: %s }\n    password: { file: %s }\n",
			endpoint, write("amqp-user", []byte("datalink")), write("amqp-password", []byte("datalink-secret")))
		if secure {
			st.events += fmt.Sprintf("    ca: %s\n    certificate: %s\n    key: %s\n", ca, cert, key)
		}
		st.broker = r
		server["BASYX_EVENTING_AMQP_HOST_NAME"] = "vhost:basyx"
		server["BASYX_EVENTING_AMQP_BROKER"] = "amqp://rabbitmq:5672"
		server["BASYX_EVENTING_AMQP_ADDRESS"] = "/exchanges/basyx.events/events"
		server["BASYX_EVENTING_AMQP_USERNAME"] = "basyx"
		server["BASYX_EVENTING_AMQP_PASSWORD"] = "basyx-secret"
	case "kafka":
		// Kafka tells clients the address to connect to, so the port on the
		// host has to be known before it starts.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		env := map[string]string{
			"KAFKA_NODE_ID":                          "1",
			"KAFKA_PROCESS_ROLES":                    "broker,controller",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":         "1@kafka:29093",
			"KAFKA_CONTROLLER_LISTENER_NAMES":        "CONTROLLER",
			"KAFKA_LISTENERS":                        "INTERNAL://:19092,EXTERNAL://:9092,CONTROLLER://:29093",
			"KAFKA_ADVERTISED_LISTENERS":             fmt.Sprintf("INTERNAL://kafka:19092,EXTERNAL://127.0.0.1:%d", port),
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":   "INTERNAL:PLAINTEXT,EXTERNAL:PLAINTEXT,CONTROLLER:PLAINTEXT",
			"KAFKA_INTER_BROKER_LISTENER_NAME":       "INTERNAL",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR": "1",
			"KAFKA_AUTO_CREATE_TOPICS_ENABLE":        "false",
		}
		var keystore []testcontainers.ContainerFile
		if secure {
			// The image turns ___ into - and _ into . in the names.
			env["KAFKA_LISTENER_SECURITY_PROTOCOL_MAP"] = "INTERNAL:PLAINTEXT,EXTERNAL:SASL_SSL,CONTROLLER:PLAINTEXT"
			env["KAFKA_SASL_ENABLED_MECHANISMS"] = "SCRAM-SHA-512"
			env["KAFKA_LISTENER_NAME_EXTERNAL_SCRAM___SHA___512_SASL_JAAS_CONFIG"] = "org.apache.kafka.common.security.scram.ScramLoginModule required;"
			env["KAFKA_SSL_KEYSTORE_TYPE"] = "PEM"
			env["KAFKA_SSL_KEYSTORE_LOCATION"] = "/etc/kafka/datalink/keystore.pem"
			env["KAFKA_SSL_TRUSTSTORE_TYPE"] = "PEM"
			env["KAFKA_SSL_TRUSTSTORE_LOCATION"] = "/etc/kafka/datalink/truststore.pem"
			// For a SASL_SSL listener, Kafka applies ssl.client.auth only
			// with the listener's prefix (KIP-684).
			env["KAFKA_LISTENER_NAME_EXTERNAL_SSL_CLIENT_AUTH"] = "required"
			certPEM, err := os.ReadFile(cert)
			if err != nil {
				t.Fatal(err)
			}
			keyPEM, err := os.ReadFile(key)
			if err != nil {
				t.Fatal(err)
			}
			keystore = append(keystore, testcontainers.ContainerFile{HostFilePath: write("keystore.pem", slices.Concat(keyPEM, certPEM)),
				ContainerFilePath: "/etc/kafka/datalink/keystore.pem", FileMode: 0o644},
				testcontainers.ContainerFile{HostFilePath: ca, ContainerFilePath: "/etc/kafka/datalink/truststore.pem", FileMode: 0o644})
		}
		k := start("apache/kafka:4.1.1", []string{"kafka"},
			testcontainers.WithEnv(env),
			testcontainers.WithFiles(keystore...),
			testcontainers.WithExposedPorts("9092/tcp"),
			testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
				hc.PortBindings = dockernet.PortMap{dockernet.MustParsePort("9092/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: fmt.Sprint(port)}}}
			}),
			testcontainers.WithWaitStrategy(wait.ForLog("Kafka Server started").WithStartupTimeout(2*time.Minute)))
		// Three partitions, as in BaSyx Go's example: DataLink reads them all.
		code, output, err := k.Exec(ctx, []string{"/opt/kafka/bin/kafka-topics.sh", "--bootstrap-server", "kafka:19092",
			"--create", "--topic", "basyx.events", "--partitions", "3", "--replication-factor", "1"})
		if err != nil || code != 0 {
			b, _ := io.ReadAll(output)
			t.Fatalf("creating the topic: %d, %v: %s", code, err, b)
		}
		st.events = fmt.Sprintf("  source: kafka\n  kafka:\n    brokers: [\"127.0.0.1:%d\"]\n", port)
		if secure {
			code, output, err := k.Exec(ctx, []string{"/opt/kafka/bin/kafka-configs.sh", "--bootstrap-server", "kafka:19092", "--alter",
				"--add-config", "SCRAM-SHA-512=[password=datalink-secret]", "--entity-type", "users", "--entity-name", "datalink"})
			if err != nil || code != 0 {
				b, _ := io.ReadAll(output)
				t.Fatalf("adding the SCRAM user: %d, %v: %s", code, err, b)
			}
			st.events += fmt.Sprintf("    tls: true\n    ca: %s\n    certificate: %s\n    key: %s\n    sasl: SCRAM-SHA-512\n    username: { file: %s }\n    password: { file: %s }\n",
				ca, cert, key, write("kafka-user", []byte("datalink")), write("kafka-password", []byte("datalink-secret")))
		}
		st.broker = k
		server["BASYX_EVENTING_KAFKA_BROKERS"] = "kafka:19092"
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
		revoked, seen := map[string]bool{}, map[string]bool{}
		proxy = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch && st.forbid.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			auth := r.Header.Get("Authorization")
			mu.Lock()
			if provider == keycloakCert && auth != "" && !seen[auth] {
				seen[auth] = true
				st.tokens.Add(1)
			}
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
		if provider == keycloakCert {
			// mTLS, as at an ingress in front of BaSyx Go.
			pair, err := tls.LoadX509KeyPair(filepath.Join(filepath.Dir(st.ca), "cert.pem"), filepath.Join(filepath.Dir(st.ca), "key.pem"))
			if err != nil {
				t.Fatal(err)
			}
			clients, err := certificates("client CA", st.clientCA)
			if err != nil {
				t.Fatal(err)
			}
			proxy.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients}
			proxy.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshake of the test
			proxy.StartTLS()
		} else {
			proxy.Start()
		}
		t.Cleanup(proxy.Close)
		server["GENERAL_AASREGISTRYINTEGRATION"] = "true"
		server["GENERAL_SUBMODELREGISTRYINTEGRATION"] = "true"
		server["GENERAL_EXTERNALURL"] = proxy.URL
	}
	var extra []testcontainers.ContainerCustomizer
	for _, name := range aasNetworks {
		extra = append(extra, network.WithNetworkName(nil, name))
	}
	c := start("eclipsebasyx/aasenvironment-go:latest", nil, append(extra,
		testcontainers.WithCmd("/app/aasenvironmentservice"),
		testcontainers.WithEnv(server),
		testcontainers.WithFiles(append(files, testcontainers.ContainerFile{
			HostFilePath: "../../testdata/pm-200.json", ContainerFilePath: "/app/preconfiguration/pm-200.json", FileMode: 0o644,
		})...),
		testcontainers.WithExposedPorts("5004/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/description").WithPort("5004/tcp").WithStartupTimeout(2*time.Minute)))...)
	endpoint, err := c.PortEndpoint(ctx, "5004/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	st.aas = c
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
	noProvider      idp = ""
	keycloak        idp = "Keycloak"
	keycloakKey     idp = "Keycloak with a client key"
	keycloakFilters idp = "Keycloak with filtered readers"
	// keycloakCert authenticates DataLink by its client certificate, at
	// Keycloak over HTTPS and at an mTLS proxy in front of BaSyx Go.
	keycloakCert idp = "Keycloak with a client certificate"
	hydra        idp = "Ory Hydra"
)

// aasNetworks are further Docker networks for BaSyx Go's AAS environment,
// joined at its start.
var aasNetworks []string

// stack is what basyx started.
type stack struct {
	url      string
	aas      *testcontainers.DockerContainer // BaSyx Go's AAS environment
	events   string                          // the events section of DataLink's configuration, without resync
	broker   *testcontainers.DockerContainer // the AMQP or Kafka broker
	idp      string                          // Keycloak's address on the host
	auth     string                          // the aas.auth section of DataLink's configuration
	tokens   *atomic.Int32                   // token requests
	refuse   *atomic.Int32                   // writes the proxy still refuses with 401
	forbid   *atomic.Bool                    // the proxy refuses writes with 403 while set
	rejected *atomic.Int32                   // 401s from BaSyx Go itself
	// With keycloakCert: the CA of the servers, Keycloak's HTTPS address,
	// and DataLink's client certificate with its CA.
	ca, secureIDP, clientCA, clientCert, clientKey string
}

// keycloakRealm has the confidential client datalink, authenticated as
// client says, whose service account has the realm role datalink, and
// whose tokens have the audience basyx-api that the trustlist asks for.
// The client studio, with the secret studio-secret, calls DataLink's admin
// API: its tokens have the audience datalink-admin and the roles
// datalink-viewer and datalink-operator.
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
		"roles": map[string]any{"realm": []map[string]any{{"name": "datalink"}, {"name": "datalink-viewer"}, {"name": "datalink-operator"}}},
		"clients": []map[string]any{c, {
			"clientId": "studio", "publicClient": false, "serviceAccountsEnabled": true, "secret": "studio-secret",
			"standardFlowEnabled": false, "directAccessGrantsEnabled": false,
			"protocolMappers": []map[string]any{{
				"name": "audience", "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper",
				"config": map[string]string{"included.custom.audience": "datalink-admin", "access.token.claim": "true"},
			}},
		}},
		"users": []map[string]any{{
			"username": "service-account-datalink", "enabled": true, "serviceAccountClientId": "datalink",
			"realmRoles": []string{"datalink"},
		}, {
			"username": "service-account-studio", "enabled": true, "serviceAccountClientId": "studio",
			"realmRoles": []string{"datalink-viewer", "datalink-operator"},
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

// value gives the attribute of the first record with the message.
func (l *logs) value(msg, key string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.SplitSeq(l.buf.String(), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(line), &r) == nil && r["msg"] == msg {
			v, _ := r[key].(string)
			return v
		}
	}
	return ""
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
// Without an admin section, the admin API listens on a free port.
func startDataLink(t *testing.T, config string) *logs {
	t.Helper()
	if !strings.Contains(config, "\nadmin:") {
		config += "admin:\n  listen: 127.0.0.1:0\n"
	}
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
	for _, provider := range []idp{keycloak, keycloakKey, keycloakCert, hydra} {
		t.Run(string(provider), func(t *testing.T) { registries(t, provider) })
	}
}

func registries(t *testing.T, provider idp) {
	st := basyx(t, true, "", provider)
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
		if aasClient, err = aasHTTPClient(cfg, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
			t.Fatal(err)
		}
		if provider == keycloakCert {
			// Without a client certificate, the proxy refuses the handshake.
			roots, err := certificates("ca", st.ca)
			if err != nil {
				t.Fatal(err)
			}
			c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
			if resp, err := c.Get(submodelURL(url, aidID)); err == nil {
				_ = resp.Body.Close()
				t.Fatalf("without a client certificate: %s", resp.Status)
			}
		} else {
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
	waitForDemo(t, server)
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
	t.Setenv("ADMIN_TOKEN", "registries-admin-token")
	// Traces only in the first run: the tracers follow only the first
	// provider of the process.
	collector, traces := otlpCollector(t), ""
	if provider == noProvider {
		t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "100") // ms
		traces = "traces:\n  endpoint: " + collector.url + "\n"
	}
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
admin:
  listen: 127.0.0.1:0
  token: { env: ADMIN_TOKEN }
metrics:
  listen: 127.0.0.1:0
%[5]s`, url, aidID, device.URL, st.auth, traces))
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
	dryRun(t, "http://"+out.value("admin API listening", "address"), "registries-admin-token")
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

	mappings := func() []runtime.Status {
		req, _ := http.NewRequest(http.MethodGet, "http://"+out.value("admin API listening", "address")+"/mappings", nil)
		req.Header.Set("Authorization", "Bearer registries-admin-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var list struct{ Mappings []runtime.Status }
		if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
			t.Fatal(err)
		}
		return list.Mappings
	}
	// A write the AAS refuses shows in the plan's status, at its sink,
	// until a write succeeds again.
	failing := func() string {
		for _, m := range mappings() {
			if m.State == "failing" && m.Sink != "" && strings.Contains(m.Error, "403") {
				return m.Sink
			}
		}
		return ""
	}
	st.forbid.Store(true)
	voltage.Store(232)
	for deadline := time.Now().Add(30 * time.Second); failing() == ""; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no plan is failing at a sink while the AAS refuses writes")
		}
	}
	st.forbid.Store(false)
	voltage.Store(233)
	average("233")
	// The writer records a write once BaSyx Go answered, a moment after
	// BaSyx Go stored it, so the status may lag the value just read.
	// shows gives what is wrong with the status, or "" once it shows the
	// voltage the device sent and the average that BaSyx Go took.
	shows := func() string {
		if sink := failing(); sink != "" {
			return "still failing at " + sink + " after a write"
		}
		for _, m := range mappings() {
			sink, ok := m.SinkValues["voltage_average"]
			if !ok {
				continue
			}
			if source := m.SourceValues["voltage_l1"]; fmt.Sprint(source.Value) != "233" || source.At.IsZero() {
				return fmt.Sprintf("source value %+v", source)
			}
			if sink.Value != "233" || sink.At.IsZero() {
				return fmt.Sprintf("sink value %+v", sink)
			}
			return ""
		}
		return "no plan shows the value written to voltage_average"
	}
	deadline := time.Now().Add(10 * time.Second)
	for msg := shows(); msg != ""; msg = shows() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// The metrics count the reads at the device, the writes, the refused
	// ones among them, and the lag of BaSyx Go's events about the writes.
	resp, err := http.Get("http://" + out.value("metrics listening", "address") + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	for _, series := range []string{`datalink_reads_total{endpoint="` + secrets.Origin(device.URL) + `",result="ok"}`, `datalink_writes_total{result="ok"}`,
		`datalink_writes_total{result="refused"}`, "datalink_event_lag_seconds_count", `datalink_evaluation_duration_seconds_count{result="ok"}`} {
		var n float64
		for line := range strings.Lines(string(body)) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), series+" "); ok {
				n, _ = strconv.ParseFloat(v, 64)
			}
		}
		if n <= 0 {
			t.Errorf("%s is %v in\n%s", series, n, body)
		}
	}

	if provider == noProvider {
		collector.check(t)
	}

	if err := submodelrepository.DeleteSubmodelByID(ctx, server, aimcID); err != nil {
		t.Fatal(err)
	}
	out.waitFor(t, "plan stopped", plan0, 1)
	out.waitFor(t, "plan stopped", plan1, 1)
}

// collector takes spans over OTLP/HTTP.
type collector struct {
	url   string
	mu    sync.Mutex
	spans []*tracev1.Span
}

func otlpCollector(t *testing.T) *collector {
	c := &collector{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req collectortrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				c.spans = append(c.spans, ss.Spans...)
			}
		}
	}))
	t.Cleanup(srv.Close)
	c.url = srv.URL + "/v1/traces"
	return c
}

// check waits for an evaluation's span with a read, a write's span under
// one, and a refused write's.
func (c *collector) check(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		c.mu.Lock()
		evaluations := map[string]bool{}
		read, under, refused := false, false, false
		for _, s := range c.spans {
			if s.Name == "evaluate" {
				evaluations[string(s.SpanId)] = true
				read = read || len(s.Events) > 0 && s.Events[0].Name == "read"
			}
		}
		for _, s := range c.spans {
			if s.Name == "write" {
				under = under || evaluations[string(s.ParentSpanId)]
				refused = refused || s.Status.GetCode() == tracev1.Status_STATUS_CODE_ERROR && strings.HasPrefix(s.Status.GetMessage(), "refused: ")
			}
		}
		n := len(c.spans)
		c.mu.Unlock()
		if read && under && refused {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d spans: an evaluation with a read %v, a write under one %v, a refused write %v", n, read, under, refused)
		}
	}
}

// dryRun reads the PM-200's voltage once through the admin API, and dry
// runs the voltage mapping with an average 1000 too high, which must not
// reach the AAS.
func dryRun(t *testing.T, base, token string) {
	t.Helper()
	post := func(path string, body any) (int, map[string]any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var got map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&got)
		return resp.StatusCode, got
	}
	keys := []map[string]string{{"type": "Submodel", "value": aidID}}
	for _, k := range []string{"InterfaceHTTP", "InteractionMetadata", "properties", "voltage_l1"} {
		keys = append(keys, map[string]string{"type": "SubmodelElementCollection", "value": k})
	}
	if code, got := post("/read", map[string]any{"property": map[string]any{"type": "ModelReference", "keys": keys}}); code != http.StatusOK || got["value"] != 230.0 {
		t.Errorf("read: %d %v", code, got)
	}

	b, err := os.ReadFile("../../testdata/pm-200.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct{ Submodels []map[string]any }
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	var mapping map[string]any
	for _, sm := range env.Submodels {
		if sm["id"] == aimcID {
			mapping = sm["submodelElements"].([]any)[0].(map[string]any)["value"].([]any)[1].(map[string]any)
		}
	}
	for _, e := range mapping["value"].([]any) {
		if e := e.(map[string]any); e["idShort"] == "Transformation" {
			lua, _ := base64.StdEncoding.DecodeString(e["value"].(string))
			e["value"] = base64.StdEncoding.EncodeToString([]byte(strings.Replace(string(lua), "voltage_average = average,", "voltage_average = average + 1000,", 1)))
		}
	}
	code, got := post("/dry-run", map[string]any{"mapping": mapping})
	if sinks, _ := got["sinks"].([]any); code != http.StatusOK || len(sinks) != 2 || fmt.Sprint(sinks[0]) != "map[id:voltage_average value:1230]" {
		t.Errorf("dry run: %d %v", code, got)
	}
}

// TestBrokerEvents: DataLink follows BaSyx Go's events over each broker
// BaSyx Go publishes to.
func TestBrokerEvents(t *testing.T) {
	for _, broker := range []string{"mqtt", "amqp", "kafka", "mqtt+tls", "amqp+tls", "kafka+tls"} {
		t.Run(broker, func(t *testing.T) {
			st := basyx(t, false, broker, noProvider)
			broker, _, _ := strings.Cut(broker, "+")
			if broker == "kafka" {
				// BaSyx Go's outbox publishes the events of the demo's import
				// after a while; DataLink must find them on the topic.
				for last := ""; ; time.Sleep(time.Second) {
					_, output, err := st.broker.Exec(context.Background(), []string{"/opt/kafka/bin/kafka-get-offsets.sh",
						"--bootstrap-server", "kafka:19092", "--topic", "basyx.events"}, tcexec.Multiplexed())
					b, _ := io.ReadAll(output)
					if err == nil && string(b) == last && strings.Count(last, ":0\n") < 3 {
						break
					}
					last = string(b)
				}
			}
			out := startDataLink(t, fmt.Sprintf("aas:\n  submodelRepository: %s\nevents:\n%s  resync: 10m\n", st.url, st.events))
			plan0, plan1 := aimcID+"#0", aimcID+"#1"
			out.waitFor(t, "plan started", plan0, 1)
			out.waitFor(t, "plan started", plan1, 1)
			out.waitFor(t, "following the events", "", 1)
			if broker == "kafka" {
				// Kafka is read from a minute before the start, so the events
				// of the demo's import recompile its AIMCs.
				out.waitFor(t, "recompiled an AIMC after an event", "", 1)
			} else {
				// A subscription runs a full discovery, since events may be
				// lost before it.
				out.waitFor(t, "events may be missing; running a full discovery", "", 1)
			}
			out.settle(t, "recompiled an AIMC after an event")
			recompiles := out.count("recompiled an AIMC after an event", "")
			// Only the event logs the recompile, also if the full discovery
			// after a subscription stops the plans first.
			server := client.Server{HTTPClient: http.DefaultClient, BaseURL: st.url}
			if err := submodelrepository.DeleteSubmodelByID(context.Background(), server, aimcID); err != nil {
				t.Fatal(err)
			}
			out.waitFor(t, "plan stopped", plan0, 1)
			out.waitFor(t, "plan stopped", plan1, 1)
			out.waitFor(t, "recompiled an AIMC after an event", "", recompiles+1)
			if broker == "amqp" {
				// Every message is accepted, else the broker stops sending
				// once the receiver's credit is used.
				ctx := context.Background()
				deadline := time.Now().Add(10 * time.Second)
				for {
					_, output, err := st.broker.Exec(ctx, []string{"rabbitmqctl", "list_queues", "-q", "--no-table-headers", "-p", "basyx",
						"name", "messages", "messages_unacknowledged"}, tcexec.Multiplexed())
					b, _ := io.ReadAll(output)
					if err == nil && strings.Join(strings.Fields(string(b)), " ") == "datalink.events 0 0" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("the queue still holds messages: %v %s", err, b)
					}
					time.Sleep(200 * time.Millisecond)
				}
			}
		})
	}
}

func TestEventsReconfigure(t *testing.T) {
	url := basyx(t, false, "", noProvider).url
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

// waitForDemo waits until BaSyx Go, which imports the demo after it
// answers, has the AID.
func waitForDemo(t *testing.T, server client.Server) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if _, err := submodelrepository.GetSubmodelByID(context.Background(), server, aidID, nil); err == nil {
			return
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func getJSON(t *testing.T, c *http.Client, base, id string) map[string]any {
	t.Helper()
	resp, err := c.Get(submodelURL(base, id) + "?extent=withBlobValue")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s", id, resp.Status)
	}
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

// rabbitDefinitions has the fanout exchange basyx.events, bound to the
// queue datalink.events, and the users basyx, who may only publish to the
// exchange, and datalink, who may only read the queue.
func rabbitDefinitions() map[string]any {
	user := func(name, password string) map[string]any {
		// rabbit_password_hashing_sha256: a salt and the SHA-256 of salt and password.
		salt := make([]byte, 4)
		_, _ = rand.Read(salt)
		sum := sha256.Sum256(slices.Concat(salt, []byte(password)))
		return map[string]any{"name": name, "password_hash": base64.StdEncoding.EncodeToString(slices.Concat(salt, sum[:])),
			"hashing_algorithm": "rabbit_password_hashing_sha256", "tags": []string{}}
	}
	permission := func(user, write, read string) map[string]any {
		return map[string]any{"user": user, "vhost": "basyx", "configure": "^$", "write": write, "read": read}
	}
	return map[string]any{
		"vhosts":      []any{map[string]any{"name": "basyx"}},
		"users":       []any{user("basyx", "basyx-secret"), user("datalink", "datalink-secret")},
		"permissions": []any{permission("basyx", `^basyx\.events$`, "^$"), permission("datalink", "^$", `^datalink\.events$`)},
		"exchanges": []any{map[string]any{"name": "basyx.events", "vhost": "basyx", "type": "fanout", "durable": true,
			"auto_delete": false, "internal": false, "arguments": map[string]any{}}},
		"queues": []any{map[string]any{"name": "datalink.events", "vhost": "basyx", "durable": true, "auto_delete": false,
			"arguments": map[string]any{}}},
		"bindings": []any{map[string]any{"source": "basyx.events", "vhost": "basyx", "destination": "datalink.events",
			"destination_type": "queue", "routing_key": "", "arguments": map[string]any{}}},
	}
}

// TestAdminOIDC: the admin API accepts Keycloak's access tokens for its
// audience with the roles of the realm, and the probes need none.
func TestAdminOIDC(t *testing.T) {
	st := basyx(t, false, "", keycloak)
	out := startDataLink(t, fmt.Sprintf("aas:\n  submodelRepository: %s\n%sevents:\n  source: none\n"+
		"admin:\n  listen: 127.0.0.1:0\n  oidc:\n    issuer: http://keycloak:8080/realms/basyx\n    audience: datalink-admin\n"+
		"    jwksUrl: %s/realms/basyx/protocol/openid-connect/certs\n", st.url, st.auth, st.idp))
	out.waitFor(t, "plan started", aimcID+"#0", 1)
	out.waitFor(t, "plan started", aimcID+"#1", 1)
	base := "http://" + out.value("admin API listening", "address")

	call := func(method, path, token string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		if code, b := call(http.MethodGet, path, ""); code != http.StatusOK {
			t.Errorf("%s: %d %s", path, code, b)
		}
	}
	if code, _ := call(http.MethodGet, "/mappings", ""); code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", code)
	}

	// Studio's service account has the viewer and operator roles.
	tokenURL := st.idp + "/realms/basyx/protocol/openid-connect/token"
	// The realm's tokens expire after 15 seconds; the source renews them.
	studio := (&clientcredentials.Config{ClientID: "studio", ClientSecret: "studio-secret", TokenURL: tokenURL}).TokenSource(context.Background())
	tok, err := studio.Token()
	if err != nil {
		t.Fatal(err)
	}
	// DataLink's own token is for the AAS API, not for the admin API.
	own, err := (&clientcredentials.Config{ClientID: "datalink", ClientSecret: "datalink-secret", TokenURL: tokenURL}).Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := call(http.MethodGet, "/mappings", own.AccessToken); code != http.StatusUnauthorized {
		t.Errorf("a token for the AAS API: %d", code)
	}
	code, b := call(http.MethodGet, "/mappings", tok.AccessToken)
	var list struct{ Mappings []runtime.Status }
	// The demo's four plans, and its AIMC 1.0, which does not run.
	if err := json.Unmarshal(b, &list); code != http.StatusOK || err != nil || len(list.Mappings) != 5 || list.Mappings[0].ID != aimcID+"#0" ||
		list.Mappings[4].State != "invalid" || len(list.Mappings[4].Findings) == 0 {
		t.Fatalf("mappings: %d %s", code, b)
	}
	if code, b := call(http.MethodGet, "/mappings/"+base64.RawURLEncoding.EncodeToString([]byte(aimcID+"#1")), tok.AccessToken); code != http.StatusOK || !strings.Contains(string(b), aimcID+"#1") {
		t.Errorf("one mapping: %d %s", code, b)
	}
	if code, b := call(http.MethodPost, "/reload", tok.AccessToken); code != http.StatusAccepted {
		t.Errorf("reload: %d %s", code, b)
	}
	out.waitFor(t, "a full discovery was requested through the admin API", "", 1)
	for _, path := range []string{"/browse", "/read", "/dry-run"} {
		if code, _ := call(http.MethodPost, path, tok.AccessToken); code != http.StatusForbidden {
			t.Errorf("%s without the device role: %d", path, code)
		}
	}
}

// TestCertificateBoundToken: Keycloak authenticates DataLink by its client
// certificate (tls_client_auth) and binds the token to it (RFC 8705).
func TestCertificateBoundToken(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	serverCA, serverCert, serverKey := testCertificates(t, t.TempDir())
	clientCA, clientCert, clientKey := testCertificates(t, t.TempDir())
	client := map[string]any{"clientAuthenticatorType": "client-x509", "attributes": map[string]string{
		"x509.subjectdn": "CN=broker", "tls.client.certificate.bound.access.tokens": "true",
	}}
	realm, err := json.Marshal(keycloakRealm(client))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/realm.json", realm, 0o644); err != nil { // #nosec G306 -- read by Keycloak's user
		t.Fatal(err)
	}
	kc, err := testcontainers.Run(ctx, "keycloak/keycloak:26.8.1",
		testcontainers.WithCmd("start-dev", "--import-realm", "--https-certificate-file=/certs/cert.pem",
			"--https-certificate-key-file=/certs/key.pem", "--https-client-auth=request", "--truststore-paths=/certs/client-ca.pem"),
		testcontainers.WithFiles(
			testcontainers.ContainerFile{HostFilePath: dir + "/realm.json", ContainerFilePath: "/opt/keycloak/data/import/basyx.json", FileMode: 0o644},
			testcontainers.ContainerFile{HostFilePath: serverCert, ContainerFilePath: "/certs/cert.pem", FileMode: 0o644},
			testcontainers.ContainerFile{HostFilePath: serverKey, ContainerFilePath: "/certs/key.pem", FileMode: 0o644},
			testcontainers.ContainerFile{HostFilePath: clientCA, ContainerFilePath: "/certs/client-ca.pem", FileMode: 0o644}),
		testcontainers.WithExposedPorts("8443/tcp"),
		testcontainers.WithWaitStrategy(wait.ForLog("Listening on:").WithStartupTimeout(3*time.Minute)))
	testcontainers.CleanupContainer(t, kc)
	if err != nil {
		t.Fatal(err)
	}
	port, err := kc.MappedPort(ctx, "8443/tcp")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "datalink.yaml")
	text := fmt.Sprintf("aas:\n  submodelRepository: https://localhost\n  tls: { ca: %s, certificate: %s, key: %s }\n  auth:\n    oidc: { tokenUrl: \"https://localhost:%s/realms/basyx/protocol/openid-connect/token\", clientId: datalink }\n",
		serverCA, clientCert, clientKey, port.Port())
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := aasHTTPClient(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	token, err := c.Transport.(*aasclient.OIDC).Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Confirmation map[string]string `json:"cnf"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	thumbprint := sha256.Sum256([]byte(der(t, clientCert)))
	if got, want := claims.Confirmation["x5t#S256"], base64.RawURLEncoding.EncodeToString(thumbprint[:]); got != want {
		t.Fatalf("the token is bound to %q, not to %q", got, want)
	}
}
