// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"encoding/hex"
	"io"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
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
	b := mqtttest.New(t, "")
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	want := map[string]bool{}
	for _, verb := range []string{"NBIRTH", "NDEATH", "DBIRTH", "DDEATH", "DDATA"} {
		want[topic(verb)] = true
	}
	timeout := time.After(5 * time.Second)
	for len(want) > 0 {
		select {
		case name := <-b.Subscribed:
			delete(want, name)
		case <-timeout:
			t.Fatalf("missing subscriptions %v", want)
		}
	}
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
		{"string", "A", "087b12080a0154200c7a0141"},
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
