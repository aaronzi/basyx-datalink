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

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/packets"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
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
	subscribes map[string]int
	password   string   // if set, CONNECTs with another one are refused
	passwords  []string // of every CONNECT
}

func (b *fakeBroker) count(topic string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subscribes[topic]
}

func newBroker(t *testing.T, refused string) *fakeBroker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	b := &fakeBroker{addr: ln.Addr().String(), refused: refused, subscribed: make(chan string, 16), subscribes: map[string]int{}}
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
			b.mu.Lock()
			b.passwords = append(b.passwords, string(p.Password))
			refuse := b.password != "" && string(p.Password) != b.password
			b.mu.Unlock()
			ack := packets.NewControlPacket(packets.CONNACK)
			if refuse {
				ack.Content.(*packets.Connack).ReasonCode = 0x86 // bad user name or password
				b.write(ack)
				_ = conn.Close()
				return
			}
			b.write(ack)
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
				b.mu.Lock()
				b.subscribes[s.Topic]++
				b.mu.Unlock()
				select {
				case b.subscribed <- s.Topic:
				default:
				}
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

func (b *fakeBroker) publish(topic, payload string) { b.publishAs(topic, payload, "") }

func (b *fakeBroker) publishAs(topic, payload, contentType string) {
	cp := packets.NewControlPacket(packets.PUBLISH)
	p := cp.Content.(*packets.Publish)
	p.Topic, p.Payload = topic, []byte(payload)
	if contentType != "" {
		p.Properties = &packets.Properties{ContentType: contentType}
	}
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
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{}, quiet)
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
	// Without a contentType in the AID, the message's own is used.
	state := make(chan delivery, 16)
	stateSource := source("pm200/state")
	stateSource.Device.Type = "string"
	stopState, err := pool.Subscribe(ctx, stateSource, func(v any, err error) { state <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	await(t, b.subscribed, "pm200/state")
	b.publishAs("pm200/state", "running", "text/plain")
	if d := receive(t, state); d.err != nil || d.value != "running" {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	b.publish("pm200/power", strings.Repeat("1", maxPayload+1))
	if d := receive(t, power); d.err == nil || !strings.Contains(d.err.Error(), "larger than") {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	stopState()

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

func TestOneRetryPerRefusedTopic(t *testing.T) {
	subscribeRetry = 50 * time.Millisecond
	t.Cleanup(func() { subscribeRetry = 30 * time.Second })
	b := newBroker(t, "pm200/refused")
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	stop, err := pool.Subscribe(context.Background(), plan.Source{ID: "x", Device: &aid.Property{
		Binding: aid.BindingMQTT, Base: "mqtt://" + b.addr, Href: "pm200/refused", Type: "number",
	}}, func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	await(t, b.subscribed, "pm200/refused")
	pool.mu.Lock()
	brk := pool.brokers[b.addr+"\x00"] // host and no user
	pool.mu.Unlock()
	if brk == nil {
		t.Fatalf("no connection to %s in %v", b.addr, pool.brokers)
	}
	for range 5 { // what five reconnections do
		brk.resubscribe(brk.cm)
	}
	before := b.count("pm200/refused")
	time.Sleep(500 * time.Millisecond)
	// One retry each 50ms gives about 10; one per reconnection about 60.
	if n := b.count("pm200/refused") - before; n > 20 {
		t.Fatalf("%d SUBSCRIBEs in 500ms", n)
	}
	stop()
	brk.mu.Lock()
	defer brk.mu.Unlock()
	if len(brk.retries) != 0 {
		t.Fatal("a retry is still pending")
	}
}

func TestCredentialIsReadOnEachConnect(t *testing.T) {
	reconnectBackoff = autopaho.NewConstantBackoff(20 * time.Millisecond)
	t.Cleanup(func() { reconnectBackoff = autopaho.DefaultExponentialBackoff() })
	t.Setenv("MQTT_USER", "meter")
	t.Setenv("MQTT_PASSWORD", "wrong")
	b := newBroker(t, "")
	b.password = "right"
	store := secrets.Store{{
		AID: "urn:aid", Interface: "InterfaceMQTT", Scheme: "basic_sc", Origin: "mqtt://" + b.addr,
		Username: secrets.Secret{Env: "MQTT_USER"}, Password: secrets.Secret{Env: "MQTT_PASSWORD"},
	}}
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	got := make(chan delivery, 16)
	stop, err := pool.Subscribe(context.Background(), plan.Source{ID: "x", Device: &aid.Property{
		AIDSubmodelID: "urn:aid", Interface: "InterfaceMQTT", Binding: aid.BindingMQTT, Base: "mqtt://" + b.addr,
		Href: "pm200/power", Type: "number", Security: map[string]string{"basic_sc": "basic"},
	}}, func(v any, err error) { got <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if d := receive(t, got); d.err == nil { // the refused connection
		t.Fatalf("got %v", d.value)
	}
	t.Setenv("MQTT_PASSWORD", "right") // corrected while DataLink runs
	await(t, b.subscribed, "pm200/power")
	b.publish("pm200/power", "1.5")
	for {
		if d := receive(t, got); d.value == 1.5 {
			break
		}
	}
}

func TestConnectionPerBinding(t *testing.T) {
	// The same user name in two AIDs, and nosec: one connection each, so that
	// each reads only its own binding's secret.
	t.Setenv("MQTT_USER", "meter")
	t.Setenv("MQTT_PASSWORD", "right")
	b := newBroker(t, "")
	store := secrets.Store{}
	for _, id := range []string{"urn:aid:a", "urn:aid:b"} {
		store = append(store, secrets.Binding{
			AID: id, Interface: "InterfaceMQTT", Scheme: "basic_sc", Origin: "mqtt://" + b.addr,
			Username: secrets.Secret{Env: "MQTT_USER"}, Password: secrets.Secret{Env: "MQTT_PASSWORD"},
		})
	}
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	for i, security := range []map[string]string{{"basic_sc": "basic"}, {"basic_sc": "basic"}, {"nosec_sc": "nosec"}} {
		stop, err := pool.Subscribe(context.Background(), plan.Source{ID: "x", Device: &aid.Property{
			AIDSubmodelID: []string{"urn:aid:a", "urn:aid:b", "urn:aid:a"}[i], Interface: "InterfaceMQTT", Binding: aid.BindingMQTT,
			Base: "mqtt://" + b.addr, Href: "pm200/power", Type: "number", Security: security,
		}}, func(any, error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.brokers) != 3 {
		t.Fatalf("got %d connections, want 3", len(pool.brokers))
	}
}
