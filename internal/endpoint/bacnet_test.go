// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func TestBACnetIP(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 1234, Name: "heater", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	av, err := object.NewAnalogValue(object.PointConfig{Instance: 1, Name: "setpoint", Units: 62, Value: 21, Commandable: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = dev.Add(av); err != nil {
		t.Fatal(err)
	}
	s, err := server.New(dev, server.WithLocalAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	host := s.Local().String()
	d := &aid.Property{Binding: aid.BindingBACnet, Href: "bacnet://" + host + "/2,1/85", Type: "number", BACnet: &aid.BACnet{Host: host, Object: av.Identifier(), Property: bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, DataType: "Real"}}
	src := plan.Source{Device: d}
	pool := NewPool(netguard.New(nil), nil, aasclient.Repository{}, slog.Default())
	ctx := t.Context()
	if _, err := pool.Read(ctx, src); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("unguarded read: %v", err)
	}
	req, err := pool.Prepare(ctx, d, 19.5)
	if err != nil || req.Method != "WriteProperty" || req.Payload != "19.5" {
		t.Fatalf("dry run: %+v %v", req, err)
	}
	if out := pool.Send(ctx, d, req); !errors.Is(out.Err, netguard.ErrDenied) || out.Reached {
		t.Fatalf("unguarded write: %+v", out)
	}
	pool.guard = netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.1/32")}})
	if v, err := pool.Read(ctx, src); err != nil || v != 21.0 {
		t.Fatalf("read: %v %v", v, err)
	}
	got := make(chan any, 8)
	stop, err := pool.Subscribe(ctx, src, func(v any, err error) {
		if err != nil {
			v = err
		}
		got <- v
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	want := func(value float64) {
		t.Helper()
		select {
		case v := <-got:
			if v != value {
				t.Fatalf("got %v, want %v", v, value)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("missing notification for %v", value)
		}
	}
	want(21)
	if out := pool.Send(ctx, d, req); out.Result != Written {
		t.Fatalf("%+v", out)
	}
	want(19.5)
	if v, err := pool.Read(ctx, src); err != nil || v != 19.5 {
		t.Fatalf("read back: %v %v", v, err)
	}
	bad := *d
	missing := *d.BACnet
	missing.Object.Instance++
	bad.BACnet = &missing
	if out := pool.Send(ctx, &bad, req); out.Result != Refused || out.Answer == "" {
		t.Fatalf("missing object: %+v", out)
	}
}

func TestBACnetRealDryRun(t *testing.T) {
	pool := new(Pool)
	d := &aid.Property{Type: "number", Binding: aid.BindingBACnet, BACnet: &aid.BACnet{DataType: "Real"}}
	r, err := pool.Prepare(t.Context(), d, 16777217.0)
	if err != nil || r.Payload != "16777216" {
		t.Fatalf("dry run: %+v (%v)", r, err)
	}
	d.Min = "16777217"
	if _, err := pool.Prepare(t.Context(), d, 16777217.0); err == nil {
		t.Fatal("rounded below minimum")
	}
	d.Min = ""
	d.Enum = []string{"16777217"}
	if _, err := pool.Prepare(t.Context(), d, 16777217.0); err == nil {
		t.Fatal("rounded outside enum")
	}
}

func TestBACnetScalars(t *testing.T) {
	for _, tc := range []struct {
		kind, typ string
		value     any
	}{
		{"Real", "number", 21.2}, {"Double", "number", 19.75}, {"Signed", "integer", -4.0}, {"Unsigned", "integer", 12.0},
		{"Boolean", "boolean", true}, {"String", "string", "Wärme"}, {"Enumerated", "integer", 1.0}, {"Enumerated", "boolean", false},
	} {
		b := &aid.BACnet{DataType: tc.kind}
		if tc.kind == "Enumerated" && tc.typ == "boolean" {
			b.Values = map[uint32]any{0: true, 1: false}
		}
		r := &Request{}
		if err := r.prepareBACnet(b, tc.value); err != nil {
			t.Fatal(err)
		}
		v, err := bacnetValue(&aid.Property{BACnet: b, Type: tc.typ}, *r.bacnet)
		if err != nil || v != tc.value {
			t.Errorf("%+v: %v %v", tc, v, err)
		}
	}
	for kind, v := range map[string]float64{"Unsigned": -1, "Signed": 1.5, "Enumerated": 1 << 32, "Real": 1e40} {
		if err := new(Request).prepareBACnet(&aid.BACnet{DataType: kind}, v); err == nil {
			t.Errorf("%s took %v", kind, v)
		}
	}
}
