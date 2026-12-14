// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// TestBrowseMQTTBroker: on a real broker, browsing lists the retained
// topics under the filter and those published while it listens, and not
// the others.
func TestBrowseMQTTBroker(t *testing.T) {
	ctx := context.Background()
	conf := filepath.Join(t.TempDir(), "mosquitto.conf")
	if err := os.WriteFile(conf, []byte("listener 1883\nallow_anonymous true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := testcontainers.Run(ctx, "eclipse-mosquitto:2",
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: conf, ContainerFilePath: "/mosquitto/config/mosquitto.conf", FileMode: 0o644}),
		testcontainers.WithExposedPorts("1883/tcp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("1883/tcp")))
	testcontainers.CleanupContainer(t, m)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(args ...string) {
		code, out, err := m.Exec(ctx, append([]string{"mosquitto_pub", "-h", "localhost"}, args...), tcexec.Multiplexed())
		if err != nil || code != 0 {
			b, _ := io.ReadAll(out)
			t.Errorf("mosquitto_pub %v: %d %v %s", args, code, err, b)
		}
	}
	publish("-r", "-t", "pm200/state", "-m", "running")
	publish("-r", "-t", "other/power", "-m", "1")
	endpointURL, err := m.PortEndpoint(ctx, "1883/tcp", "mqtt")
	if err != nil {
		t.Fatal(err)
	}
	broker, err := url.Parse(endpointURL)
	if err != nil {
		t.Fatal(err)
	}
	local := netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}, {Prefix: netip.MustParsePrefix("::1/128")}})
	pool := endpoint.NewPool(local, secrets.Store{}, aasclient.Repository{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// Published until browsing ends, since there is no sign of its subscription.
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			publish("-t", "pm200/power", "-m", "1830.5")
			publish("-t", "other/state", "-m", "1")
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	topics, truncated, err := pool.BrowseMQTT(ctx, broker, "pm200/#", &aid.Property{})
	close(stop)
	<-stopped
	if err != nil || truncated {
		t.Fatal(err, truncated)
	}
	want := []endpoint.Topic{
		{Topic: "pm200/power", Href: "/pm200/power", Type: "number"},
		{Topic: "pm200/state", Href: "/pm200/state", Type: "string", ContentType: "text/plain"},
	}
	if !reflect.DeepEqual(topics, want) {
		t.Errorf("got %+v, want %+v", topics, want)
	}
}
