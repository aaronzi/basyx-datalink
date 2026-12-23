// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// Eclipse Tahu Python payloads. The alias-only updates omit datatype.
const (
	birth0 = "12100a01541000200a69000000000000f43f"
	data0  = "120b1000690000000000000240"
	birth9 = "12100a01541009200a690000000000000a40"
	data9  = "120b1009690000000000001140"
	named  = "120e0a0154200a690000000000001540"
)

func TestSparkplugBroker(t *testing.T) {
	old := reconnectBackoff
	reconnectBackoff = autopaho.NewConstantBackoff(20 * time.Millisecond)
	t.Cleanup(func() { reconnectBackoff = old })
	b := mqtttest.New(t, "")
	pool := localPool()
	topic := func(verb string) string {
		name := "spBv1.0/plant/" + verb + "/edge"
		if verb[0] == 'D' {
			name += "/boiler"
		}
		return name
	}
	d := &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: topic("DDATA"), SparkplugMetric: "T", Type: "number"}
	deliveries := make(chan delivery, 16)
	stop, err := pool.Subscribe(t.Context(), plan.Source{Device: d}, func(v any, err error) { deliveries <- delivery{v, err} })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	waitForTopics := func() {
		t.Helper()
		want := map[string]bool{}
		for _, verb := range []string{"NBIRTH", "NDEATH", "DBIRTH", "DDEATH", "DDATA"} {
			want[topic(verb)] = true
		}
		timeout := time.After(5 * time.Second)
		for len(want) > 0 {
			select {
			case name := <-b.Subscribed:
				if name == topic("DBIRTH") || name == topic("DDATA") {
					for _, verb := range []string{"NBIRTH", "NDEATH", "DDEATH"} {
						if want[topic(verb)] {
							t.Fatalf("%s subscribed before %s", name, verb)
						}
					}
				}
				delete(want, name)
			case <-timeout:
				t.Fatalf("missing subscriptions %v", want)
			}
		}
	}
	waitForTopics()
	publish := func(verb, wire string) {
		raw, err := hex.DecodeString(wire)
		if err != nil {
			t.Fatal(err)
		}
		b.Publish(topic(verb), string(raw))
	}
	check := func(value any) {
		t.Helper()
		got := receive(t, deliveries)
		if got.value != value || (got.err != nil) != (value == nil) {
			t.Fatalf("got %+v, want %v", got, value)
		}
	}
	publish("DDATA", named)
	check(5.25)
	publish("DBIRTH", birth0)
	check(1.25)
	publish("DDATA", data0)
	check(2.25)
	publish("DBIRTH", birth9)
	check(3.25)
	publish("DDATA", data0)
	publish("DDATA", data9)
	check(4.25)
	for _, verb := range []string{"DDEATH", "NDEATH", "NBIRTH"} {
		publish(verb, "")
		check(nil)
		publish("DDATA", named)
		publish("DBIRTH", birth0)
		check(1.25)
	}
	// A birth may have reassigned alias zero during the outage. Wait
	// for the new session's subscriptions, ignoring any old confirmations.
	for len(b.Subscribed) > 0 {
		<-b.Subscribed
	}
	b.Drop()
	check(nil)
	waitForTopics()
	publish("DDATA", data0)
	publish("DBIRTH", birth9)
	check(3.25)
	publish("DDATA", data9)
	check(4.25)

	// P and T both claim alias zero. Neither may update the source.
	publish("DBIRTH", birth0+"12050a01501000")
	check(nil)
	publish("DDATA", data0)
	publish("DBIRTH", birth9)
	check(3.25)
	publish("DBIRTH", birth9+"ff")
	check(nil)
	publish("DDATA", data0)
	publish("DBIRTH", birth9)
	check(3.25)
}

func TestSparkplugValues(t *testing.T) {
	for wire, want := range map[string]any{
		"200150ff01": -1.0, "200250ffff03": -1.0, "200350ffffffff0f": -1.0,
		"200458ffffffffffffffffff01": -1.0, "200550ff01": 255.0, "200650ffff03": 65535.0,
		"200750ffffffff0f": 4294967295.0, "20085801": 1.0, "2009650000c03f": 1.5,
		"200b7000": false, "200c7a00": "", "200e7a0141": "A", "200d5801": 1.0,
		"200150ffffffff0f": -1.0, "200250ffffffff0f": -1.0,
		"2001508002": nil, "200250808004": nil, "2003508080808010": nil,
		"2005508002": nil, "200650808004": nil, "2007508080808010": nil,
		"200b3801": nil, "200b": nil, "200b5001": nil, "200858ffffffffffffffffff01": nil,
	} {
		raw, err := hex.DecodeString(wire)
		if err != nil {
			t.Fatal(err)
		}
		m, err := parseMetric(raw)
		if err != nil {
			t.Fatal(err)
		}
		v, err := m.scalar()
		if v != want || (err != nil) != (want == nil) {
			t.Errorf("%s: %v, %v", wire, v, err)
		}
	}
}

func TestSparkplugCommand(t *testing.T) {
	for _, tc := range []struct {
		typ   string
		value any
		wire  string
	}{
		{"boolean", true, "087b12070a0154200b7001"},
		{"integer", -1.0, "087b12100a0154200458ffffffffffffffffff01"},
		{"number", 5.25, "087b" + named},
		{"string", "20°C", "087b120c0a0154200c7a053230c2b043"},
	} {
		d := &aid.Property{Binding: aid.BindingMQTT, SparkplugMetric: "T", Type: tc.typ, ContentType: "application/vnd.sparkplug.b"}
		r, err := new(Pool).Prepare(t.Context(), d, tc.value)
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(timestampCommand(r.body, time.UnixMilli(123))); got != tc.wire || r.Payload != "T = "+lexical(tc.value) {
			t.Errorf("%s: %s (%s)", tc.typ, got, r.Payload)
		}
	}
}

func TestSparkplugCommandRejectsInvalidUTF8(t *testing.T) {
	d := &aid.Property{Binding: aid.BindingMQTT, SparkplugMetric: "T", Type: "string", ContentType: "application/vnd.sparkplug.b"}
	v, err := Decode("text/plain; charset=iso-8859-1", "string", nil, []byte("20\xb0C"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := new(Pool).Prepare(t.Context(), d, v); err == nil {
		t.Fatal("accepted invalid UTF-8 in a Protobuf string")
	}
}

func TestSparkplugRefusedSubscription(t *testing.T) {
	const data = "spBv1.0/g/DDATA/e/d"
	const death = "spBv1.0/g/DDEATH/e/d"
	const birth = "spBv1.0/g/DBIRTH/e/d"
	old := subscribeRetry
	subscribeRetry = 100 * time.Millisecond
	t.Cleanup(func() { subscribeRetry = old })
	for _, refused := range []string{death, data} {
		t.Run(refused, func(t *testing.T) {
			b := mqtttest.New(t, refused)
			pool := localPool()
			d := &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "spBv1.0/g/DDATA/e/d", SparkplugMetric: "T", Type: "number"}
			deliveries := make(chan delivery, 32)
			for range 2 {
				stop, err := pool.Subscribe(t.Context(), plan.Source{Device: d}, func(v any, err error) { deliveries <- delivery{v, err} })
				if err != nil {
					t.Fatal(err)
				}
				defer stop()
				if got := receive(t, deliveries); got.err == nil {
					t.Fatalf("wanted subscription error, got %+v", got)
				}
			}
			await(t, b.Subscribed, birth)
			raw, _ := hex.DecodeString(birth0)
			b.Publish(birth, string(raw))
			// A second refusal fences off the first birth.
			for b.Count(refused) < 2 {
				await(t, b.Subscribed, refused)
			}
			if got := receive(t, deliveries); got.err == nil {
				t.Fatalf("accepted a value with a refused subscription: %+v", got)
			}
			if refused == data {
				// DDEATH still applies during a DDATA refusal. After the retry,
				// even a named update must wait for a fresh birth.
				b.Publish(death, "")
			}
			b.Refuse("")
			update, _ := hex.DecodeString(named)
			raw, _ = hex.DecodeString(birth9)
			timeout := time.After(4 * time.Second)
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					if refused == data {
						b.Publish(data, string(update))
					}
					b.Publish(birth, string(raw))
				case got := <-deliveries:
					if got.err == nil {
						if got.value != 3.25 {
							t.Fatalf("accepted blocked birth: %+v", got)
						}
						return
					}
				case <-timeout:
					t.Fatal("subscription did not recover")
				}
			}
		})
	}
}

func TestSparkplugReceipt(t *testing.T) {
	meta := Metadata{ReceivedAt: time.Unix(100, 0).UTC()}
	raw, _ := hex.DecodeString(named)
	var got Metadata
	h := &handler{device: &aid.Property{SparkplugMetric: "T", Type: "number"},
		deliver: func(_ any, m Metadata, _ error) { got = m }}
	h.sparkplug.receive(h, "spBv1.0/g/DDATA/e/d", raw, meta)
	if got != meta {
		t.Fatalf("receipt %+v, want %+v", got, meta)
	}
}

func TestSparkplugInitialNodeBirth(t *testing.T) {
	var s sparkplugState
	if v, err := s.read("NBIRTH", "T", nil); v != nil || err != nil {
		t.Fatalf("early result %v, %v", v, err)
	}
	raw, _ := hex.DecodeString(birth0)
	if v, err := s.read("DBIRTH", "T", raw); v != 1.25 || err != nil {
		t.Fatalf("got %v, %v", v, err)
	}
}

func TestSparkplugOverlappingReaders(t *testing.T) {
	b := mqtttest.New(t, "")
	pool := localPool()
	// Keep the shared connection up while the one-off reader stops.
	other := &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "other"}
	end, err := pool.Subscribe(t.Context(), plan.Source{Device: other}, func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	await(t, b.Subscribed, "other")
	d := &aid.Property{Binding: aid.BindingMQTT, Base: other.Base, Href: "spBv1.0/g/DDATA/e/d", SparkplugMetric: "T", Type: "number"}
	stop, err := pool.Subscribe(t.Context(), plan.Source{Device: d}, func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	await(t, b.Subscribed, d.Href)
	closing := make(chan []string, 1)
	release := make(chan struct{})
	b.BeforeUnsuback(func(topics []string) {
		closing <- topics
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	})
	go stop()
	select {
	case topics := <-closing:
		if len(topics) != 5 {
			t.Errorf("want one unsubscribe for five topics, got %v", topics)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no unsubscribe")
	}
	b.BeforeUnsuback(nil)
	deliveries := make(chan delivery, 8)
	done := make(chan func(), 1)
	go func() {
		next, err := pool.Subscribe(t.Context(), plan.Source{Device: d}, func(v any, err error) { deliveries <- delivery{v, err} })
		if err != nil {
			t.Errorf("resubscribe: %v", err)
		}
		done <- next
	}()
	// Wait until the replacement has registered locally, before allowing
	// the broker to acknowledge the old subscription's removal.
	timeout := time.Now().Add(3 * time.Second)
	for {
		pool.mu.Lock()
		registered := false
		for _, conn := range pool.brokers {
			conn.mu.Lock()
			registered = len(conn.topics[d.Href]) > 0
			conn.mu.Unlock()
		}
		pool.mu.Unlock()
		if time.Now().After(timeout) {
			t.Error("replacement did not register before UNSUBACK")
			break
		}
		if registered {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	next := <-done
	if next == nil {
		t.Fatal("missing replacement")
	}
	defer next()
	raw, _ := hex.DecodeString(birth0)
	b.Publish("spBv1.0/g/DBIRTH/e/d", string(raw))
	if got := receive(t, deliveries); got.err != nil || got.value != 1.25 {
		t.Fatalf("new reader got %+v", got)
	}
}

func TestSparkplugPublish(t *testing.T) {
	b := mqtttest.New(t, "")
	pool := localPool()
	defer pool.Close()
	d := &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "spBv1.0/g/DCMD/e/d", SparkplugMetric: "T", Type: "number", ContentType: "application/vnd.sparkplug.b"}
	before := time.Now().UnixMilli()
	if _, o := write(t, pool, d, 5.25); o.Result != Sent {
		t.Fatalf("%+v", o)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(b.Published()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := b.Published()
	if len(got) != 1 || got[0].Topic != d.Href || got[0].Retain || got[0].QoS != 0 || got[0].ContentType != d.ContentType {
		t.Fatalf("published %+v", got)
	}
	body := []byte(got[0].Payload)
	if len(body) == 0 || body[0] != 0x08 {
		t.Fatalf("missing timestamp: %x", body)
	}
	ms, n := protowire.ConsumeVarint(body[1:])
	if n < 0 || int64(ms) < before || int64(ms) > time.Now().UnixMilli() || hex.EncodeToString(body[1+n:]) != named {
		t.Fatalf("unexpected DCMD: %x", body)
	}
}
