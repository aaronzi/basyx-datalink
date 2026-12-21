// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func canPoint() *aid.Property {
	return &aid.Property{Binding: aid.BindingCAN, Type: "number", Href: "can://0x123", CAN: &aid.CAN{
		CANRoute: aid.CANRoute{Bus: "vcan0", Template: "aa000055"}, ID: 0x123, Offset: 1, Length: 2, Shift: -50}}
}

func TestCANCodec(t *testing.T) {
	pool := localPool()
	for _, tc := range []struct {
		typ, order string
		value      any
		want       string
	}{
		{"number", "little", float64(-5), "AA2D0055"},
		{"integer", "big", float64(300), "AA015E55"},
		{"boolean", "little", true, "AA010055"},
		{"string", "big", "running", "AA000255"},
	} {
		d := canPoint()
		d.Type, d.CAN.ByteOrder = tc.typ, tc.order
		if d.Type == "boolean" || d.Type == "string" {
			d.CAN.Shift = 0
		}
		if d.Type == "string" {
			d.CAN.Labels = map[uint64]string{2: "running"}
		}
		r, err := pool.Prepare(t.Context(), d, tc.value)
		if err != nil || r.Payload != tc.want {
			t.Fatal(r, err)
		}
		if got, err := decodeCAN(d, r.pdu); err != nil || got != tc.value {
			t.Fatal(got, err)
		}
		if _, err := decodeCAN(d, r.pdu[:2]); err == nil {
			t.Fatal("short frame accepted")
		}
	}
	d := canPoint()
	for _, v := range []float64{-51, 65536, -4.5} {
		if _, err := pool.Prepare(t.Context(), d, v); err == nil {
			t.Fatalf("encoded %v", v)
		}
	}
	d.CAN.Template = ""
	if _, err := pool.Prepare(t.Context(), d, 0.0); err == nil {
		t.Fatal("missing template")
	}
	d.Type = "string"
	if _, err := decodeCAN(d, []byte{0, 3, 0}); err == nil {
		t.Fatal("unknown code")
	}
}

// TestCANVcan writes only to the disposable Linux vcan0 in docs/design.md.
func TestCANVcan(t *testing.T) {
	if os.Getenv("DATALINK_TEST_VCAN") != "1" {
		t.Skip("requires vcan0 and can-utils")
	}
	if _, err := os.Stat("/sys/devices/virtual/net/vcan0"); err != nil {
		t.Fatal(err)
	}
	gateway := ""
	if os.Getenv("DATALINK_TEST_SOCKETCAND") == "1" {
		gateway = "127.0.0.1:29536"
	}
	pool := localPool()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	send := func(frame string) {
		if out, err := exec.CommandContext(ctx, "cansend", "vcan0", frame).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	d := canPoint()
	got := make(chan any, 8)
	subscribe := func(p *aid.Property) func() {
		p.CAN.Gateway = gateway
		stop, err := pool.Subscribe(ctx, plan.Source{Device: p}, func(v any, err error) {
			if err != nil {
				v = err
			}
			select {
			case got <- v:
			case <-ctx.Done():
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return stop
	}
	check := func(want float64) {
		select {
		case v := <-got:
			if v != want {
				t.Fatalf("got %v, want %v", v, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	stop := subscribe(d)
	send("124#AA660055")
	send("00000123#AA660055")
	send("123#R4")
	send("123##0AA660055")
	send("123#AA2D0055")
	check(-5)
	send("123#AA")
	select {
	case v := <-got:
		if _, ok := v.(error); !ok {
			t.Fatalf("short frame: %v", v)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	req, err := pool.Prepare(ctx, d, 300.0)
	if err != nil {
		t.Fatal(err)
	}
	if out := pool.Send(ctx, d, req); out.Result != Sent {
		t.Fatalf("%+v", out)
	}
	check(300)
	stop()
	fd := canPoint()
	fd.CAN.FD, fd.CAN.Extended, fd.CAN.ByteOrder, fd.CAN.Offset = true, true, "big", 9
	fd.CAN.Template = "1122334455667788990000aa"
	defer subscribe(fd)()
	send("00000123#AA660055")
	send("00000123##0112233445566778899015EAA")
	check(300)
	req, err = pool.Prepare(ctx, fd, -5.0)
	if err != nil || req.Payload != "112233445566778899002DAA" {
		t.Fatal(req, err)
	}
	if out := pool.Send(ctx, fd, req); out.Result != Sent {
		t.Fatalf("%+v", out)
	}
	check(-5)
}

func TestCANGateway(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p := localPool()
	d := canPoint()
	d.CAN.Gateway = ln.Addr().String()
	denied := localPool()
	denied.guard = netguard.New(nil)
	if _, err := denied.subscribeCAN(ctx, d, nil); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("unguarded read %v", err)
	}
	if out := denied.sendGatewayCAN(ctx, d.CAN, []byte{1}); out.Reached || out.Result == Sent {
		t.Fatal(out)
	}
	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		rd := bufio.NewReader(conn)
		for _, pair := range [][2]string{{"< hi >", "< open vcan0 >"}, {"< ok >", "< rawmode >"}} {
			if _, err := conn.Write([]byte(pair[0])); err != nil {
				done <- err
				return
			}
			got, err := rd.ReadString('>')
			if err != nil || got != pair[1] {
				done <- errors.New("bad gateway handshake: " + got)
				return
			}
		}
		for _, chunk := range []string{"< ok >< frame 00000123 1.0 AAFFFF55 >< frame 123 1.0 AA", "2D0055 >< frame 123 1.0 XX >< frame 123 1.0 AA5E0155 >", strings.Repeat("x", 257)} {
			if _, err := conn.Write([]byte(chunk)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	got := make(chan any, 8)
	stop, err := p.subscribeCAN(ctx, d, func(v any, err error) {
		if err != nil {
			v = err
		}
		got <- v
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for _, want := range []any{-5.0, nil, 300.0, bufio.ErrBufferFull} {
		select {
		case v := <-got:
			if want == nil {
				if _, ok := v.(error); !ok {
					t.Fatal(v)
				}
			} else if v != want {
				t.Fatalf("got %v, want %v", v, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCANFractionalOffset(t *testing.T) {
	d := canPoint()
	d.CAN.Shift = 0.1
	v, err := decodeCAN(d, []byte{0xaa, 4, 0, 0x55})
	if err != nil || v != 4.1 {
		t.Fatal(v, err)
	}
	var req Request
	if err := req.prepareCAN(d, v); err != nil || req.Payload != "AA040055" {
		t.Fatal(req.Payload, err)
	}
	if err := req.prepareCAN(d, 4.11); err == nil {
		t.Fatal("rounded an unrepresentable setpoint")
	}
}

func TestCANNegativeOffset(t *testing.T) {
	d := canPoint()
	d.CAN.Shift = -0.9
	var r Request
	if err := r.prepareCAN(d, 0.1); err != nil || r.Payload != "AA010055" {
		t.Fatal(r.Payload, err)
	}
	if got, err := decodeCAN(d, r.pdu); err != nil || got != 0.1 {
		t.Fatal(got, err)
	}
	if r.prepareCAN(d, 0.11) == nil {
		t.Fatal("unrepresentable setpoint accepted")
	}
}

func TestCANLossyOffset(t *testing.T) {
	d := canPoint()
	d.CAN.Length, d.CAN.Offset, d.CAN.Shift = 7, 0, 0.5
	d.CAN.Template = "00000000000000"
	for _, code := range []uint64{4503599627370497, 4503599627370498} {
		data := binary.LittleEndian.AppendUint64(nil, code)
		if v, err := decodeCAN(d, data[:7]); err == nil {
			t.Fatalf("decoded %d as %v", code, v)
		}
	}
	if new(Request).prepareCAN(d, 4503599627370498.0) == nil {
		t.Fatal("accepted ambiguous command")
	}
}
