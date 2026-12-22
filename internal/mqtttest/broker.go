// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package mqtttest is a minimal MQTT 5 broker for tests.
package mqtttest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/packets"
)

// Broker serves one client at a time: it accepts every subscription and
// publication except to the refused topic, records the publications, and
// publishes what the test sends.
type Broker struct {
	Addr       string      // host:port
	Subscribed chan string // each subscribed topic, if there is room

	mu             sync.Mutex
	ln             net.Listener
	tls            *tls.Config // nil without TLS
	beforeUnsuback func([]string)
	refused        string
	conn           net.Conn
	connects       int
	subscribes     map[string]int
	qos            map[string]byte
	password       string // if set, CONNECTs with another one are refused
	username       string // likewise
	published      []Message
	pubcomp        byte // the reason code of PUBCOMPs
}

// Message is a publication of the client.
type Message struct {
	Topic, Payload, ContentType string
	QoS                         byte
	Retain                      bool
}

// Published gives the publications the broker took, in order.
func (b *Broker) Published() []Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.published)
}

// New starts a broker until the test ends.
func New(t testing.TB, refused string) *Broker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serve(t, ln, refused, nil)
}

// NewTLS starts a broker with TLS until the test ends. Its certificate is
// for 127.0.0.1, signed by the authority in the pool. With clients, it
// requires a client certificate that they signed.
func NewTLS(t testing.TB, refused string, clients *x509.CertPool) (*Broker, *x509.CertPool) {
	t.Helper()
	cert := SelfSigned(t)
	pool := x509.NewCertPool()
	pool.AddCert(cert.Leaf)
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	if clients != nil {
		cfg.ClientAuth, cfg.ClientCAs = tls.RequireAndVerifyClientCert, clients
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serve(t, ln, refused, cfg), pool
}

// SelfSigned makes a certificate for 127.0.0.1 that is its own authority,
// for servers and clients.
func SelfSigned(t testing.TB) tls.Certificate {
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

func serve(t testing.TB, ln net.Listener, refused string, cfg *tls.Config) *Broker {
	b := &Broker{Addr: ln.Addr().String(), tls: cfg, refused: refused, Subscribed: make(chan string, 16), subscribes: map[string]int{}, qos: map[string]byte{}}
	b.accept(t, ln)
	return b
}

func (b *Broker) accept(t testing.TB, ln net.Listener) {
	if b.tls != nil {
		ln = tls.NewListener(ln, b.tls)
	}
	t.Cleanup(func() { _ = ln.Close() })
	b.mu.Lock()
	b.ln = ln
	b.mu.Unlock()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
			b.mu.Lock()
			b.conn = conn
			b.mu.Unlock()
			go b.serve(conn)
		}
	}()
}

// Stop closes the client's connection and refuses new ones until Restart.
func (b *Broker) Stop() {
	b.mu.Lock()
	_ = b.ln.Close()
	b.mu.Unlock()
	b.Drop()
}

// Restart accepts connections at the same address again.
func (b *Broker) Restart(t testing.TB) {
	t.Helper()
	ln, err := net.Listen("tcp", b.Addr)
	if err != nil {
		t.Fatal(err)
	}
	b.accept(t, ln)
}

// BeforeUnsuback runs f before the broker acknowledges an unsubscribe.
func (b *Broker) BeforeUnsuback(f func([]string)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.beforeUnsuback = f
}

// RequirePassword refuses CONNECTs with another password.
func (b *Broker) RequirePassword(password string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.password = password
}

// RequireLogin refuses CONNECTs with another user name or password.
func (b *Broker) RequireLogin(username, password string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.username, b.password = username, password
}

// Refuse refuses subscriptions to the topic from now on; "" refuses none.
func (b *Broker) Refuse(topic string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refused = topic
}

// AnswerPubcomp answers PUBRELs with the reason code from now on.
func (b *Broker) AnswerPubcomp(code byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pubcomp = code
}

// Connects tells how many CONNECTs the broker accepted.
func (b *Broker) Connects() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connects
}

// QoS tells the QoS of the topic's last subscription.
func (b *Broker) QoS(topic string) byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.qos[topic]
}

// Count tells how often the topic was subscribed.
func (b *Broker) Count(topic string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subscribes[topic]
}

// Drop closes the client's connection.
func (b *Broker) Drop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil {
		_ = b.conn.Close()
	}
}

// Publish sends a message to the client.
func (b *Broker) Publish(topic, payload string) { b.PublishAs(topic, payload, "") }

// PublishAs sends a message with a content type to the client.
func (b *Broker) PublishAs(topic, payload, contentType string) {
	cp := packets.NewControlPacket(packets.PUBLISH)
	p := cp.Content.(*packets.Publish)
	p.Topic, p.Payload = topic, []byte(payload)
	if contentType != "" {
		p.Properties = &packets.Properties{ContentType: contentType}
	}
	b.write(cp)
}

func (b *Broker) write(cp *packets.ControlPacket) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = cp.WriteTo(b.conn)
}

func (b *Broker) serve(conn net.Conn) {
	// Answers go to the connection the packet came from, not to a newer one.
	reply := func(cp *packets.ControlPacket) {
		b.mu.Lock()
		defer b.mu.Unlock()
		_, _ = cp.WriteTo(conn)
	}
	for {
		cp, err := packets.ReadPacket(conn)
		if err != nil {
			return
		}
		switch p := cp.Content.(type) {
		case *packets.Connect:
			b.mu.Lock()
			refuse := (b.password != "" && string(p.Password) != b.password) || (b.username != "" && p.Username != b.username)
			if !refuse {
				b.connects++
			}
			b.mu.Unlock()
			ack := packets.NewControlPacket(packets.CONNACK)
			if refuse {
				ack.Content.(*packets.Connack).ReasonCode = 0x86 // bad user name or password
				reply(ack)
				_ = conn.Close()
				return
			}
			reply(ack)
		case *packets.Subscribe:
			ack := packets.NewControlPacket(packets.SUBACK)
			suback := ack.Content.(*packets.Suback)
			suback.PacketID = p.PacketID
			b.mu.Lock()
			for _, s := range p.Subscriptions {
				reason := s.QoS
				if s.Topic == b.refused {
					reason = 0x87 // not authorized
				}
				suback.Reasons = append(suback.Reasons, reason)
				b.subscribes[s.Topic]++
				b.qos[s.Topic] = s.QoS
			}
			b.mu.Unlock()
			reply(ack)
			for _, s := range p.Subscriptions {
				select {
				case b.Subscribed <- s.Topic:
				default:
				}
			}
		case *packets.Unsubscribe:
			b.mu.Lock()
			before := b.beforeUnsuback
			b.mu.Unlock()
			if before != nil {
				before(p.Topics)
			}
			ack := packets.NewControlPacket(packets.UNSUBACK)
			ack.Content.(*packets.Unsuback).PacketID = p.PacketID
			ack.Content.(*packets.Unsuback).Reasons = make([]byte, len(p.Topics))
			reply(ack)
		case *packets.Publish:
			b.mu.Lock()
			reason := byte(0)
			if p.Topic == b.refused {
				reason = 0x87 // not authorized
			} else {
				m := Message{Topic: p.Topic, Payload: string(p.Payload), QoS: p.QoS, Retain: p.Retain}
				if p.Properties != nil {
					m.ContentType = p.Properties.ContentType
				}
				b.published = append(b.published, m)
			}
			b.mu.Unlock()
			switch p.QoS {
			case 1:
				ack := packets.NewControlPacket(packets.PUBACK)
				ack.Content.(*packets.Puback).PacketID, ack.Content.(*packets.Puback).ReasonCode = p.PacketID, reason
				reply(ack)
			case 2:
				ack := packets.NewControlPacket(packets.PUBREC)
				ack.Content.(*packets.Pubrec).PacketID, ack.Content.(*packets.Pubrec).ReasonCode = p.PacketID, reason
				reply(ack)
			}
		case *packets.Pubrel:
			ack := packets.NewControlPacket(packets.PUBCOMP)
			b.mu.Lock()
			ack.Content.(*packets.Pubcomp).PacketID, ack.Content.(*packets.Pubcomp).ReasonCode = p.PacketID, b.pubcomp
			b.mu.Unlock()
			reply(ack)
		case *packets.Pingreq:
			reply(packets.NewControlPacket(packets.PINGRESP))
		case *packets.Disconnect:
			return
		}
	}
}
