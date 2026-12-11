// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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
// address is the second result.
func basyx(t *testing.T, registries, mqtt bool) (string, string) {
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
	var broker string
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
		broker = endpoint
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
		proxy = httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target.Load())
			r.Out.Host = r.In.Host // so that BaSyx Go's links stay on the proxy
		}})
		t.Cleanup(proxy.Close)
		server["GENERAL_AASREGISTRYINTEGRATION"] = "true"
		server["GENERAL_SUBMODELREGISTRYINTEGRATION"] = "true"
		server["GENERAL_EXTERNALURL"] = proxy.URL
	}
	c := start("eclipsebasyx/aasenvironment-go:1.1.6", nil,
		testcontainers.WithCmd("/app/aasenvironmentservice"),
		testcontainers.WithEnv(server),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			HostFilePath: "../../testdata/pm-200.json", ContainerFilePath: "/app/preconfiguration/pm-200.json", FileMode: 0o644,
		}),
		testcontainers.WithExposedPorts("5004/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/description").WithPort("5004/tcp").WithStartupTimeout(2*time.Minute)))
	endpoint, err := c.PortEndpoint(ctx, "5004/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	if proxy == nil {
		return endpoint, broker
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	target.Store(u)
	return proxy.URL, broker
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
func TestRegistries(t *testing.T) {
	url, _ := basyx(t, true, false)
	// The PM-200's voltages, at a device in the test that the AID points to.
	device := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("230"))
	}))
	t.Cleanup(device.Close)
	ctx := context.Background()
	server := client.Server{HTTPClient: http.DefaultClient, BaseURL: url}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		// BaSyx Go imports the demo after it answers.
		if _, err := submodelrepository.GetSubmodelByID(ctx, server, aidID, nil); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	aid := getJSON(t, url, aidID)
	b, err := json.Marshal(aid)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(b), "http://pm-200.local:8080/api/", device.URL+"/api/")), &aid); err != nil {
		t.Fatal(err)
	}
	putJSON(t, url, aidID, aid)

	t.Setenv("PM200_USER", "user")
	t.Setenv("PM200_PASSWORD", "password")
	out := startDataLink(t, fmt.Sprintf(`aas:
  aasRegistry: %[1]s
  submodelRegistry: %[1]s
allowlist:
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
`, url, aidID, device.URL))
	plan0, plan1 := aimcID+"#0", aimcID+"#1"
	out.waitFor(t, "plan started", plan0, 1)
	out.waitFor(t, "plan started", plan1, 1)
	if n := out.count("plan is invalid and does not run", aimcID+"#0") + out.count("plan is invalid and does not run", aimcID+"#1"); n != 0 {
		t.Errorf("%d invalid plans", n)
	}

	// The voltage mapping writes the average to the sink at its endpoint.
	deadline := time.Now().Add(20 * time.Second)
	for {
		v, err := submodelrepository.GetSubmodelElementByPathValueOnly(ctx, server, operational, "Voltage.Average", nil)
		if err == nil && fmt.Sprint(v) == "230" {
			break
		}
		if time.Now().After(deadline) {
			out.mu.Lock()
			log := out.buf.String()
			out.mu.Unlock()
			t.Fatalf("Voltage.Average is %v (%v); log:\n%s", v, err, log)
		}
		time.Sleep(200 * time.Millisecond)
	}

	if err := submodelrepository.DeleteSubmodelByID(ctx, server, aimcID); err != nil {
		t.Fatal(err)
	}
	out.waitFor(t, "plan stopped", plan0, 1)
	out.waitFor(t, "plan stopped", plan1, 1)
}

// TestMQTTEvents: DataLink follows BaSyx Go's events over MQTT.
func TestMQTTEvents(t *testing.T) {
	url, broker := basyx(t, false, true)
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
	url, _ := basyx(t, false, false)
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
		sm := getJSON(t, url, aimcID)
		mapping := sm["submodelElements"].([]any)[0].(map[string]any)["value"].([]any)[1].(map[string]any)
		for _, c := range mapping["value"].([]any) {
			if c := c.(map[string]any); c["idShort"] == "Transformation" {
				lua, _ := base64.StdEncoding.DecodeString(c["value"].(string))
				c["value"] = base64.StdEncoding.EncodeToString(append(lua, "\n-- changed\n"...))
			}
		}
		putJSON(t, url, aimcID, sm)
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

func getJSON(t *testing.T, base, id string) map[string]any {
	t.Helper()
	resp, err := http.Get(submodelURL(base, id) + "?extent=withBlobValue")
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

func putJSON(t *testing.T, base, id string, sm map[string]any) {
	t.Helper()
	b, _ := json.Marshal(sm)
	req, _ := http.NewRequest(http.MethodPut, submodelURL(base, id), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("PUT %s: %s %s", id, resp.Status, body)
	}
}
