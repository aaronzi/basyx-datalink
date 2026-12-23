// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

type delivery struct {
	value any
	err   error
}

func TestSubscribeMQTT(t *testing.T) {
	subscribeRetry = 20 * time.Millisecond
	t.Cleanup(func() { subscribeRetry = 30 * time.Second })
	b := mqtttest.New(t, "pm200/refused")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{}, quiet)
	source := func(topic string) plan.Source {
		return plan.Source{ID: topic, Device: &aid.Property{
			Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: topic, Type: "number",
		}}
	}
	ctx := context.Background()

	power := make(chan delivery, 16)
	powerSource := source("pm200/power")
	powerSource.Device.ContentType = "text/plain"
	stopPower, err := pool.SubscribeSamples(ctx, powerSource, func(v any, meta Metadata, err error) {
		if err == nil && (meta.ReceivedAt.IsZero() || meta.OPCUAMetadata != nil) {
			t.Errorf("plain MQTT: %+v", meta)
		}
		power <- delivery{v, err}
	})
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

	await(t, b.Subscribed, "pm200/power")
	b.Publish("pm200/power", "1830.5")
	if d := receive(t, power); d.err != nil || d.value != 1830.5 {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	// A refused subscription reaches its own plan only.
	if d := receive(t, refused); d.err == nil || !strings.Contains(d.err.Error(), "pm200/refused") {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	await(t, b.Subscribed, "pm200/refused") // tried again
	if d := receive(t, refused); d.err == nil {
		t.Fatalf("got %v", d.value)
	}
	b.Publish("pm200/power", "1831")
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
	await(t, b.Subscribed, "pm200/state")
	b.PublishAs("pm200/state", "running", "text/plain")
	if d := receive(t, state); d.err != nil || d.value != "running" {
		t.Fatalf("got %v, %v", d.value, d.err)
	}
	b.Publish("pm200/power", strings.Repeat("1", maxPayload+1))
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
	b := mqtttest.New(t, "pm200/refused")
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	stop, err := pool.Subscribe(context.Background(), plan.Source{ID: "x", Device: &aid.Property{
		Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "pm200/refused", Type: "number",
	}}, func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	await(t, b.Subscribed, "pm200/refused")
	pool.mu.Lock()
	brk := pool.brokers[b.Addr+"\x00"] // host and no user
	pool.mu.Unlock()
	if brk == nil {
		t.Fatalf("no connection to %s in %v", b.Addr, pool.brokers)
	}
	for range 5 { // what five reconnections do
		brk.resubscribe(brk.cm)
	}
	before := b.Count("pm200/refused")
	time.Sleep(500 * time.Millisecond)
	// One retry each 50ms gives about 10; one per reconnection about 60.
	if n := b.Count("pm200/refused") - before; n > 20 {
		t.Fatalf("%d SUBSCRIBEs in 500ms", n)
	}
	stop()
	brk.mu.Lock()
	defer brk.mu.Unlock()
	if len(brk.retries) != 0 {
		t.Fatal("a retry is still pending")
	}
}

// TestReconnectBackoff: the delay stays short however long the broker is
// away, and varies, so that replicas do not reconnect at the same moment.
func TestReconnectBackoff(t *testing.T) {
	seen := map[time.Duration]bool{}
	for attempt := 1; attempt <= 1000; attempt++ {
		d := reconnectBackoff(attempt)
		if d < time.Second || d > 5*time.Second {
			t.Fatalf("attempt %d waits %s", attempt, d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatal("every delay is the same")
	}
}

// TestBrokerRestart: a source gets values again after the broker was away.
func TestBrokerRestart(t *testing.T) {
	old := reconnectBackoff
	reconnectBackoff = autopaho.NewConstantBackoff(20 * time.Millisecond)
	t.Cleanup(func() { reconnectBackoff = old })
	for _, scheme := range []string{"mqtt", "mqtts"} {
		t.Run(scheme, func(t *testing.T) { restart(t, scheme) })
	}
}

func restart(t *testing.T, scheme string) {
	pool := localPool()
	b := mqtttest.New(t, "")
	if scheme == "mqtts" {
		b, pool.MQTTSecurity.RootCAs = mqtttest.NewTLS(t, "", nil)
	}
	got := make(chan delivery, 64)
	stop, err := pool.Subscribe(t.Context(), plan.Source{Device: &aid.Property{
		Binding: aid.BindingMQTT, Base: scheme + "://" + b.Addr, Href: "pm200/power", Type: "number",
	}}, func(v any, err error) { got <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	await(t, b.Subscribed, "pm200/power")
	b.Stop()
	for range 3 { // failed attempts
		if d := receive(t, got); d.err == nil {
			t.Fatalf("got %v", d.value)
		}
	}
	b.Restart(t)
	await(t, b.Subscribed, "pm200/power")
	b.Publish("pm200/power", "1.5")
	for {
		if d := receive(t, got); d.value == 1.5 {
			break
		}
	}
}

// TestLoginInBaseStaysOut: an error does not show a login that an AID has
// in its base.
func TestLoginInBaseStaysOut(t *testing.T) {
	for _, scheme := range []string{"mqtt", "mqtts"} {
		pool := localPool()
		got := make(chan delivery, 16)
		stop, err := pool.Subscribe(t.Context(), plan.Source{Device: &aid.Property{
			Binding: aid.BindingMQTT, Base: scheme + "://meter:hunter2@127.0.0.1:1", Href: "pm200/power", Type: "number",
		}}, func(v any, err error) { got <- delivery{v, err} })
		if err != nil {
			t.Fatal(err)
		}
		if d := receive(t, got); d.err == nil || strings.Contains(d.err.Error(), "hunter2") {
			t.Errorf("%s: %v", scheme, d.err)
		}
		stop()
	}
}

func TestCredentialIsReadOnEachConnect(t *testing.T) {
	old := reconnectBackoff
	reconnectBackoff = autopaho.NewConstantBackoff(20 * time.Millisecond)
	t.Cleanup(func() { reconnectBackoff = old })
	t.Setenv("MQTT_USER", "meter")
	t.Setenv("MQTT_PASSWORD", "wrong")
	b := mqtttest.New(t, "")
	b.RequirePassword("right")
	store := secrets.Store{{
		AID: "urn:aid", Interface: "InterfaceMQTT", Scheme: "basic_sc", Origin: "mqtt://" + b.Addr,
		Username: secrets.Secret{Env: "MQTT_USER"}, Password: secrets.Secret{Env: "MQTT_PASSWORD"},
	}}
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	got := make(chan delivery, 16)
	stop, err := pool.Subscribe(context.Background(), plan.Source{ID: "x", Device: &aid.Property{
		AIDSubmodelID: "urn:aid", Interface: "InterfaceMQTT", Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr,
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
	await(t, b.Subscribed, "pm200/power")
	b.Publish("pm200/power", "1.5")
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
	b := mqtttest.New(t, "")
	store := secrets.Store{}
	for _, id := range []string{"urn:aid:a", "urn:aid:b"} {
		store = append(store, secrets.Binding{
			AID: id, Interface: "InterfaceMQTT", Scheme: "basic_sc", Origin: "mqtt://" + b.Addr,
			Username: secrets.Secret{Env: "MQTT_USER"}, Password: secrets.Secret{Env: "MQTT_PASSWORD"},
		})
	}
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	for i, security := range []map[string]string{{"basic_sc": "basic"}, {"basic_sc": "basic"}, {"nosec_sc": "nosec"}} {
		stop, err := pool.Subscribe(context.Background(), plan.Source{ID: "x", Device: &aid.Property{
			AIDSubmodelID: []string{"urn:aid:a", "urn:aid:b", "urn:aid:a"}[i], Interface: "InterfaceMQTT", Binding: aid.BindingMQTT,
			Base: "mqtt://" + b.Addr, Href: "pm200/power", Type: "number", Security: security,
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
