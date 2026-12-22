// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// TestMQTTSBroker: a real broker that takes the client certificate as the
// login gets writes and gives values and topics, and refuses a DataLink
// without the certificate.
func TestMQTTSBroker(t *testing.T) {
	dir := t.TempDir()
	ca, cert, key := testCertificates(t, dir, "localhost")
	conf := filepath.Join(dir, "mosquitto.conf")
	if err := os.WriteFile(conf, []byte("listener 8883\ncafile /mosquitto/config/ca.pem\ncertfile /mosquitto/config/cert.pem\n"+
		"keyfile /mosquitto/config/key.pem\nrequire_certificate true\nuse_identity_as_username true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var files []testcontainers.ContainerFile
	for name, path := range map[string]string{"mosquitto.conf": conf, "ca.pem": ca, "cert.pem": cert, "key.pem": key} {
		files = append(files, testcontainers.ContainerFile{HostFilePath: path, ContainerFilePath: "/mosquitto/config/" + name, FileMode: 0o644})
	}
	m, err := testcontainers.Run(t.Context(), "eclipse-mosquitto:2", testcontainers.WithFiles(files...),
		testcontainers.WithExposedPorts("8883/tcp"), testcontainers.WithWaitStrategy(wait.ForListeningPort("8883/tcp")))
	testcontainers.CleanupContainer(t, m)
	if err != nil {
		t.Fatal(err)
	}
	base, err := m.PortEndpoint(t.Context(), "8883/tcp", "mqtts")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := func(certificates ...config.ClientCertificate) *endpoint.Pool {
		cfg := new(config.Config)
		cfg.Devices.MQTT.CA, cfg.Devices.MQTT.Certificates = ca, certificates
		p := endpoint.NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}, {Prefix: netip.MustParsePrefix("::1/128")}}),
			secrets.Store{}, aasclient.Repository{}, log)
		if p.MQTTSecurity, err = mqttSecurity(cfg, log); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	d := &aid.Property{Binding: aid.BindingMQTT, Base: base, Href: "pm200/setpoint", Type: "number", QoS: 1, Retain: true}
	broker, err := aid.MQTTBroker(base)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := pool().BrowseMQTT(t.Context(), broker, "#", &aid.Property{}); err == nil {
		t.Error("the broker took a client without a certificate")
	}

	p := pool(config.ClientCertificate{Origin: base, Certificate: cert, Key: key})
	r, err := p.Prepare(t.Context(), d, 21.5)
	if err != nil {
		t.Fatal(err)
	}
	if o := p.Send(t.Context(), d, r); o.Result != endpoint.Written {
		t.Fatalf("%+v", o)
	}
	got := make(chan any, 16)
	stop, err := p.Subscribe(t.Context(), plan.Source{Device: d}, func(v any, err error) {
		if err != nil {
			v = err
		}
		got <- v
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case v := <-got:
		if v != 21.5 {
			t.Errorf("got %v", v)
		}
	case <-time.After(10 * time.Second):
		t.Error("no retained value")
	}
	if topics, _, err := p.BrowseMQTT(t.Context(), broker, "#", &aid.Property{}); err != nil || len(topics) != 1 || topics[0].Topic != "pm200/setpoint" {
		t.Errorf("browsed %+v, %v", topics, err)
	}
}
