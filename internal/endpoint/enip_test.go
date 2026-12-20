// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"errors"
	"log/slog"
	"math"
	"os"
	"testing"

	"github.com/otfabric/go-ethernetip"
	"github.com/otfabric/go-ethernetip/cip"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func enipProperty(tag string, typ cip.DataType) *aid.Property {
	e := &aid.ENIP{ENIPStation: aid.ENIPStation{Address: "127.0.0.1:44847"}, Type: typ, Tag: tag}
	if tag == "" {
		e.Class, e.Instance, e.Attribute = 100, 1, 5
	}
	d := &aid.Property{Binding: aid.BindingENIP, ENIP: e, Type: "number", Href: "enip://127.0.0.1:44847/direct/tag/" + tag}
	if typ == cip.TypeBOOL {
		d.Type = "boolean"
	}
	return d
}

func TestENIPValues(t *testing.T) {
	pool := localPool()
	for _, tc := range []struct {
		typ       cip.DataType
		good, bad float64
	}{
		{cip.TypeSINT, -128, 128},
		{cip.TypeINT, -32768, -32769},
		{cip.TypeDINT, 2147483647, 2147483648},
		{cip.TypeLINT, -9007199254740991, 1 << 53},
		{cip.TypeUSINT, 255, -1},
		{cip.TypeUINT, 65535, 65536},
		{cip.TypeUDINT, 4294967295, 1.5},
		{cip.TypeULINT, 9007199254740991, 1 << 53},
		{cip.TypeREAL, 23.5, math.MaxFloat64},
		{cip.TypeLREAL, 0.125, math.Inf(1)},
	} {
		d := enipProperty("Value", tc.typ)
		req, err := pool.Prepare(t.Context(), d, tc.good)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := decodeENIP(d.ENIP, req.pdu); err != nil || got != tc.good {
			t.Fatalf("%s: %v %v", tc.typ, got, err)
		}
		if _, err := pool.Prepare(t.Context(), d, tc.bad); err == nil {
			t.Errorf("%s accepted %v", tc.typ, tc.bad)
		}
		if _, err := decodeENIP(d.ENIP, req.pdu[:len(req.pdu)-1]); err == nil {
			t.Errorf("%s accepted short data", tc.typ)
		}
	}
	for tag, want := range map[string]byte{"Enabled": 0xff, "": 0x01} {
		req, err := pool.Prepare(t.Context(), enipProperty(tag, cip.TypeBOOL), true)
		if err != nil || len(req.pdu) != 1 || req.pdu[0] != want {
			t.Fatalf("BOOL tag %q: want %#x, got %+v, %v", tag, want, req, err)
		}
	}
	d := enipProperty("Temp", cip.TypeREAL)
	d.Max = "0.1"
	if _, err := pool.Prepare(t.Context(), d, 0.1); err == nil {
		t.Fatal("REAL rounding exceeded maximum")
	}
}

func TestENIPWriteDisconnect(t *testing.T) {
	idle := errors.Join(ethernetip.ErrNotConnected, ethernetip.ErrConnectionLost)
	if out := enipWriteOutcome(idle); out.Result != Failed || out.Reached {
		t.Fatalf("idle disconnect must allow retry: %+v", out)
	}
	if out := enipWriteOutcome(ethernetip.ErrConnectionLost); out.Result != Failed || !out.Reached {
		t.Fatalf("in-flight disconnect has uncertain outcome: %+v", out)
	}
}

func TestENIPRoutedWrite(t *testing.T) {
	for _, tc := range []struct {
		status cip.GeneralStatus
		code   cip.ConnectionStatus
		want   string
	}{
		{cip.StatusConnectionFailure, cip.ConnStatusUnconnectedTimedOut, Failed},
		{cip.StatusConnectionFailure, cip.ConnStatusUnconnectedAckNoReply, Failed},
		{cip.StatusConnectionFailure, cip.ConnStatusPortNotAvailable, Refused},
		{cip.StatusRoutingResponseTooLarge, 0, Failed},
		{cip.StatusInvalidReply, 0, Failed},
	} {
		err := &ethernetip.CIPError{Service: cip.ServiceUnconnectedSend, Status: tc.status, Extended: []uint16{uint16(tc.code)}}
		if out := enipWriteOutcome(err); out.Result != tc.want || !out.Reached {
			t.Fatalf("%v: %+v", err, out)
		}
	}
}

func TestENIPGuard(t *testing.T) {
	pool := NewPool(netguard.New(nil), nil, aasclient.Repository{}, slog.Default())
	d := enipProperty("Temp", cip.TypeREAL)
	ctx := t.Context()
	req, err := pool.Prepare(ctx, d, 21.5)
	if err != nil || req.DataType != "REAL" || req.Payload != "21.5" {
		t.Fatal(req, err)
	}
	if _, err := pool.Read(ctx, plan.Source{Device: d}); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("unguarded read: %v", err)
	}
	if out := pool.Send(ctx, d, req); out.Reached || !errors.Is(out.Err, netguard.ErrDenied) {
		t.Fatalf("unguarded write: %+v", out)
	}
}

// Run only against the disposable loopback simulator in docs/design.md.
func TestENIPCpppo(t *testing.T) {
	if os.Getenv("DATALINK_TEST_CPPPO") != "1" {
		t.Skip("requires cpppo on loopback")
	}
	pool := localPool()
	ctx := t.Context()
	for _, tc := range []struct {
		tag, route string
		typ        cip.DataType
		value      any
	}{
		{"Temp", "", cip.TypeREAL, 23.5},
		{"Setpoint", "1/0", cip.TypeREAL, 26.75},
		{"Samples[2]", "1/0", cip.TypeINT, -321.0},
		{"Enabled", "", cip.TypeBOOL, true},
		{"", "", cip.TypeDINT, 45123.0},
		{"", "1/0", cip.TypeDINT, -1234.0},
	} {
		t.Run(tc.tag+"-"+tc.route, func(t *testing.T) {
			d := enipProperty(tc.tag, tc.typ)
			d.ENIP.Route = tc.route
			req, err := pool.Prepare(ctx, d, tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if out := pool.Send(ctx, d, req); out.Result != Written {
				t.Fatalf("send: %+v", out)
			}
			if got, err := pool.Read(ctx, plan.Source{Device: d}); err != nil || got != tc.value {
				t.Fatalf("read: %v, %v", got, err)
			}
		})
	}
	if _, err := pool.Read(ctx, plan.Source{Device: enipProperty("Temp", cip.TypeDINT)}); err == nil {
		t.Fatal("tag type mismatch accepted")
	}
	d := enipProperty("Missing", cip.TypeDINT)
	req, err := pool.Prepare(ctx, d, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	if out := pool.Send(ctx, d, req); out.Result != Refused {
		t.Fatalf("missing tag: %+v", out)
	}
	if got, err := pool.Read(ctx, plan.Source{Device: enipProperty("Temp", cip.TypeREAL)}); err != nil || got != 23.5 {
		t.Fatal(got, err)
	}
}
