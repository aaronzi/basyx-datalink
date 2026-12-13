// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
)

// TestClientCertificateEachConnection: every broker client asks for the
// client certificate again at each connection, so a renewed certificate is
// shown after the next reconnect without a restart.
func TestClientCertificateEachConnection(t *testing.T) {
	server := selfSigned(t)
	roots := x509.NewCertPool()
	roots.AddCert(server.Leaf)
	client := selfSigned(t)
	reconnectBackoff = autopaho.NewConstantBackoff(20 * time.Millisecond)
	t.Cleanup(func() { reconnectBackoff = autopaho.DefaultExponentialBackoff() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	for name, run := range map[string]func(ctx context.Context, addr string, cert func(*tls.CertificateRequestInfo) (*tls.Certificate, error)){
		"mqtt": func(ctx context.Context, addr string, cert func(*tls.CertificateRequestInfo) (*tls.Certificate, error)) {
			m := &MQTT{Broker: &url.URL{Scheme: "mqtts", Host: addr}, RootCAs: roots, ClientCertificate: cert, Log: log, Retry: 20 * time.Millisecond}
			m.Run(ctx, func(Event) {}, func() {})
		},
		"amqp": func(ctx context.Context, addr string, cert func(*tls.CertificateRequestInfo) (*tls.Certificate, error)) {
			a := &AMQP{Broker: &url.URL{Scheme: "amqps", Host: addr}, Address: "/queues/q", RootCAs: roots, ClientCertificate: cert, Log: log, Retry: 20 * time.Millisecond}
			a.Run(ctx, func(Event) {}, func() {})
		},
		"kafka": func(ctx context.Context, addr string, cert func(*tls.CertificateRequestInfo) (*tls.Certificate, error)) {
			k := &Kafka{Brokers: []string{addr}, Topic: "t", TLS: true, RootCAs: roots, ClientCertificate: cert, Log: log}
			k.Run(ctx, time.Now(), func(Event) {}, func() {})
		},
	} {
		t.Run(name, func(t *testing.T) {
			// A broker that takes the client certificate and hangs up.
			var shown atomic.Int32
			l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAnyClientCert})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = l.Close() })
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					if c.(*tls.Conn).Handshake() == nil && len(c.(*tls.Conn).ConnectionState().PeerCertificates) == 1 {
						shown.Add(1)
					}
					_ = c.Close()
				}
			}()
			var asked atomic.Int32
			cert := func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { asked.Add(1); return &client, nil }
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { run(ctx, l.Addr().String(), cert); close(done) }()
			defer func() { cancel(); <-done }()
			deadline := time.Now().Add(10 * time.Second)
			for shown.Load() < 2 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if s, a := shown.Load(), asked.Load(); s < 2 || a < s {
				t.Errorf("%d connections with a client certificate, asked %d times", s, a)
			}
		})
	}
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}
