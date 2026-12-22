// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"

	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
)

const topic = "basyx/submodelrepository/submodel/+"

func runMQTT(t *testing.T, b *mqtttest.Broker, password string) (chan Event, *atomic.Int32) {
	t.Helper()
	return runWith(t, &MQTT{Broker: &url.URL{Scheme: "mqtt", Host: b.Addr},
		Credential: func() (string, string, error) { return "datalink", password, nil }})
}

// runWith runs m with the topic prefix basyx and short delays.
func runWith(t *testing.T, m *MQTT) (chan Event, *atomic.Int32) {
	t.Helper()
	old := reconnectBackoff
	reconnectBackoff = autopaho.NewConstantBackoff(20 * time.Millisecond)
	t.Cleanup(func() { reconnectBackoff = old })
	got := make(chan Event, 16)
	var lost atomic.Int32
	m.TopicPrefix, m.Retry, m.Log = "basyx", 20*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx, func(e Event) { got <- e }, func() { lost.Add(1) }); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return got, &lost
}

func subscribed(t *testing.T, b *mqtttest.Broker) {
	t.Helper()
	select {
	case got := <-b.Subscribed:
		if got != topic {
			t.Fatalf("subscribed to %s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not subscribed")
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// basyxRecord is what BaSyx Go 1.1.6 publishes for a submodel.
func basyxRecord(id, change, subject string) string {
	return `{"specversion":"1.0","id":"` + id + `","type":"io.admin-shell.submodel.` + change + `.v1",
		"source":"http://basyx:8081/submodels","subject":"` + subject + `","time":"2026-12-11T09:00:00.000001Z",
		"datacontenttype":"application/json","dataschema":"https://example.com/metamodel-submodelChangeEvent.v1.schema.json",
		"data":{"submodelId":"` + subject + `","globalAssetIds":["urn:asset"],
		"semanticId":{"type":"ExternalReference","keys":[{"type":"GlobalReference","value":"urn:aimc"}]}}}`
}

// TestMQTT: the events of submodels arrive, others are dropped, and every
// subscription, also after a reconnection, signals that events may be
// missing.
func TestMQTT(t *testing.T) {
	b := mqtttest.New(t, "")
	b.RequirePassword("secret")
	got, lost := runMQTT(t, b, "secret")
	subscribed(t, b)
	eventually(t, "no lost after the subscription", func() bool { return lost.Load() == 1 })
	if q := b.QoS(topic); q != 1 {
		t.Fatalf("subscribed with QoS %d", q)
	}

	b.Publish("basyx/aasrepository/aas/updated", `{"id":"1","type":"io.admin-shell.aas.updated.v1","subject":"urn:aas"}`)
	b.Publish("basyx/submodelrepository/submodel/updated", `not json`)
	b.Publish("basyx/submodelrepository/submodel/updated", `{"id":"","type":"io.admin-shell.submodel.updated.v1","subject":"urn:sm"}`)
	for i, change := range []string{"created", "updated", "deleted"} {
		id := string(rune('a' + i))
		b.Publish("basyx/submodelrepository/submodel/"+change, basyxRecord(id, change, "urn:sm"))
		select {
		case e := <-got:
			if e != (Event{ID: id, Type: "io.admin-shell.submodel." + change + ".v1", Subject: "urn:sm", SemanticID: "urn:aimc",
				Time: time.Date(2026, 12, 11, 9, 0, 0, 1000, time.UTC)}) {
				t.Fatalf("got %+v", e)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no event")
		}
	}
	select {
	case e := <-got:
		t.Fatalf("also %+v", e)
	case <-time.After(50 * time.Millisecond):
	}

	b.Drop()
	subscribed(t, b)
	eventually(t, "no lost after the reconnection", func() bool { return lost.Load() == 2 })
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

// TestMQTTRestart: events arrive again after the broker was away.
func TestMQTTRestart(t *testing.T) {
	b := mqtttest.New(t, "")
	got, lost := runMQTT(t, b, "")
	subscribed(t, b)
	b.Stop()
	time.Sleep(200 * time.Millisecond) // several failed attempts
	b.Restart(t)
	subscribed(t, b)
	eventually(t, "no lost after the restart", func() bool { return lost.Load() == 2 })
	b.Publish("basyx/submodelrepository/submodel/updated", basyxRecord("a", "updated", "urn:sm"))
	select {
	case e := <-got:
		if e.ID != "a" {
			t.Fatalf("got %+v", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
	}
}

// TestMQTTRefused: a refused subscription is retried by one loop, also
// after reconnections, and signals once it is allowed.
func TestMQTTRefused(t *testing.T) {
	b := mqtttest.New(t, topic)
	_, lost := runMQTT(t, b, "")
	eventually(t, "not retried", func() bool { return b.Count(topic) >= 3 })
	for i := 2; i <= 6; i++ {
		b.Drop()
		eventually(t, "not connected again", func() bool { return b.Connects() == i })
	}
	before := b.Count(topic)
	time.Sleep(500 * time.Millisecond)
	// One retry each 20ms gives about 25; one loop per connection about 150.
	if n := b.Count(topic) - before; n > 60 {
		t.Fatalf("%d SUBSCRIBEs in 500ms", n)
	}
	if n := lost.Load(); n != 0 {
		t.Fatalf("lost %d times", n)
	}
	b.Refuse("")
	eventually(t, "no lost once allowed", func() bool { return lost.Load() == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := lost.Load(); n != 1 {
		t.Fatalf("lost %d times", n)
	}
}

// TestMQTTTLS: mqtts:// and tls:// connect over TLS and check the broker's
// certificate.
func TestMQTTTLS(t *testing.T) {
	for _, scheme := range []string{"mqtts", "tls"} {
		t.Run(scheme, func(t *testing.T) {
			b, pool := mqtttest.NewTLS(t, "", nil)
			_, lost := runWith(t, &MQTT{Broker: &url.URL{Scheme: scheme, Host: b.Addr}, RootCAs: pool})
			subscribed(t, b)
			eventually(t, "no lost after the subscription", func() bool { return lost.Load() == 1 })
		})
	}
	t.Run("unknown authority", func(t *testing.T) {
		b, _ := mqtttest.NewTLS(t, "", nil)
		runWith(t, &MQTT{Broker: &url.URL{Scheme: "mqtts", Host: b.Addr}})
		time.Sleep(300 * time.Millisecond) // about 15 attempts
		if n := b.Connects(); n != 0 {
			t.Fatalf("%d connections", n)
		}
	})
}

// TestMQTTCredential: a credential that can not be read yet stops the
// connection, and the next attempt reads it again.
func TestMQTTCredential(t *testing.T) {
	b := mqtttest.New(t, "")
	var calls atomic.Int32
	runWith(t, &MQTT{Broker: &url.URL{Scheme: "mqtt", Host: b.Addr},
		Credential: func() (string, string, error) {
			if calls.Add(1) < 3 {
				return "", "", errors.New("the secret file is missing")
			}
			return "datalink", "secret", nil
		}})
	subscribed(t, b)
	if n := calls.Load(); n < 3 {
		t.Fatalf("connected after %d reads", n)
	}
	if n := b.Connects(); n != 1 {
		t.Fatalf("%d connections", n)
	}
}

// TestParse: the structured CloudEvents of all brokers.
func TestParse(t *testing.T) {
	e, ok, err := parse([]byte(`{"specversion":"1.0","id":"e1","type":"` + SubmodelUpdated + `","subject":"urn:sm",` +
		`"time":"2026-12-15T08:30:00.25Z","datacontenttype":"application/json","data":{"semanticId":{"keys":[{"value":"urn:aimc"}]}}}`))
	if err != nil || !ok || e != (Event{ID: "e1", Type: SubmodelUpdated, Subject: "urn:sm", SemanticID: "urn:aimc", Time: time.Date(2026, 12, 15, 8, 30, 0, 250e6, time.UTC)}) {
		t.Fatalf("got %+v, %v, %v", e, ok, err)
	}
	// A time that does not parse costs only the lag.
	if e, ok, err := parse([]byte(`{"id":"e1","type":"` + SubmodelUpdated + `","subject":"urn:sm","time":"yesterday"}`)); err != nil || !ok || !e.Time.IsZero() {
		t.Fatalf("a time that does not parse: %+v, %v, %v", e, ok, err)
	}
	if _, ok, err := parse([]byte(`{"id":"e2","type":"io.admin-shell.aas.created.v1","subject":"urn:aas"}`)); ok || err != nil {
		t.Fatalf("a shell event: %v, %v", ok, err)
	}
	for _, bad := range []string{`{`, `{"type":"` + SubmodelCreated + `","subject":"urn:sm"}`, `{"id":"e3","type":"` + SubmodelDeleted + `"}`} {
		if _, ok, err := parse([]byte(bad)); ok || err == nil {
			t.Fatalf("%s: %v, %v", bad, ok, err)
		}
	}
}
