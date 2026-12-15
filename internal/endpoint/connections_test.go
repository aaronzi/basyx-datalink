// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/telemetrytest"
)

// TestConnections: the open connections count one up when a connection
// opens and one down when it closes, for each protocol. The file runs before
// the other tests leave idle Modbus connections that close later.
func TestConnections(t *testing.T) {
	open := func(protocol string) float64 {
		return telemetrytest.Value(t, "datalink.connections", attribute.String("protocol", protocol))
	}
	check := func(protocol string, base, want float64) {
		t.Helper()
		if n := open(protocol) - base; n != want {
			t.Errorf("%v %s connections open, want %v", n, protocol, want)
		}
	}
	ctx := context.Background()
	pool := localPool()

	// MQTT: one connection per broker while a topic is subscribed.
	b := mqtttest.New(t, "")
	base := open("mqtt")
	stop, err := pool.Subscribe(ctx, plan.Source{ID: "t", Device: &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "t", Type: "number"}},
		func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	check("mqtt", base, 1)
	stop()
	check("mqtt", base, 0)

	// Modbus: until the connection is idle.
	defer func(d time.Duration) { modbusIdle = d }(modbusIdle)
	modbusIdle = 300 * time.Millisecond
	s, host := modbusServer(t)
	s.SetHolding(1, 1)
	base = open("modbus")
	if _, err := pool.Read(ctx, modbusSource(host, aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1}, "")); err != nil {
		t.Fatal(err)
	}
	check("modbus", base, 1)
	for deadline := time.Now().Add(5 * time.Second); open("modbus") != base; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the idle Modbus connection still counts")
		}
	}

	// OPC UA: until the pool closes.
	server, opcuaHost := opcuaServer(t)
	server.Set("Double", 1.5)
	base = open("opcua")
	if _, err := pool.Read(ctx, opcuaSource(opcuaHost, "ns=2;s=Double", "number")); err != nil {
		t.Fatal(err)
	}
	check("opcua", base, 1)
	pool.Close()
	check("opcua", base, 0)
}
