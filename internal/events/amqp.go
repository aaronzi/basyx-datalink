// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net/url"
	"time"

	"github.com/Azure/go-amqp"
)

// AMQP receives the events from a queue to which BaSyx Go publishes over
// AMQP 1.0 (BASYX_EVENTING_SINKS=amqp). Consumers of one queue share its
// messages, so DataLink needs a queue of its own.
type AMQP struct {
	Broker   *url.URL       // amqp://, or amqps:// for TLS; with a port
	Address  string         // the source address, such as /queues/datalink.events
	HostName string         // the connection's hostname, such as vhost:basyx; the broker's host if empty
	RootCAs  *x509.CertPool // to check the broker's certificate; the system's if nil
	// ClientCertificate gives DataLink's client certificate to a broker that
	// asks for one (mTLS); none if nil.
	ClientCertificate func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	// Credential gives the user name and password for SASL PLAIN, read at
	// each connection so that a rotated secret is used on the next one.
	// Without a user name, no SASL is used.
	Credential func() (user, password string, err error)
	Log        *slog.Logger
	Retry      time.Duration // between attempts to connect; 10s if zero
}

// Run delivers the events until ctx is done. An event can be delivered
// twice. lost is called once the receiver is attached, at every
// connection: messages that did not wait in a durable queue are missing.
// deliver may block; the broker sends no more than the receiver's credit
// meanwhile.
func (a *AMQP) Run(ctx context.Context, deliver func(Event), lost func()) {
	retry := a.Retry
	if retry == 0 {
		retry = 10 * time.Second
	}
	for {
		err := a.receive(ctx, deliver, lost)
		if ctx.Err() != nil {
			return
		}
		a.Log.Warn("receiving the events over AMQP failed", "broker", a.Broker.Host, "address", a.Address,
			"error", err, "retry", retry.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// receive connects, attaches and delivers until the connection fails.
func (a *AMQP) receive(ctx context.Context, deliver func(Event), lost func()) error {
	opts := &amqp.ConnOptions{HostName: a.HostName}
	if a.Credential != nil {
		user, password, err := a.Credential()
		if err != nil {
			return err
		}
		if user != "" {
			opts.SASLType = amqp.SASLTypePlain(user, password)
		}
	}
	if a.Broker.Scheme == "amqps" {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: a.Broker.Hostname(), RootCAs: a.RootCAs,
			GetClientCertificate: a.ClientCertificate}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := amqp.Dial(cctx, a.Broker.String(), opts)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession(cctx, nil)
	if err != nil {
		return err
	}
	// The credit bounds the memory: 10 messages of at most the broker's
	// maximum size (16 MiB in RabbitMQ) are held at a time.
	receiver, err := session.NewReceiver(cctx, a.Address, &amqp.ReceiverOptions{Credit: 10})
	if err != nil {
		return err
	}
	a.Log.Info("following the events", "broker", a.Broker.Host, "address", a.Address)
	lost()
	for {
		msg, err := receiver.Receive(ctx, nil)
		if err != nil {
			return err
		}
		e, ok, err := parse(msg.GetData())
		if err != nil {
			a.Log.Warn("an AMQP message is no event", "address", a.Address, "error", err)
			// A broker may dead-letter it; it would not parse the next time either.
			err = receiver.RejectMessage(ctx, msg, nil)
		} else {
			if ok {
				deliver(e)
			}
			err = receiver.AcceptMessage(ctx, msg)
		}
		if err != nil {
			return err
		}
	}
}
