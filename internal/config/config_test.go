// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package config

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	err := os.WriteFile(path, []byte(`
aas:
  submodelRepository: http://localhost:8081
  writes:
    queues:
      "urn:aimc#0": 3
polling:
  default: 5s
allowlist:
  - 10.20.0.0/16
  - host: broker.local
    ports: [1883]
credentials:
  - aid: urn:aid
    interface: InterfaceHTTP
    scheme: basic_sc
    origin: http://pm-200.local:8080
    username: { env: PM200_USER }
    password: { file: /run/secrets/pm200 }
  - aid: urn:aid
    interface: InterfaceSNMP
    scheme: psk_sc
    origin: snmp://switch.local
    key: { env: SWITCH_COMMUNITY }
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATALINK_POLLING_DEFAULT", "7s")
	t.Setenv("DATALINK_LUA_CALLSTACKSIZE", "64")

	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.AAS.Writes.Queues["urn:aimc#0"] != 3 {
		t.Fatal(c.AAS.Writes.Queues)
	}
	if c.Replicas.Lease != "none" || c.Replicas.Group != "datalink" {
		t.Errorf("replicas %+v", c.Replicas)
	}
	if c.Polling.Default != 7*time.Second || c.Polling.Minimum != 100*time.Millisecond || c.Lua.CallStackSize != 64 {
		t.Fatalf("got %+v", c)
	}
	if len(c.Allowlist) != 2 || c.Allowlist[1].Host != "broker.local" || c.Credentials[0].Password.File != "/run/secrets/pm200" || c.Credentials[1].Key.Env != "SWITCH_COMMUNITY" {
		t.Fatalf("got %+v %+v", c.Allowlist, c.Credentials)
	}
}

func TestOPCUAQueueSize(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://localhost:8081")
	const env = "DATALINK_OPCUA_QUEUESIZE"
	t.Setenv(env, "")
	if err := os.Unsetenv(env); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	check := func(file string, want queueSize) {
		t.Helper()
		if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if want == 0 {
			if err == nil || !strings.Contains(err.Error(), "opcua.queueSize") {
				t.Fatalf("for %q got %v", file, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := *c.OPCUA.QueueSize; got != want {
			t.Fatalf("queue size %d, want %d", got, want)
		}
	}
	check("", 1)
	check("opcua: {}", 1)
	check("opcua:\n  queueSize:\n", 0)
	check("opcua: {queueSize: null}", 0)
	check("opcua: {queueSize: 2}", 2)
	check("opcua: {queueSize: 4294967295}", 4294967295)
	invalid := []string{"0", "-1", "1.5", "4294967296", "invalid"}
	for _, bad := range invalid {
		check("opcua: {queueSize: "+bad+"}", 0)
	}
	t.Setenv(env, "4")
	check("opcua: {queueSize: 2}", 4)
	for _, bad := range append(invalid, "") {
		t.Setenv(env, bad)
		check("opcua: {queueSize: 2}", 0)
	}
}

func TestFeedDefaults(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://basyx:5004")
	t.Setenv("DATALINK_EVENTS_SOURCE", "feed")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Events.Feed.URL != "http://basyx:5004" || c.Events.Feed.Interval != 2*time.Second {
		t.Fatalf("got %+v", c.Events)
	}
}

func TestMQTTDefaults(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://basyx:5004")
	t.Setenv("DATALINK_EVENTS_SOURCE", "mqtt")
	t.Setenv("DATALINK_EVENTS_MQTT_BROKER", "tls://broker")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Events.MQTT.TopicPrefix != "basyx" || c.Events.MQTT.Broker != "tls://broker:8883" {
		t.Fatalf("got %+v", c.Events.MQTT)
	}
	for broker, want := range map[string]string{
		"mqtt://broker":          "mqtt://broker:1883",
		"mqtt://[fe80::1%25lo0]": "mqtt://[fe80::1%25lo0]:1883",
		"mqtts://broker:1884":    "mqtts://broker:1884",
	} {
		t.Setenv("DATALINK_EVENTS_MQTT_BROKER", broker)
		if c, err = Load(""); err != nil || c.Events.MQTT.Broker != want {
			t.Fatalf("%s: got %+v, %v", broker, c.Events.MQTT, err)
		}
		if _, err := url.Parse(c.Events.MQTT.Broker); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBrokerDefaults(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://basyx:5004")
	t.Setenv("DATALINK_EVENTS_SOURCE", "amqp")
	t.Setenv("DATALINK_EVENTS_AMQP_ADDRESS", "/queues/datalink.events")
	for broker, want := range map[string]string{
		"amqp://broker":       "amqp://broker:5672",
		"amqps://broker":      "amqps://broker:5671",
		"amqps://broker:5000": "amqps://broker:5000",
	} {
		t.Setenv("DATALINK_EVENTS_AMQP_BROKER", broker)
		if c, err := Load(""); err != nil || c.Events.AMQP.Broker != want {
			t.Fatalf("%s: got %+v, %v", broker, c.Events.AMQP, err)
		}
	}
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	text := "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k1:9092\", \"k2:9093\"]\n" +
		"    sasl: SCRAM-SHA-512\n    username: { env: U }\n    password: { file: /p }\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATALINK_EVENTS_SOURCE", "kafka")
	t.Setenv("DATALINK_EVENTS_KAFKA_TLS", "true")
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if k := c.Events.Kafka; k.Topic != "basyx.events" || len(k.Brokers) != 2 || k.SASL != "SCRAM-SHA-512" || !k.TLS {
		t.Fatalf("got %+v", k)
	}
}

// TestAdminOIDC: the keys may come over http from a loopback address, and
// the issuer is then only compared, so it may be any URL.
func TestAdminOIDC(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://basyx:5004")
	t.Setenv("DATALINK_ADMIN_OIDC_ISSUER", "http://keycloak:8080/realms/basyx")
	t.Setenv("DATALINK_ADMIN_OIDC_AUDIENCE", "datalink")
	for _, jwks := range []string{"http://localhost:8080/certs", "http://127.0.0.1:8080/certs", "http://[::1]:8080/certs"} {
		t.Setenv("DATALINK_ADMIN_OIDC_JWKSURL", jwks)
		c, err := Load("")
		if err != nil || c.Admin.OIDC.RolesClaim != "realm_access.roles" {
			t.Fatalf("%s: %+v, %v", jwks, c, err)
		}
	}
}

func TestUnknownSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	if err := os.WriteFile(path, []byte("aas:\n  submodelRepositroy: http://x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("a misspelled setting was accepted")
	}
}

// TestAdminTokenFromEnvironment: the admin token's file can be set from the
// environment, as other scalar settings.
func TestAdminTokenFromEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	if err := os.WriteFile(path, []byte("aas:\n  submodelRepository: http://x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATALINK_ADMIN_TOKEN_FILE", "/run/secrets/admin-token")
	c, err := Load(path)
	if err != nil || c.Admin.Token.File != "/run/secrets/admin-token" || c.Admin.Listen != ":8081" {
		t.Fatalf("%+v, %v", c.Admin, err)
	}
}

// TestRegistryOrigins: without aas.origins, the registries' origins are
// allowed; set ones are normalized.
func TestRegistryOrigins(t *testing.T) {
	for text, want := range map[string][]string{
		"aas:\n  aasRegistry: https://AAS.example:443/aas-registry\n  submodelRegistry: http://sm.example:8082/x\n": {"https://aas.example", "http://sm.example:8082"},
		"aas:\n  submodelRegistry: http://r\n  origins: [\"HTTP://Repo:80\"]\n":                                     {"http://repo"},
	} {
		path := filepath.Join(t.TempDir(), "datalink.yaml")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if err != nil || !slices.Equal(c.AAS.Origins, want) {
			t.Errorf("%q: %v, %v", text, c, err)
		}
	}
}

func TestOIDC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	text := "aas:\n  submodelRepository: http://x\n  auth:\n    oidc:\n      tokenUrl: https://idp/token\n      clientId: datalink\n      clientSecret: { file: /run/secrets/s }\n      scopes: [aas]\n      audience: https://basyx.example/api\n      resource: urn:basyx:aas\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATALINK_AAS_AUTH_OIDC_CLIENTID", "other")
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if o := c.AAS.Auth.OIDC; o.TokenURL != "https://idp/token" || o.ClientID != "other" || o.ClientSecret.File != "/run/secrets/s" || !slices.Equal(o.Scopes, []string{"aas"}) ||
		o.Audience != "https://basyx.example/api" || o.Resource != "urn:basyx:aas" {
		t.Fatalf("%+v", o)
	}
}

func TestOIDCClientKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	text := "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d, clientKey: { file: /k.pem }, keyId: k1 }\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.AAS.Auth.OIDC.ClientKey.File != "/k.pem" || c.AAS.Auth.OIDC.KeyID != "k1" {
		t.Fatalf("%+v, %v", c, err)
	}
}

func TestOIDCClientCertificate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	text := "aas:\n  submodelRepository: https://x\n  tls: { ca: /ca.pem, certificate: /c.pem, key: /k.pem }\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d }\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.AAS.TLS.CA != "/ca.pem" || c.AAS.TLS.Certificate != "/c.pem" || c.AAS.TLS.Key != "/k.pem" {
		t.Fatalf("%+v, %v", c, err)
	}
}

func TestBrokerClientCertificates(t *testing.T) {
	for _, text := range []string{
		"  source: mqtt\n  mqtt:\n    broker: mqtts://b\n    certificate: /c.pem\n    key: /k.pem\n",
		"  source: amqp\n  amqp:\n    broker: amqps://b\n    address: /queues/q\n    certificate: /c.pem\n    key: /k.pem\n",
		"  source: kafka\n  kafka:\n    brokers: [\"k:9093\"]\n    tls: true\n    certificate: /c.pem\n    key: /k.pem\n",
	} {
		path := filepath.Join(t.TempDir(), "datalink.yaml")
		if err := os.WriteFile(path, []byte("aas:\n  submodelRepository: http://x\nevents:\n"+text), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		e := c.Events
		if pairs := [][2]string{{e.MQTT.Certificate, e.MQTT.Key}, {e.AMQP.Certificate, e.AMQP.Key}, {e.Kafka.Certificate, e.Kafka.Key}}; !slices.Contains(pairs, [2]string{"/c.pem", "/k.pem"}) {
			t.Fatalf("%s: %+v", text, e)
		}
	}
}

func TestDeviceClientCertificates(t *testing.T) {
	const one = "      - { origin: \"mqtts://b\", certificate: /c.pem, key: /k.pem }\n"
	for text, ok := range map[string]bool{
		one: true,
		one + "      - { origin: \"mqtts://b:8884\", certificate: /c.pem, key: /k.pem }\n": true,
		one + "      - { origin: \"mqtts://B:8883\", certificate: /c.pem, key: /k.pem }\n": false, // twice
		"      - { origin: \"mqtt://b\", certificate: /c.pem, key: /k.pem }\n":             false,
		"      - { origin: \"mqtts://b/x\", certificate: /c.pem, key: /k.pem }\n":          false,
		"      - { origin: \"mqtts://b\", certificate: /c.pem }\n":                         false,
		"      - { certificate: /c.pem, key: /k.pem }\n":                                   false,
	} {
		path := filepath.Join(t.TempDir(), "datalink.yaml")
		if err := os.WriteFile(path, []byte("aas:\n  submodelRepository: http://x\ndevices:\n  mqtt:\n    ca: /ca.pem\n    certificates:\n"+text), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
		if ok && err == nil && (c.Devices.MQTT.CA != "/ca.pem" || c.Devices.MQTT.Certificates[0].Key != "/k.pem") {
			t.Errorf("%+v", c.Devices.MQTT)
		}
	}
}

func TestInvalidValues(t *testing.T) {
	cases := map[string]string{
		"zero queue":                  "aas:\n  submodelRepository: http://x\n  writes:\n    queues: {'urn:aimc#0': 0}\n",
		"bad mapping":                 "aas:\n  submodelRepository: http://x\n  writes:\n    queues: {'urn:aimc#-1': 3}\n",
		"NaN writes":                  "aas:\n  submodelRepository: http://x\n  writes:\n    maxPerSecond: .nan\n",
		"too many writes":             "aas:\n  submodelRepository: http://x\n  writes:\n    maxPerSecond: 2e9\n",
		"unknown replicas.lease":      "aas:\n  submodelRepository: http://x\nreplicas: { lease: etcd }\n",
		"replicas.group not a label":  "aas:\n  submodelRepository: http://x\nreplicas: { lease: kubernetes, group: DataLink }\n",
		"replicas.group too long":     "aas:\n  submodelRepository: http://x\nreplicas: { group: datalink-with-a-name-longer-than-forty-chars }\n",
		"replicas sharing a queue":    "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://b\n    address: /queues/q\nreplicas: { lease: kubernetes }\n",
		"replicas sharing a clientId": "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b\n    clientId: d\nreplicas: { lease: kubernetes }\n",
		"origin without a scheme":     "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: \"pm-200.local:8080\", username: { env: U }, password: { env: P } }\n",
		"origin with a path":          "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: \"http://h/api\", username: { env: U }, password: { env: P } }\n",
		"key and password":            "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: \"snmp://h\", key: { env: K }, password: { env: P } }\n",
		"binding without origin":      "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, username: { env: U }, password: { env: P } }\n",
		"no lua workers":              "aas:\n  submodelRepository: http://x\nlua:\n  workers: 0\n",
		"lua memory too low":          "aas:\n  submodelRepository: http://x\nlua:\n  memoryLimitMiB: 8\n",
		"unknown event source":        "aas:\n  submodelRepository: http://x\nevents:\n  source: nats\n",
		"amqp without broker":         "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    address: /queues/q\n",
		"amqp without address":        "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://b\n",
		"amqp broker over http":       "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: http://b\n    address: /queues/q\n",
		"amqp broker with a path":     "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://b/x\n    address: /queues/q\n",
		"amqp broker with user":       "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://u:p@b\n    address: /queues/q\n",
		"amqp user without password":  "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://b\n    address: /queues/q\n    username: { env: U }\n",
		"amqp password without user":  "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://b\n    address: /queues/q\n    password: { env: P }\n",
		"kafka without brokers":       "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n",
		"kafka broker with scheme":    "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"kafka://k:9092\"]\n",
		"kafka broker without port":   "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [k]\n",
		"kafka broker with text port": "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:abc\"]\n",
		"kafka broker port too high":  "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:65536\"]\n",
		"kafka empty topic":           "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:9092\"]\n    topic: \"\"\n",
		"kafka unknown sasl":          "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:9092\"]\n    sasl: GSSAPI\n    username: { env: U }\n    password: { env: P }\n",
		"kafka sasl without password": "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:9092\"]\n    sasl: PLAIN\n    username: { env: U }\n",
		"kafka user without sasl":     "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:9092\"]\n    username: { env: U }\n    password: { env: P }\n",
		"kafka ca without tls":        "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:9092\"]\n    ca: /ca.pem\n",
		"amqp ca without amqps":       "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://b\n    address: /queues/q\n    ca: /ca.pem\n",
		"mqtt ca without tls":         "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b\n    ca: /ca.pem\n",
		"mqtt cert without tls":       "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b\n    certificate: /c.pem\n    key: /k.pem\n",
		"mqtt cert without key":       "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtts://b\n    certificate: /c.pem\n",
		"amqp cert without amqps":     "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqp://b\n    address: /queues/q\n    certificate: /c.pem\n    key: /k.pem\n",
		"amqp key without cert":       "aas:\n  submodelRepository: http://x\nevents:\n  source: amqp\n  amqp:\n    broker: amqps://b\n    address: /queues/q\n    key: /k.pem\n",
		"kafka cert without tls":      "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:9092\"]\n    certificate: /c.pem\n    key: /k.pem\n",
		"kafka cert without key":      "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n  kafka:\n    brokers: [\"k:9092\"]\n    tls: true\n    certificate: /c.pem\n",
		"mqtt without broker":         "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n",
		"mqtt broker over http":       "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: http://b:1883\n",
		"mqtt broker with a path":     "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b:1883/x\n",
		"mqtt prefix with wildcard":   "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b\n    topicPrefix: basyx/#\n",
		"mqtt password env and file":  "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b\n    password: { env: P, file: /f }\n",
		"mqtt username env and file":  "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b\n    username: { env: U, file: /f }\n",
		"mqtt broker with user":       "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://u:p@b\n",
		"mqtt port zero":              "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b:0\n",
		"mqtt port too high":          "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b:99999\n",
		"mqtt prefix with slash":      "aas:\n  submodelRepository: http://x\nevents:\n  source: mqtt\n  mqtt:\n    broker: mqtt://b\n    topicPrefix: basyx/\n",
		"no feed interval":            "aas:\n  submodelRepository: http://x\nevents:\n  source: feed\n  feed:\n    interval: 0s\n",
		"admin token env and file":    "aas:\n  submodelRepository: http://x\nadmin:\n  token: { env: T, file: /f }\n",
		"admin oidc without audience": "aas:\n  submodelRepository: http://x\nadmin:\n  oidc: { issuer: \"https://idp\" }\n",
		"admin oidc without issuer":   "aas:\n  submodelRepository: http://x\nadmin:\n  oidc: { audience: datalink }\n",
		"admin oidc and token":        "aas:\n  submodelRepository: http://x\nadmin:\n  token: { env: T }\n  oidc: { issuer: \"https://idp\", audience: datalink }\n",
		"admin oidc over http":        "aas:\n  submodelRepository: http://x\nadmin:\n  oidc: { issuer: \"http://idp\", audience: datalink }\n",
		"admin jwks over http":        "aas:\n  submodelRepository: http://x\nadmin:\n  oidc: { issuer: \"https://idp\", audience: datalink, jwksUrl: \"http://idp/certs\" }\n",
		"admin oidc empty roles":      "aas:\n  submodelRepository: http://x\nadmin:\n  oidc: { issuer: \"https://idp\", audience: datalink, rolesClaim: \"\" }\n",
		"no AAS":                      "events:\n  source: none\n",
		"vault secret without vault":  "aas:\n  submodelRepository: http://x\nadmin:\n  token: { vault: { path: datalink/admin, key: token } }\n",
		"vault credential no vault":   "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: \"http://h\", username: { env: U }, password: { vault: { path: d/p, key: password } } }\n",
		"vault over http":             "aas:\n  submodelRepository: http://x\nvault:\n  address: http://vault:8200\n  token: { env: T }\n",
		"vault without login":         "aas:\n  submodelRepository: http://x\nvault:\n  address: https://vault:8200\n",
		"vault token from vault":      "aas:\n  submodelRepository: http://x\nvault:\n  address: https://vault:8200\n  token: { vault: { path: a, key: b } }\n",
		"secret env and vault":        "aas:\n  submodelRepository: http://x\nvault:\n  address: https://vault:8200\n  token: { env: T }\nadmin:\n  token: { env: A, vault: { path: a, key: b } }\n",
		"vault path with dots":        "aas:\n  submodelRepository: http://x\nvault:\n  address: https://vault:8200\n  token: { env: T }\nadmin:\n  token: { vault: { path: a/../b, key: k } }\n",
		"vault path without key":      "aas:\n  submodelRepository: http://x\nvault:\n  address: https://vault:8200\n  token: { env: T }\nadmin:\n  token: { vault: { path: a } }\n",
		"traces over grpc":            "aas:\n  submodelRepository: http://x\ntraces:\n  endpoint: grpc://c:4317\n",
		"traces without host":         "aas:\n  submodelRepository: http://x\ntraces:\n  endpoint: http:///v1/traces\n",
		"traces with user":            "aas:\n  submodelRepository: http://x\ntraces:\n  endpoint: http://u:p@c:4318/v1/traces\n",
		"registries and repository":   "aas:\n  submodelRepository: http://x\n  submodelRegistry: http://r\n",
		"origin of another scheme":    "aas:\n  submodelRegistry: http://r\n  origins: [\"mqtt://r\"]\n",
		"registry feed without URL":   "aas:\n  submodelRegistry: http://r\nevents:\n  source: feed\n",
		"oidc without client":         "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientSecret: { env: S } }\n",
		"oidc without secret":         "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d }\n",
		"oidc secret env and file":    "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d, clientSecret: { env: S, file: /f } }\n",
		"oidc without token URL":      "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { clientId: d, clientSecret: { env: S } }\n",
		"oidc token URL without host": "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: \"https:///token\", clientId: d, clientSecret: { env: S } }\n",
		"oidc secret and key":         "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d, clientSecret: { env: S }, clientKey: { file: /k } }\n",
		"oidc key env and file":       "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d, clientKey: { env: K, file: /k } }\n",
		"oidc relative resource":      "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d, clientSecret: { env: S }, resource: api }\n",
		"oidc resource with fragment": "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: d, clientSecret: { env: S }, resource: \"https://api#x\" }\n",
		"tls certificate without key": "aas:\n  submodelRepository: http://x\n  tls: { certificate: /c.pem }\n",
		"tls key without certificate": "aas:\n  submodelRepository: http://x\n  tls: { key: /k.pem }\n",
		"oidc certificate over http":  "aas:\n  submodelRepository: http://x\n  tls: { certificate: /c.pem, key: /k.pem }\n  auth:\n    oidc: { tokenUrl: http://idp/token, clientId: d }\n",
		"oidc token URL over ftp":     "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: ftp://idp/token, clientId: d, clientSecret: { env: S } }\n",
		"secret from env and file":    "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: http://h, username: { env: U, file: /f }, password: { env: P } }\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "datalink.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

// TestVaultEverywhere: every secret in the configuration takes a vault
// reference.
func TestVaultEverywhere(t *testing.T) {
	ref := "{ vault: { path: datalink/x, key: k } }"
	for name, part := range map[string]string{
		"aas.auth.oidc.clientSecret": "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: c, clientSecret: " + ref + " }\n",
		"aas.auth.oidc.clientKey":    "aas:\n  submodelRepository: http://x\n  auth:\n    oidc: { tokenUrl: https://idp/token, clientId: c, clientKey: " + ref + " }\n",
		"events.mqtt":                "events:\n  source: mqtt\n  mqtt: { broker: mqtt://b, username: " + ref + ", password: " + ref + " }\n",
		"events.amqp":                "events:\n  source: amqp\n  amqp: { broker: amqp://b, address: /queues/x, username: " + ref + ", password: " + ref + " }\n",
		"events.kafka":               "events:\n  source: kafka\n  kafka: { brokers: [\"b:9092\"], sasl: PLAIN, username: " + ref + ", password: " + ref + " }\n",
		"admin.token":                "admin: { token: " + ref + " }\n",
	} {
		t.Run(name, func(t *testing.T) {
			text := "vault:\n  address: http://localhost:8200\n  token: { env: VAULT_TOKEN }\n" + part
			if !strings.Contains(part, "aas:") {
				text = "aas:\n  submodelRepository: http://x\n" + text
			}
			path := filepath.Join(t.TempDir(), "datalink.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestVault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	if err := os.WriteFile(path, []byte(`aas:
  submodelRepository: http://x
vault:
  address: https://vault:8200
  mount: /secret/
  kubernetes: { role: datalink, mount: kubernetes/ }
credentials:
  - aid: a
    interface: i
    scheme: s
    origin: http://h
    username: { vault: { path: datalink/pm-200, key: username } }
    password: { vault: { path: datalink/pm-200, key: password } }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	k := c.Vault.Kubernetes
	if c.Vault.Mount != "secret" || k.Mount != "kubernetes" || k.TokenFile != "/var/run/secrets/kubernetes.io/serviceaccount/token" {
		t.Errorf("defaults %q %+v", c.Vault.Mount, k)
	}
}

func TestDeviceWrites(t *testing.T) {
	load := func(yaml string) (*Config, error) {
		path := filepath.Join(t.TempDir(), "datalink.yaml")
		if err := os.WriteFile(path, []byte("aas:\n  submodelRepository: http://repo\n"+yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	c, err := load("")
	if err != nil || c.Devices.Writes.MaxPerSecond != 10 || len(c.Devices.Writes.Allow) != 0 {
		t.Fatalf("defaults: %+v %v", c.Devices, err)
	}
	c, err = load(`devices:
  writes:
    maxPerSecond: 2
    allow:
      - aid: urn:aid
        interface: InterfaceMQTT
        origin: tcp://broker.local:1883
        properties: [setpoint]
        from: [urn:operational]
`)
	if err != nil {
		t.Fatal(err)
	}
	if a := c.Devices.Writes.Allow; c.Devices.Writes.MaxPerSecond != 2 || len(a) != 1 || a[0].Interface != "InterfaceMQTT" || a[0].Properties[0] != "setpoint" || a[0].From[0] != "urn:operational" {
		t.Fatalf("%+v", c.Devices)
	}
	for _, bad := range []string{
		"devices:\n  writes:\n    maxPerSecond: 0\n",
		"devices:\n  writes:\n    allow:\n      - aid: urn:aid\n        interface: I\n        origin: http://h\n",
		"devices:\n  writes:\n    allow:\n      - aid: urn:aid\n        interface: I\n        origin: http://h/path\n        from: [x]\n",
		"devices:\n  writes:\n    allow:\n      - aid: urn:aid\n        interface: I\n        origin: ftp://h\n        from: [x]\n",
		"devices:\n  writes:\n    allow:\n      - aid: urn:aid\n        interface: I\n        origin: http://u:p@h\n        from: [x]\n",
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestFreshness(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://localhost:8081")
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	load := func(s string) (*Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte("freshness: "+s), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	c, err := load(`{"urn:aimc#0": {x: {maxSilence: 5s}, y: {maxSourceAge: 1m}, z: {maxSourceAge: 2s, maxSilence: 500ms}}}`)
	if err != nil {
		t.Fatal(err)
	}
	sources := c.Freshness["urn:aimc#0"]
	if sources["x"].MaxSilence != 5*time.Second || sources["x"].MaxSourceAge != 0 || sources["y"].MaxSourceAge != time.Minute || sources["y"].MaxSilence != 0 || sources["z"].MaxSilence != 500*time.Millisecond || sources["z"].MaxSourceAge != 2*time.Second {
		t.Fatal(sources)
	}
	for _, bad := range []string{
		`{"a": {x: {maxSilence: 1s}}}`, `{"a#01": {x: {maxSilence: 1s}}}`,
		`{"a#0": {}}`, `{"a#0": {"": {maxSilence: 1s}}}`, `{"a#0": {x: {}}}`,
		`{"a#0": {x: {maxSilence: 0s}}}`, `{"a#0": {x: {maxSilence: -1s, maxSourceAge: 1s}}}`,
		`{"a#0": {x: {maxSourceAge: -1s}}}`, `{"a#0": {x: {maxSourceAge: 123}}}`,
		`{"a#0": {x: {maxAge: 5s}}}`, `{"a#0": {x: {maxSilence: 1s}, x: {maxSilence: 2s}}}`,
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestOutputPolicy(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://localhost:8081")
	file := filepath.Join(t.TempDir(), "datalink.yaml")
	load := func(s string) (*Config, error) {
		if err := os.WriteFile(file, []byte("outputPolicy: "+s), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	c, err := load(`{"a#0": {x: {requireGood: true, maxInputSkew: 500ms}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if p := c.OutputPolicy["a#0"]["x"]; !p.RequireGood || p.MaxInputSkew != 500*time.Millisecond {
		t.Fatal(p)
	}
	for _, bad := range []string{`{a: {x: {requireGood: true}}}`, `{"a#0": {}}`, `{"a#0": {"": {requireGood: true}}}`, `{"a#0": {x: {requireGood: false}}}`, `{"a#0": {x: {maxInputSkew: -1s}}}`, `{"a#0": {x: {quality: true}}}`} {
		if _, err := load(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
