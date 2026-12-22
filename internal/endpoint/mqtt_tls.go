// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/url"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// tlsHandshake limits a handshake, since autopaho does not limit
// AttemptConnection. A variable for tests.
var tlsHandshake = 10 * time.Second

// MQTTSecurity is what mqtts brokers are checked against and shown.
type MQTTSecurity struct {
	RootCAs *x509.CertPool // the system's if nil
	// ClientCertificates are for brokers that ask for one, by secrets.Origin,
	// so that an AID can not choose who sees them.
	ClientCertificates map[string]func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
}

// dialMQTT connects to a broker through the allowlist, with TLS for mqtts.
func (p *Pool) dialMQTT(ctx context.Context, broker *url.URL) (net.Conn, error) {
	conn, err := p.guard.DialContext(ctx, "tcp", broker.Host)
	if err != nil || broker.Scheme != "mqtts" {
		return conn, err
	}
	ctx, cancel := context.WithTimeout(ctx, tlsHandshake)
	defer cancel()
	secured := tls.Client(conn, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: broker.Hostname(), RootCAs: p.MQTTSecurity.RootCAs,
		GetClientCertificate: p.MQTTSecurity.ClientCertificates[secrets.Origin(broker.String())]})
	if err := secured.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return secured, nil
}
