// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"bytes"
	"errors"
	"log/slog"
	"math"
	"os"
	"testing"

	"github.com/otfabric/go-s7comm/model"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func TestS7Values(t *testing.T) {
	pool := new(Pool)
	for _, tc := range []struct {
		typ, property string
		v, bad        any
		wire          []byte
	}{
		{"BOOL", "boolean", true, 2., []byte{1}},
		{"SINT", "integer", -128., 128., []byte{128}},
		{"BYTE", "integer", 255., 256., []byte{255}},
		{"USINT", "integer", 0., -1., []byte{0}},
		{"INT", "integer", -32768., 32768., []byte{128, 0}},
		{"WORD", "integer", 65535., -1., []byte{255, 255}},
		{"UINT", "number", 256., 1.5, []byte{1, 0}},
		{"DINT", "integer", -2., 2147483648., []byte{255, 255, 255, 254}},
		{"DWORD", "integer", 4294967295., 4294967296., []byte{255, 255, 255, 255}},
		{"UDINT", "integer", 65536., -1., []byte{0, 1, 0, 0}},
		{"REAL", "number", 23.5, math.MaxFloat64, []byte{65, 188, 0, 0}},
		{"LREAL", "number", 1., math.Inf(1), []byte{63, 240, 0, 0, 0, 0, 0, 0}},
		{"STRING", "string", "Hi", "hello", []byte{4, 2, 'H', 'i', 0, 0}},
	} {
		s := &aid.S7{Type: tc.typ, Address: model.Address{Size: len(tc.wire)}}
		d := &aid.Property{S7: s, Binding: aid.BindingS7, Type: tc.property}
		r, err := pool.Prepare(t.Context(), d, tc.v)
		if err != nil || !bytes.Equal(r.pdu, tc.wire) || r.DataType != s.Type || r.Payload != lexical(tc.v) {
			t.Fatalf("%s: %+v %v", tc.typ, r, err)
		}
		if got, err := decodeS7(s, r.pdu); err != nil || got != tc.v {
			t.Errorf("%s: %v %v", s.Type, got, err)
		}
		if _, err := pool.Prepare(t.Context(), d, tc.bad); err == nil {
			t.Errorf("%s accepted %v", tc.typ, tc.bad)
		}
	}
	s := &aid.S7{Type: "STRING", Address: model.Address{Size: 4}}
	for _, b := range [][]byte{{2}, {2, 3, 'a', 'b'}, {1, 1, 'a', 0}, {2, 1, 255, 0}} {
		if _, err := decodeS7(s, b); err == nil {
			t.Errorf("accepted %x", b)
		}
	}
	d := &aid.Property{Type: "number", Max: "0.1", S7: &aid.S7{Type: "REAL", Address: model.Address{Size: 4}}}
	if _, err := pool.Prepare(t.Context(), d, 0.1); err == nil {
		t.Fatal("rounded REAL exceeded maximum")
	}
}

func TestS7Guard(t *testing.T) {
	pool := NewPool(netguard.New(nil), nil, aasclient.Repository{}, slog.Default())
	s := &aid.S7{S7Station: aid.S7Station{Host: "127.0.0.1", Port: 11046, Slot: 1}, Type: "REAL", Address: model.Address{Area: model.AreaDB, DBNumber: 1, Size: 4}}
	d := &aid.Property{Binding: aid.BindingS7, Type: "number", S7: s}
	ctx := t.Context()
	req, err := pool.Prepare(ctx, d, 23.5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Read(ctx, plan.Source{Device: d}); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("unguarded read: %v", err)
	}
	if out := pool.Send(ctx, d, req); out.Reached || !errors.Is(out.Err, netguard.ErrDenied) {
		t.Fatalf("unguarded write: %+v", out)
	}
}

// TestSnap7 runs only against the disposable loopback fixture in docs/design.md.
func TestSnap7(t *testing.T) {
	if os.Getenv("DATALINK_TEST_SNAP7") != "1" {
		t.Skip("requires local Snap7 test server")
	}
	ctx := t.Context()
	pool := NewPool(netguard.New([]netguard.Entry{{Host: "127.0.0.1", Ports: []int{11046}}}), nil, aasclient.Repository{}, slog.Default())
	station := aid.S7Station{Host: "127.0.0.1", Port: 11046, Slot: 1}
	defer func() {
		session := pool.s7[station]
		session.lock <- struct{}{}
		if session.idle != nil {
			session.idle.Stop()
		}
		session.close()
		<-session.lock
	}()
	for _, area := range []model.Area{model.AreaDB, model.AreaInputs, model.AreaOutputs, model.AreaMerkers} {
		a := model.Address{Area: area}
		if area == model.AreaDB {
			a.DBNumber = 1
		}
		s := &aid.S7{S7Station: station, Address: a, Bit: 2}
		d := &aid.Property{S7: s, Binding: aid.BindingS7}
		src := plan.Source{Device: d}
		check := func(typ, property string, start, n int, want any, write bool) {
			t.Helper()
			s.Type, d.Type, s.Address.Start, s.Address.Size = typ, property, start, n
			if write {
				r, err := pool.Prepare(ctx, d, want)
				if err != nil {
					t.Fatal(err)
				}
				if out := pool.Send(ctx, d, r); out.Result != Written {
					t.Fatalf("%s %s: %+v", area, typ, out)
				}
			}
			if got, err := pool.Read(ctx, src); err != nil || got != want {
				t.Fatalf("%s %s: got %v, expected %v: %v", area, typ, got, want, err)
			}
		}
		check("REAL", "number", 0, 4, 23.5, false)
		check("BYTE", "integer", 4, 1, 161., true)
		check("BOOL", "boolean", 4, 1, true, true)
		check("BYTE", "integer", 4, 1, 165., false)
		check("BOOL", "boolean", 4, 1, false, true)
		check("BYTE", "integer", 4, 1, 161., false)
		check("STRING", "string", 8, 10, "Test", false)
		check("STRING", "string", 8, 10, "A", true)
		check("STRING", "string", 8, 10, "Test", true)
		check("INT", "integer", 18, 2, -32768., true)
		check("DINT", "integer", 20, 4, -123456., true)
		s.Address.Start = 512
		r, err := pool.Prepare(ctx, d, 0.)
		if err != nil {
			t.Fatal(err)
		}
		if out := pool.Send(ctx, d, r); out.Result != Refused {
			t.Fatalf("refusal: %+v", out)
		}
		check("REAL", "number", 0, 4, 23.5, false)
	}
}
