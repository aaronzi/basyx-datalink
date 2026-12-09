// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse/paho.golang/packets"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// fakeBroker is a minimal MQTT 5 broker for one client: it accepts every
// subscription except to refused, and publishes what the test sends.
type fakeBroker struct {
	addr       string
	refused    string
	mu         sync.Mutex
	conn       net.Conn
	subscribed chan string
}

func newBroker(t *testing.T, refused string) *fakeBroker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	b := &fakeBroker{addr: ln.Addr().String(), refused: refused, subscribed: make(chan string, 16)}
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
	return b
}

func (b *fakeBroker) write(cp *packets.ControlPacket) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = cp.WriteTo(b.conn)
}

func (b *fakeBroker) serve(conn net.Conn) {
	for {
		cp, err := packets.ReadPacket(conn)
		if err != nil {
			return
		}
		switch p := cp.Content.(type) {
		case *packets.Connect:
			b.write(packets.NewControlPacket(packets.CONNACK))
		case *packets.Subscribe:
			ack := packets.NewControlPacket(packets.SUBACK)
			suback := ack.Content.(*packets.Suback)
			suback.PacketID = p.PacketID
			for _, s := range p.Subscriptions {
				reason := s.QoS
				if s.Topic == b.refused {
					reason = 0x87 // not authorized
				}
				suback.Reasons = append(suback.Reasons, reason)
			}
			b.write(ack)
			for _, s := range p.Subscriptions {
				b.subscribed <- s.Topic
			}
		case *packets.Unsubscribe:
			ack := packets.NewControlPacket(packets.UNSUBACK)
			ack.Content.(*packets.Unsuback).PacketID = p.PacketID
			ack.Content.(*packets.Unsuback).Reasons = make([]byte, len(p.Topics))
			b.write(ack)
		case *packets.Pingreq:
			b.write(packets.NewControlPacket(packets.PINGRESP))
		case *packets.Disconnect:
			return
		}
	}
}

func (b *fakeBroker) publish(topic, payload string) {
	cp := packets.NewControlPacket(packets.PUBLISH)
	p := cp.Content.(*packets.Publish)
	p.Topic, p.Payload = topic, []byte(payload)
	b.write(cp)
}

type delivery struct {
	value any
	err   error
}

func TestSubscribeMQTT(t *testing.T) {
	subscribeRetry = 20 * time.Millisecond
	t.Cleanup(func() { subscribeRetry = 30 * time.Second })
	b := newBroker(t, "pm200/refused")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, client.Server{}, quiet)
	source := func(topic string) plan.Source {
		return plan.Source{ID: topic, Device: &aid.Property{
			Binding: aid.BindingMQTT, Base: "mqtt://" + b.addr, Href: topic, Type: "number",
		}}
	}
	ctx := context.Background()

	power := make(chan delivery, 16)
	stopPower, err := pool.Subscribe(ctx, source("pm200/power"), func(v any, err error) { power <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	refused := make(chan delivery, 16)
	stopRefused, err := pool.Subscribe(ctx, source("pm200/refused"), func(v any, err error) { refused <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	if len(pool.brokers) != 1 {
		t.Fatalf("%d connections, want one shared", len(pool.brokers))
	}

	await(t, b.subscribed, "pm200/power")
	b.publish("pm200/power", "1830.5")
	if d := receive(t, power); d.err != nil || d.value != 1830.5 {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	// A refused subscription reaches its own plan only.
	if d := receive(t, refused); d.err == nil || !strings.Contains(d.err.Error(), "pm200/refused") {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	await(t, b.subscribed, "pm200/refused") // tried again
	if d := receive(t, refused); d.err == nil {
		t.Fatalf("got %v", d.value)
	}
	b.publish("pm200/power", "1831")
	if d := receive(t, power); d.err != nil || d.value != 1831.0 {
		t.Fatalf("got %v, %v", d.value, d.err)
	}

	stopRefused()
	stopPower()
	if len(pool.brokers) != 0 {
		t.Fatal("the connection was not closed with its last subscription")
	}
}

func await(t *testing.T, topics chan string, topic string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case got := <-topics:
			if got == topic {
				return
			}
		case <-timeout:
			t.Fatalf("no subscription to %s", topic)
		}
	}
}

func receive(t *testing.T, c chan delivery) delivery {
	t.Helper()
	select {
	case d := <-c:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("nothing delivered")
		return delivery{}
	}
}
