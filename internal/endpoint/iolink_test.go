// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/iolinksim"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

func TestDecodeIOLinkField(t *testing.T) {
	enum := map[int64]string{0: "Stopped", 1: "Running"}
	cases := []struct {
		name    string
		f       aid.IOLinkField
		payload []byte
		want    any // the value, or the error, which has spaces
	}{
		{"uint16", aid.IOLinkField{Kind: "uint", Size: 2}, []byte{0x01, 0x02}, 258.0},
		{"int16", aid.IOLinkField{Kind: "int", Size: 2}, []byte{0xff, 0xfe}, -2.0},
		{"int8 at offset", aid.IOLinkField{Kind: "int", Size: 1, ByteOffset: 2}, []byte{0, 0, 0x80}, -128.0},
		{"bits from the least significant", aid.IOLinkField{Kind: "uint", BitOffset: 4, BitLength: 4}, []byte{0x0a, 0xb3}, 11.0},
		{"signed bits", aid.IOLinkField{Kind: "int", BitOffset: 0, BitLength: 4}, []byte{0x0e}, -2.0},
		{"bits of bytes", aid.IOLinkField{Kind: "uint", ByteOffset: 1, ByteLength: 1, BitOffset: 1, BitLength: 2}, []byte{0xff, 0x04}, 2.0},
		{"open length", aid.IOLinkField{Kind: "uint", ByteLength: 3}, []byte{1, 0, 0}, 65536.0},
		{"boolean bit", aid.IOLinkField{Kind: "boolean", BitOffset: 7, BitLength: 1}, []byte{0x80}, true},
		{"bit of long process data", aid.IOLinkField{Kind: "boolean", BitOffset: 3, BitLength: 1}, []byte{0xff, 0, 0, 0, 0, 0, 0, 0, 0, 0x08}, true},
		{"bits across bytes", aid.IOLinkField{Kind: "uint", BitOffset: 6, BitLength: 4}, []byte{0xff, 0x02, 0x40}, 9.0},
		{"boolean byte", aid.IOLinkField{Kind: "boolean", Size: 0, ByteLength: 1}, []byte{0x00, 0xff}, false},
		{"float32", aid.IOLinkField{Kind: "float32", Size: 4, ByteOffset: 4}, []byte{0, 0, 0, 0, 0x43, 0x66, 0x33, 0x33}, 230.2},
		{"string", aid.IOLinkField{Kind: "string"}, []byte("SN-42\x00\x00"), "SN-42"},
		{"enumerated", aid.IOLinkField{Kind: "uint", Size: 1, Enum: enum}, []byte{1}, "Running"},
		{"not enumerated", aid.IOLinkField{Kind: "uint", Size: 1, Enum: enum}, []byte{7}, "not one of iolv_enumeratedValues"},
		{"short payload", aid.IOLinkField{Kind: "float32", Size: 4, ByteOffset: 2}, []byte{0, 0, 0, 0}, "has no bytes 2 to 5"},
		{"empty payload", aid.IOLinkField{Kind: "uint", ByteLength: 1}, []byte{}, "has no bytes"},
		{"bits beyond", aid.IOLinkField{Kind: "uint", BitOffset: 6, BitLength: 4}, []byte{0xff}, "are not in 1 bytes"},
		{"too large", aid.IOLinkField{Kind: "uint", Size: 8}, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, "outside the integers"},
		{"not UTF-8", aid.IOLinkField{Kind: "string"}, []byte{0xff}, "not UTF-8"},
	}
	for _, c := range cases {
		got, err := decodeIOLinkField(c.f, c.payload)
		if want, ok := c.want.(string); ok && strings.Contains(want, " ") { // an error
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, %v, want %q", c.name, got, err, want)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %#v, %v, want %#v", c.name, got, err, c.want)
		}
	}
}

func TestEncodeIOLinkField(t *testing.T) {
	cases := []struct {
		name  string
		f     aid.IOLinkField
		value any
		want  any // []byte, or the error
	}{
		{"uint16", aid.IOLinkField{Kind: "uint", Size: 2}, 258.0, []byte{1, 2}},
		{"int16", aid.IOLinkField{Kind: "int", Size: 2}, -2.0, []byte{0xff, 0xfe}},
		{"boolean octet", aid.IOLinkField{Kind: "boolean"}, true, []byte{0xff}},
		{"float32", aid.IOLinkField{Kind: "float32", Size: 4}, 230.2, []byte{0x43, 0x66, 0x33, 0x33}},
		{"string", aid.IOLinkField{Kind: "string", ByteLength: 4}, "ab", []byte{'a', 'b', 0, 0}},
		{"enumerated", aid.IOLinkField{Kind: "uint", Size: 1, Enum: map[int64]string{1: "Running"}}, "Running", []byte{1}},
		{"not enumerated", aid.IOLinkField{Kind: "uint", Size: 1, Enum: map[int64]string{1: "Running"}}, "Off", "not one of"},
		{"too large", aid.IOLinkField{Kind: "uint", Size: 1}, 256.0, "does not fit"},
		{"negative", aid.IOLinkField{Kind: "uint", Size: 1}, -1.0, "does not fit"},
		{"int range", aid.IOLinkField{Kind: "int", Size: 1}, 128.0, "does not fit"},
		{"fraction", aid.IOLinkField{Kind: "int", Size: 2}, 1.5, "does not fit"},
		{"long string", aid.IOLinkField{Kind: "string", ByteLength: 1}, "ab", "does not fit"},
		{"boolean for number", aid.IOLinkField{Kind: "uint", Size: 1}, true, "not a number"},
	}
	for _, c := range cases {
		got, err := encodeIOLinkField(c.f, c.value)
		if want, ok := c.want.(string); ok {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, %v, want %q", c.name, got, err, want)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, %v, want %v", c.name, got, err, c.want)
		}
		// What is written reads back as the value, apart from enumerations.
		if back, err := decodeIOLinkField(c.f, got); c.f.Enum == nil && (err != nil || back != c.value) {
			t.Errorf("%s: reads back as %v, %v", c.name, back, err)
		}
	}
}

func TestIOLinkPayload(t *testing.T) {
	pd, param := &aid.IOLink{}, &aid.IOLink{Parameter: true}
	cases := []struct {
		name string
		l    *aid.IOLink
		body string
		want any // []byte, or the error
	}{
		{"getData", pd, `{"getData":{"ioLink":{"valid":true,"value":[1,2]},"iqValue":true}}`, []byte{1, 2}},
		{"iolink", pd, `{"iolink":{"valid":true,"value":[3]}}`, []byte{3}},
		{"without valid", pd, `{"iolink":{"value":[3]}}`, []byte{3}},
		{"parameter", param, `{"value":[0,156]}`, []byte{0, 156}},
		{"not valid", pd, `{"iolink":{"valid":false,"value":[0]}}`, "not valid"},
		{"no process data", pd, `{"value":[0]}`, "no process data"},
		{"no value", param, `{"iolink":{"value":[0]}}`, "no value"},
		{"not bytes", param, `{"value":[256]}`, "not an array of bytes"},
		{"base64", param, `{"value":"AQI="}`, "not an array of bytes"},
		{"not JSON", pd, `<html>`, "not JSON"},
	}
	for _, c := range cases {
		got, err := iolinkPayload(c.l, []byte(c.body))
		if want, ok := c.want.(string); ok {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, %v, want %q", c.name, got, err, want)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, %v", c.name, got, err)
		}
	}
}

// TestIOLinkMaster reads and writes through a master's REST API, with
// basic authentication.
func TestIOLinkMaster(t *testing.T) {
	master := iolinksim.New(t, "operator", "secret")
	master.SetInput("master1port2", 0x43, 0x66, 0x33, 0x33, 0x00, 0x2a)
	master.SetParameter("master1port2", "16", 'S', 'N', '1', 0)
	t.Setenv("IOLINK_USER", "operator")
	t.Setenv("IOLINK_PASSWORD", "secret")
	store := secrets.Store{{AID: "urn:aid", Interface: "InterfaceIOLINK", Scheme: "basic_sc", Origin: master.URL,
		Username: secrets.Secret{Env: "IOLINK_USER"}, Password: secrets.Secret{Env: "IOLINK_PASSWORD"}}}
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	device := func(path, method, typ string, l aid.IOLink) *aid.Property {
		return &aid.Property{AIDSubmodelID: "urn:aid", Interface: "InterfaceIOLINK", Binding: aid.BindingIOLink, Type: typ,
			Security: map[string]string{"basic_sc": "basic"}, Href: master.URL + "/iolink/v1/devices/master1port2" + path,
			Method: method, ContentType: "application/json", IOLink: &l}
	}
	ctx := context.Background()

	voltage := device("/processdata/getdata/value?format=byteArray", "GET", "number", aid.IOLink{IOLinkField: aid.IOLinkField{Kind: "float32", Size: 4}})
	count := device("/processdata/getdata/value?format=byteArray", "GET", "integer", aid.IOLink{IOLinkField: aid.IOLinkField{Kind: "uint", Size: 2, ByteOffset: 4}})
	if v, err := pool.Read(ctx, plan.Source{ID: "v", Device: voltage}); err != nil || v != 230.2 {
		t.Errorf("voltage: %v, %v", v, err)
	}
	if v, err := pool.Read(ctx, plan.Source{ID: "c", Device: count}); err != nil || v != 42.0 {
		t.Errorf("count: %v, %v", v, err)
	}
	serial := device("/parameters/16/value?format=byteArray", "GET", "string", aid.IOLink{Parameter: true, IOLinkField: aid.IOLinkField{Kind: "string"}})
	if v, err := pool.Read(ctx, plan.Source{ID: "s", Device: serial}); err != nil || v != "SN1" {
		t.Errorf("serial: %v, %v", v, err)
	}
	master.SetValid(false)
	if _, err := pool.Read(ctx, plan.Source{ID: "v", Device: voltage}); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Errorf("invalid process data: %v", err)
	}
	missing := device("/parameters/99/value?format=byteArray", "GET", "string", aid.IOLink{Parameter: true, IOLinkField: aid.IOLinkField{Kind: "string"}})
	if _, err := pool.Read(ctx, plan.Source{ID: "m", Device: missing}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("missing parameter: %v", err)
	}

	setpoint := device("/processdata/value", "POST", "integer", aid.IOLink{IOLinkField: aid.IOLinkField{Kind: "int", Size: 2}})
	r, o := write(t, pool, setpoint, -2.0)
	if o.Result != Written || r.Method != "POST" || r.Payload != `{"iolink":{"valid":true,"value":[255,254]}}` || !reflect.DeepEqual(master.Output("master1port2"), []byte{0xff, 0xfe}) {
		t.Errorf("process data: %+v, %+v, %v", r, o, master.Output("master1port2"))
	}
	name := device("/parameters/16/value", "POST", "string", aid.IOLink{Parameter: true, IOLinkField: aid.IOLinkField{Kind: "string", ByteLength: 4}})
	if r, o := write(t, pool, name, "SN2"); o.Result != Written || r.Payload != `{"value":[83,78,50,0]}` || string(master.Parameter("master1port2", "16")) != "SN2\x00" {
		t.Errorf("parameter: %+v, %+v", r, o)
	}
	// The master refuses a value of another length, with its error code.
	short := device("/parameters/16/value", "POST", "string", aid.IOLink{Parameter: true, IOLinkField: aid.IOLinkField{Kind: "string", ByteLength: 2}})
	if _, o := write(t, pool, short, "S"); o.Result != Refused || !strings.Contains(o.Answer, `"code":206`) {
		t.Errorf("refused: %+v", o)
	}
	if _, err := pool.Prepare(ctx, setpoint, 1e6); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("out of range: %v", err)
	}
}
