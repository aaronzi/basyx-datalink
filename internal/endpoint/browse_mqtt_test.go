// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// TestBrowseMQTT: browsing lists each topic it got a message on once, by
// name, with the type its payloads agree on and the content type the form
// needs, and a property made of them reads the topic and its payloads.
func TestBrowseMQTT(t *testing.T) {
	mqttListen = 200 * time.Millisecond
	t.Cleanup(func() { mqttListen = 5 * time.Second })
	b := mqtttest.New(t, "")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{}, quiet)
	type message struct{ topic, payload, contentType string }
	messages := []message{
		{"pm200/power", "1830.5", ""},
		{"pm200/count", "3", ""}, {"pm200/count", "4", ""},
		{"pm200/mixed", "3", ""}, {"pm200/mixed", "3.5", ""},
		{"pm200/whole", "21.0", ""},    // a number that happened to be whole
		{"pm200/state", "running", ""}, // not JSON
		{"pm200/label", "running", "text/plain"},
		{"pm200/info", `{"serial":"a1"}`, ""},
		{"pm200/varies", "true", ""}, {"pm200/varies", `"on"`, ""},
		{"pm200/image", "\x89PNG", "image/png"},
		{"pm200//slash", "1", ""},  // an empty level
		{"pm200/dev:1/x", "1", ""}, // looks like a URL scheme on its own
	}
	go func() {
		<-b.Subscribed // not await, which may call t.Fatal outside the test goroutine
		for _, m := range messages {
			b.PublishAs(m.topic, m.payload, m.contentType)
		}
		b.Publish("/plant/temp", "1") // outside the filter, but this broker sends what it is told
		b.Publish("dev:1/x", "1")
	}()
	topics, truncated, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "pm200/#", &aid.Property{})
	if err != nil || truncated {
		t.Fatal(err, truncated)
	}
	want := []Topic{
		{Topic: "/plant/temp", Href: "//plant/temp", Type: "integer"},
		{Topic: "dev:1/x", Href: "/dev:1/x", Type: "integer"},
		{Topic: "pm200//slash", Href: "/pm200//slash", Type: "integer"},
		{Topic: "pm200/count", Href: "/pm200/count", Type: "integer"},
		{Topic: "pm200/dev:1/x", Href: "/pm200/dev:1/x", Type: "integer"},
		{Topic: "pm200/image", Href: "/pm200/image", ContentType: "image/png"},
		{Topic: "pm200/info", Href: "/pm200/info", Type: "object"},
		{Topic: "pm200/label", Href: "/pm200/label", Type: "string", ContentType: "text/plain"},
		{Topic: "pm200/mixed", Href: "/pm200/mixed", Type: "number"},
		{Topic: "pm200/power", Href: "/pm200/power", Type: "number"},
		{Topic: "pm200/state", Href: "/pm200/state", Type: "string", ContentType: "text/plain"},
		{Topic: "pm200/varies", Href: "/pm200/varies"},
		{Topic: "pm200/whole", Href: "/pm200/whole", Type: "number"},
	}
	if !reflect.DeepEqual(topics, want) {
		t.Errorf("got %+v\nwant %+v", topics, want)
	}
	// A property with the suggestions reads the topic, and each payload sent.
	read := append(slices.Clone(messages), message{"/plant/temp", "1", ""}, message{"pm200/whole", "21.5", ""})
	for _, topic := range topics {
		if got, err := aid.MQTTTopic("mqtt://"+b.Addr, topic.Href); got != topic.Topic || err != nil {
			t.Errorf("%s: href %q reads %q, %v", topic.Topic, topic.Href, got, err)
		}
		for _, m := range read {
			if m.topic != topic.Topic || topic.Type == "" {
				continue
			}
			if _, err := Decode(topic.ContentType, topic.Type, nil, []byte(m.payload)); err != nil {
				t.Errorf("%s: %q as %s: %v", topic.Topic, m.payload, topic.Type, err)
			}
		}
	}

	// At most maxBrowse topics.
	maxBrowse = 2
	t.Cleanup(func() { maxBrowse = 1000 })
	go func() {
		<-b.Subscribed
		for i := range 3 {
			b.Publish(fmt.Sprintf("t/%d", i), "1")
		}
	}()
	if topics, truncated, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "#", &aid.Property{}); err != nil || !truncated || len(topics) != 2 {
		t.Errorf("%d topics, truncated %t, %v", len(topics), truncated, err)
	}
}

func TestBrowseMQTTRefused(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	local := netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}})

	b := mqtttest.New(t, "secret/#")
	pool := NewPool(local, secrets.Store{}, aasclient.Repository{}, quiet)
	if _, _, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "secret/#", &aid.Property{}); err == nil || !strings.Contains(err.Error(), "subscribe") {
		t.Errorf("refused subscription: %v", err)
	}
	b.RequirePassword("p")
	if _, _, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "#", &aid.Property{}); err == nil || !strings.Contains(err.Error(), "0x86") {
		t.Errorf("refused connection: %v", err)
	}
	// A broker that hangs up while browsing listens is an error, not an
	// empty list.
	b = mqtttest.New(t, "")
	go func() {
		<-b.Subscribed
		b.Drop()
	}()
	start := time.Now()
	if _, _, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "#", &aid.Property{}); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("hung up: %v after %s", err, time.Since(start))
	}
	outside := NewPool(netguard.New(nil), secrets.Store{}, aasclient.Repository{}, quiet)
	if _, _, err := outside.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "#", &aid.Property{}); !errors.Is(err, netguard.ErrDenied) {
		t.Errorf("outside the allowlist: %v", err)
	}
}

// TestBrowseMQTTFlood: a broker that sends more than browsing reads ends
// neither in memory nor past the listening: paho holds a few messages and
// browsing drops those left at the end.
func TestBrowseMQTTFlood(t *testing.T) {
	mqttListen = 300 * time.Millisecond
	t.Cleanup(func() { mqttListen = 5 * time.Second })
	b := mqtttest.New(t, "")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{}, quiet)
	stop := make(chan struct{})
	sent := make(chan int)
	go func() {
		<-b.Subscribed
		// Each topic once with a small message, so that all of them are
		// seen however slowly the large ones go, as under the race detector.
		for i := range 10 {
			b.Publish(fmt.Sprintf("flood/%d", i), `"x"`)
		}
		payload := `"` + strings.Repeat("x", 256<<10) + `"`
		n := 0
		for ; ; n++ {
			select {
			case <-stop:
				sent <- n
				return
			default:
				b.Publish(fmt.Sprintf("flood/%d", n%10), payload) // blocks while DataLink does not read; fails once it hung up
			}
		}
	}()
	start := time.Now()
	topics, _, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "#", &aid.Property{})
	took := time.Since(start)
	close(stop)
	n := <-sent
	if err != nil || len(topics) != 10 {
		t.Fatalf("%d topics, %v", len(topics), err)
	}
	if took > mqttListen+time.Second {
		t.Errorf("took %s after %d messages", took, n)
	}
}

// TestBrowseMQTTLogin: a browse sends the credential bound to the
// interface's basic scheme, only toward the binding's origin.
func TestBrowseMQTTLogin(t *testing.T) {
	mqttListen = 200 * time.Millisecond
	t.Cleanup(func() { mqttListen = 5 * time.Second })
	b, other := mqtttest.New(t, ""), mqtttest.New(t, "")
	b.RequireLogin("datalink", "secret")
	t.Setenv("BROKER_USER", "datalink")
	t.Setenv("BROKER_PASSWORD", "secret")
	store := secrets.Store{{AID: "urn:aid", Interface: "InterfaceMQTT", Scheme: "basic_sc", Origin: "mqtt://" + b.Addr,
		Username: secrets.Secret{Env: "BROKER_USER"}, Password: secrets.Secret{Env: "BROKER_PASSWORD"}}}
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	itf := &aid.Property{AIDSubmodelID: "urn:aid", Interface: "InterfaceMQTT", Security: map[string]string{"basic_sc": "basic"}}
	go func() {
		<-b.Subscribed
		b.Publish("pm200/power", "1830.5")
	}()
	if topics, _, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "#", itf); err != nil || len(topics) != 1 {
		t.Fatalf("with the credential: %+v, %v", topics, err)
	}
	if _, _, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: b.Addr}, "#", &aid.Property{}); err == nil {
		t.Error("the broker took a browse without the credential")
	}
	// A broker that takes anyone does not get the credential bound to another.
	if _, _, err := pool.BrowseMQTT(context.Background(), &url.URL{Scheme: "mqtt", Host: other.Addr}, "#", itf); err == nil ||
		!strings.Contains(err.Error(), "is bound to") || other.Connects() != 0 {
		t.Errorf("another broker: %v, %d connects", err, other.Connects())
	}
}
