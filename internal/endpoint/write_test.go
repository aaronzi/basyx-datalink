// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/opcuasim"
	"github.com/gopcua/opcua/ua"
)

// write prepares and sends a value.
func write(t *testing.T, p *Pool, d *aid.Property, value any) (*Request, Outcome) {
	t.Helper()
	r, err := p.Prepare(context.Background(), d, value)
	if err != nil {
		t.Fatalf("prepare %v: %v", value, err)
	}
	return r, p.Send(context.Background(), d, r)
}

func TestWriteModbus(t *testing.T) {
	s, host := modbusServer(t)
	s.SetHolding(100, 0, 0)
	s.SetHolding(110, 0)
	s.SetCoil(5, false)
	s.SetCoil(6, false)
	s.SetCoil(7, false)
	pool := localPool()
	defer pool.Close()
	sink := func(m aid.Modbus, typ string) *aid.Property {
		return modbusSource(host, m, typ).Device
	}

	// A float in two registers, most significant word first, read back.
	float := sink(aid.Modbus{Function: aid.WriteMultipleRegisters, Address: 100, Quantity: 2, Type: "float"}, "number")
	r, o := write(t, pool, float, 4.75)
	if o.Result != Written || r.Function != 16 || len(r.Registers) != 2 {
		t.Fatalf("%+v %+v", r, o)
	}
	read := modbusSource(host, aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 100, Quantity: 2, Type: "float"}, "number")
	if v, err := pool.Read(context.Background(), read); err != nil || v != 4.75 {
		t.Fatalf("read back %v, %v", v, err)
	}

	single := sink(aid.Modbus{Function: aid.WriteSingleRegister, Address: 110, Quantity: 1, Type: "short"}, "integer")
	if _, o := write(t, pool, single, -2.0); o.Result != Written {
		t.Fatalf("%+v", o)
	}
	if r, _ := s.Holding(110); r != 0xfffe {
		t.Errorf("register %#x", r)
	}

	coil := sink(aid.Modbus{Function: aid.WriteSingleCoil, Address: 5, Quantity: 1}, "boolean")
	if _, o := write(t, pool, coil, true); o.Result != Written {
		t.Fatalf("%+v", o)
	}
	if on, _ := s.Coil(5); !on {
		t.Error("coil 5 is off")
	}
	number := sink(aid.Modbus{Function: aid.WriteSingleCoil, Address: 5, Quantity: 1}, "integer")
	if _, err := pool.Prepare(context.Background(), number, 1.0); err == nil || !strings.Contains(err.Error(), "a coil takes a boolean") {
		t.Errorf("integer to a coil: %v", err)
	}

	// A value that does not fit is refused before anything is sent.
	before := s.Requests()
	if _, err := pool.Prepare(context.Background(), single, 70000.0); err == nil {
		t.Error("70000 fits an int16")
	}
	if s.Requests() != before {
		t.Error("a request was sent")
	}

	// An address the device does not have: exception 2, refused.
	missing := sink(aid.Modbus{Function: aid.WriteSingleRegister, Address: 999, Quantity: 1, Type: "unsignedShort"}, "integer")
	if _, o := write(t, pool, missing, 1.0); o.Result != Refused || !strings.Contains(o.Answer, "2") || !o.Reached {
		t.Errorf("missing address: %+v", o)
	}
	// Server device failure (4) may be gone tomorrow: failed, and retried.
	s.RefuseWrites(4)
	if _, o := write(t, pool, single, 1.0); o.Result != Failed || !o.Reached {
		t.Errorf("exception 4: %+v", o)
	}
}

func TestWriteModbusUnreachable(t *testing.T) {
	pool := localPool()
	defer pool.Close()
	d := modbusSource("127.0.0.1:1", aid.Modbus{Function: aid.WriteSingleRegister, Address: 1, Quantity: 1, Type: "unsignedShort"}, "integer").Device
	if _, o := write(t, pool, d, 1.0); o.Result != Failed || o.Reached {
		t.Errorf("%+v", o)
	}
}

func TestWriteRange(t *testing.T) {
	d := &aid.Property{Binding: aid.BindingHTTP, Type: "number", Min: "0", Max: "100", Href: "http://127.0.0.1/x", Method: "PUT"}
	pool := localPool()
	defer pool.Close()
	for _, v := range []any{-1.0, 101.5} {
		if _, err := pool.Prepare(context.Background(), d, v); err == nil || NotSent(err) {
			t.Errorf("%v: %v", v, err)
		}
	}
	d = &aid.Property{Binding: aid.BindingHTTP, Type: "string", Enum: []string{"auto", "manual"}, Href: "http://127.0.0.1/x", Method: "PUT"}
	if _, err := pool.Prepare(context.Background(), d, "off"); err == nil {
		t.Error("off is in the enum")
	}
	if r, err := pool.Prepare(context.Background(), d, "auto"); err != nil || r.Payload != `"auto"` {
		t.Errorf("%+v %v", r, err)
	}
}

func writable(s *opcuasim.Server, name string) {
	for _, a := range []ua.AttributeID{ua.AttributeIDAccessLevel, ua.AttributeIDUserAccessLevel} {
		s.SetAttribute(name, a, uint8(ua.AccessLevelTypeCurrentRead|ua.AccessLevelTypeCurrentWrite))
	}
}

func TestWriteOPCUA(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("Setpoint", 1.5)
	writable(s, "Setpoint")
	s.Set("Small", int16(1))
	writable(s, "Small")
	s.Set("ReadOnly", 1.0)
	pool := localPool()
	defer pool.Close()

	d := opcuaSource(host, "ns=2;s=Setpoint", "number").Device
	r, o := write(t, pool, d, 2.5)
	if o.Result != Written || r.DataType != "Double" || r.Payload != "2.5" {
		t.Fatalf("%+v %+v", r, o)
	}
	if v := s.Value("Setpoint"); v != 2.5 {
		t.Errorf("value %v", v)
	}

	// Converted to the node's data type, with a range check.
	small := opcuaSource(host, "ns=2;s=Small", "integer").Device
	if r, o := write(t, pool, small, 300.0); o.Result != Written || r.DataType != "Int16" {
		t.Fatalf("%+v %+v", r, o)
	}
	if v := s.Value("Small"); v != int16(300) {
		t.Errorf("value %v %T", v, v)
	}
	if _, err := pool.Prepare(context.Background(), small, 70000.0); err == nil || NotSent(err) {
		t.Errorf("70000 as Int16: %v", err)
	}

	readOnly := opcuaSource(host, "ns=2;s=ReadOnly", "number").Device
	if _, o := write(t, pool, readOnly, 2.0); o.Result != Refused || !strings.Contains(o.Answer, "Denied") {
		t.Errorf("read-only node: %+v", o)
	}
}

func TestWriteMQTT(t *testing.T) {
	b := mqtttest.New(t, "refused")
	pool := localPool()
	defer pool.Close()
	d := &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "pm200/setpoint", Type: "number", QoS: 1, Retain: true}
	if _, o := write(t, pool, d, 21.5); o.Result != Written {
		t.Fatalf("%+v", o)
	}
	d.QoS = 0
	d.ContentType = "text/plain"
	if _, o := write(t, pool, d, 22.0); o.Result != Sent {
		t.Fatalf("%+v", o)
	}
	refused := *d
	refused.QoS, refused.Href = 1, "refused"
	if _, o := write(t, pool, &refused, 1.0); o.Result != Refused || !strings.Contains(o.Answer, "0x87") {
		t.Errorf("refused topic: %+v", o)
	}
	// A PUBCOMP with 0x92 comes after the broker took the message.
	b.AnswerPubcomp(0x92)
	exactly := *d
	exactly.QoS, exactly.Href = 2, "pm200/mode"
	if _, o := write(t, pool, &exactly, 2.0); o.Result != Written {
		t.Errorf("PUBCOMP 0x92: %+v", o)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(b.Published()) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := b.Published()
	if len(got) != 3 || got[0] != (mqtttest.Message{Topic: "pm200/setpoint", Payload: "21.5", ContentType: "application/json", QoS: 1, Retain: true}) ||
		got[1].Payload != "22" || got[1].ContentType != "text/plain" || got[1].QoS != 0 {
		t.Errorf("published %+v", got)
	}
}

func TestWriteHTTP(t *testing.T) {
	var bodies []string
	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.Method+" "+r.Header.Get("Content-Type")+" "+string(b))
		w.WriteHeader(status)
		_, _ = w.Write([]byte("no"))
	}))
	defer srv.Close()
	pool := localPool()
	defer pool.Close()
	d := &aid.Property{Binding: aid.BindingHTTP, Href: srv.URL + "/setpoint", Method: "PUT", Type: "number"}
	if _, o := write(t, pool, d, 21.5); o.Result != Written || len(bodies) != 1 || bodies[0] != "PUT application/json 21.5" {
		t.Fatalf("%+v %q", o, bodies)
	}
	status = http.StatusBadRequest
	if _, o := write(t, pool, d, 1.0); o.Result != Refused || o.Answer != "400 Bad Request: no" {
		t.Errorf("400: %+v", o)
	}
	status = http.StatusServiceUnavailable
	if _, o := write(t, pool, d, 1.0); o.Result != Failed || !o.Reached {
		t.Errorf("503: %+v", o)
	}
	status = http.StatusTooManyRequests
	if _, o := write(t, pool, d, 1.0); o.Result != Failed || o.Reached {
		t.Errorf("429: %+v", o)
	}
	srv.Close()
	// Else a kept-alive connection may take the request before it fails.
	pool.http.CloseIdleConnections()
	if _, o := write(t, pool, d, 1.0); o.Result != Failed || o.Reached {
		t.Errorf("closed: %+v", o)
	}
}

func TestGoodStatus(t *testing.T) {
	for code, want := range map[ua.StatusCode]bool{ua.StatusOK: true, 0x00300000: true, ua.StatusUncertain: false, ua.StatusBadTypeMismatch: false} {
		if goodStatus(code) != want {
			t.Errorf("%v: %v", code, !want)
		}
	}
}

// A Good answer without a value is refused, not a crash.
func TestOPCUANoValue(t *testing.T) {
	d := &aid.Property{Href: "opc.tcp://127.0.0.1/?id=ns=2;s=X", Type: "number"}
	if _, err := opcuaValue(d, &ua.DataValue{Status: ua.StatusOK}); err == nil {
		t.Error("a value from nothing")
	}
	s, host := opcuaServer(t)
	s.Set("Empty", 1.0)
	writable(s, "Empty")
	s.SetAttribute("Empty", ua.AttributeIDDataType, nil)
	pool := localPool()
	defer pool.Close()
	if _, err := pool.Prepare(context.Background(), opcuaSource(host, "ns=2;s=Empty", "number").Device, 2.0); err == nil || NotSent(err) {
		t.Errorf("no data type: %v", err)
	}
}
