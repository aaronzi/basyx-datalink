// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

type clientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error)

func quickly(t *testing.T) {
	backoff, listen := reconnectBackoff, mqttListen
	reconnectBackoff, mqttListen = autopaho.NewConstantBackoff(20*time.Millisecond), 200*time.Millisecond
	t.Cleanup(func() { reconnectBackoff, mqttListen = backoff, listen })
}

// TestMQTTS: sources, sinks, Sparkplug B and browsing over TLS.
func TestMQTTS(t *testing.T) {
	quickly(t)
	client := mqtttest.SelfSigned(t)
	clients := x509.NewCertPool()
	clients.AddCert(client.Leaf)
	b, roots := mqtttest.NewTLS(t, "", clients)
	pool := localPool()
	defer pool.Close()
	pool.MQTTSecurity = MQTTSecurity{RootCAs: roots, ClientCertificates: map[string]clientCertificate{
		"mqtts://" + b.Addr: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &client, nil },
	}}
	d := &aid.Property{Binding: aid.BindingMQTT, Base: "mqtts://" + b.Addr, Href: "pm200/power", Type: "number", QoS: 1}
	got := make(chan delivery, 16)
	stop, err := pool.Subscribe(t.Context(), plan.Source{Device: d}, func(v any, err error) { got <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	await(t, b.Subscribed, "pm200/power")
	b.Publish("pm200/power", "1.5")
	if d := receive(t, got); d.err != nil || d.value != 1.5 {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	stop()

	if _, o := write(t, pool, d, 2.5); o.Result != Written {
		t.Errorf("write: %+v", o)
	}
	command := *d
	command.Href, command.QoS, command.SparkplugMetric, command.ContentType = "spBv1.0/plant/DCMD/edge/boiler", 0, "T", "application/vnd.sparkplug.b"
	if _, o := write(t, pool, &command, 2.5); o.Result != Sent {
		t.Errorf("command: %+v", o)
	}

	broker, err := aid.MQTTBroker(d.Base)
	if err != nil {
		t.Fatal(err)
	}
	go func() { <-b.Subscribed; b.Publish("pm200/power", "1.5") }()
	if topics, _, err := pool.BrowseMQTT(t.Context(), broker, "#", &aid.Property{}); err != nil || len(topics) != 1 {
		t.Errorf("browse: %v, %v", topics, err)
	}
}

// TestMQTTSRefused: DataLink sends nothing to a broker it can not verify,
// and a broker that needs a client certificate gets only its own.
func TestMQTTSRefused(t *testing.T) {
	quickly(t)
	client := mqtttest.SelfSigned(t)
	clients := x509.NewCertPool()
	clients.AddCert(client.Leaf)
	for _, c := range []struct {
		name, host, want string
		trusted, mutual  bool
	}{
		{"unknown authority", "127.0.0.1", "x509", false, false},
		{"wrong host name", "localhost", "x509", true, false},
		{"certificate of another broker", "127.0.0.1", "", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var required *x509.CertPool
			if c.mutual {
				required = clients
			}
			b, roots := mqtttest.NewTLS(t, "", required)
			_, port, _ := net.SplitHostPort(b.Addr)
			pool := localPool()
			defer pool.Close()
			pool.guard = netguard.New([]netguard.Entry{{Host: c.host}})
			if c.trusted {
				pool.MQTTSecurity.RootCAs = roots
			}
			asked := false
			pool.MQTTSecurity.ClientCertificates = map[string]clientCertificate{
				"mqtts://other.local:" + port: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { asked = true; return &client, nil },
			}
			d := &aid.Property{Binding: aid.BindingMQTT, Base: "mqtts://" + c.host + ":" + port, Href: "pm200/power", Type: "number"}
			got := make(chan delivery, 64)
			stop, err := pool.Subscribe(t.Context(), plan.Source{Device: d}, func(v any, err error) { got <- delivery{v, err} })
			if err != nil {
				t.Fatal(err)
			}
			if d := receive(t, got); d.err == nil || !strings.Contains(d.err.Error(), c.want) {
				t.Errorf("source: %v, %v", d.value, d.err)
			}
			stop()
			broker, _ := aid.MQTTBroker(d.Base)
			if _, _, err := pool.BrowseMQTT(t.Context(), broker, "#", &aid.Property{}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("browse: %v", err)
			}
			if b.Connects() != 0 || asked {
				t.Errorf("%d connects, certificate asked %v", b.Connects(), asked)
			}
		})
	}
}

// TestMQTTSCredential: a password bound to mqtts never goes to the same
// host without TLS, and the two do not share a connection.
func TestMQTTSCredential(t *testing.T) {
	b := mqtttest.New(t, "")
	t.Setenv("BROKER_USER", "datalink")
	t.Setenv("BROKER_PASSWORD", "secret")
	pool := localPool()
	defer pool.Close()
	pool.secrets = secrets.Store{{AID: "urn:aid", Interface: "I", Scheme: "basic_sc", Origin: "mqtts://" + b.Addr,
		Username: secrets.Secret{Env: "BROKER_USER"}, Password: secrets.Secret{Env: "BROKER_PASSWORD"}}}
	d := &aid.Property{AIDSubmodelID: "urn:aid", Interface: "I", Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "pm200/power", Type: "number",
		Security: map[string]string{"basic_sc": "basic"}}
	if _, err := pool.Subscribe(t.Context(), plan.Source{Device: d}, func(any, error) {}); err == nil || !strings.Contains(err.Error(), "is bound to") {
		t.Errorf("source: %v", err)
	}
	if _, o := write(t, pool, d, 1.0); o.Err == nil || !strings.Contains(o.Err.Error(), "is bound to") {
		t.Errorf("write: %+v", o)
	}
	plain, _ := aid.MQTTBroker(d.Base)
	if _, _, err := pool.BrowseMQTT(t.Context(), plain, "#", d); err == nil || !strings.Contains(err.Error(), "is bound to") {
		t.Errorf("browse: %v", err)
	}
	if b.Connects() != 0 {
		t.Errorf("%d connects", b.Connects())
	}
	secured, _ := aid.MQTTBroker("mqtts://" + b.Addr)
	if brokerKey(plain, d) == brokerKey(secured, d) {
		t.Error("one connection with and without TLS")
	}
}

// TestMQTTSSilentBroker: a broker that never answers the handshake does not
// hold up the next attempt.
func TestMQTTSSilentBroker(t *testing.T) {
	quickly(t)
	old := tlsHandshake
	tlsHandshake = 50 * time.Millisecond
	t.Cleanup(func() { tlsHandshake = old })
	l, err := net.Listen("tcp", "127.0.0.1:0") // the kernel accepts
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	pool := localPool()
	defer pool.Close()
	got := make(chan delivery, 64)
	stop, err := pool.Subscribe(t.Context(), plan.Source{Device: &aid.Property{Binding: aid.BindingMQTT, Base: "mqtts://" + l.Addr().String(), Href: "a", Type: "number"}},
		func(v any, err error) { got <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for range 2 {
		if d := receive(t, got); d.err == nil {
			t.Fatalf("got %v", d.value)
		}
	}
}
