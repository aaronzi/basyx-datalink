// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
	"github.com/eclipse-basyx/basyx-datalink/internal/snmpsim"
	"github.com/gosnmp/gosnmp"
)

// snmpProperty is a property of the agent at host:port, with the psk
// scheme psk_sc if community is set.
func snmpProperty(host, oid, typ, version, community string) *aid.Property {
	security := map[string]string{"nosec_sc": "nosec"}
	if community != "" {
		security = map[string]string{community: "psk"}
	}
	return &aid.Property{AIDSubmodelID: "urn:aid", Interface: "InterfaceSNMP", Binding: aid.BindingSNMP, Type: typ, Security: security,
		Href: "snmp://" + host + "/" + oid, SNMP: &aid.SNMP{Host: host, OID: oid, Version: version, Community: community}}
}

// snmpPool is a pool that reaches 127.0.0.1, with the community
// "private" bound to psk_sc of urn:aid's InterfaceSNMP at host.
func snmpPool(t *testing.T, host string) *Pool {
	t.Helper()
	t.Setenv("SNMP_COMMUNITY", "private")
	store := secrets.Store{{AID: "urn:aid", Interface: "InterfaceSNMP", Scheme: "psk_sc", Origin: "snmp://" + host,
		Key: secrets.Secret{Env: "SNMP_COMMUNITY"}}}
	return NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestReadSNMP(t *testing.T) {
	agent := snmpsim.New(t, "public", "private")
	agent.Set("1.3.6.1.2.1.1.5.0", gosnmp.OctetString, []byte("switch-7"), false)
	agent.Set("1.3.6.1.2.1.1.3.0", gosnmp.TimeTicks, uint32(4200), false)
	agent.Set("1.3.6.1.4.1.1.1.0", gosnmp.Integer, -21, false)
	agent.Set("1.3.6.1.4.1.1.2.0", gosnmp.OctetString, []byte("21.5"), false)
	agent.Set("1.3.6.1.4.1.1.3.0", gosnmp.OctetString, []byte{0xff, 0x00}, false)
	agent.Set("1.3.6.1.4.1.1.4.0", gosnmp.Counter64, uint64(1)<<60, false)
	agent.Set("1.3.6.1.4.1.1.5.0", gosnmp.OctetString, []byte(" 21.5\x00\x00"), false)
	agent.Set("1.3.6.1.4.1.1.6.0", gosnmp.OctetString, []byte("switch\x00"), false)
	agent.Set("1.3.6.1.2.1.1.1.0", gosnmp.OctetString, []byte("rev1\r\nboot2\tok"), false)                    // tab and line breaks are text
	agent.Set("1.3.6.1.2.1.2.2.1.6.1", gosnmp.OctetString, []byte{0x00, 0x1b, 0x21, 0x3a, 0x4f, 0x5c}, false) // a MAC address that is valid UTF-8
	agent.Set("1.3.6.1.2.1.4.20.1.1.10", gosnmp.IPAddress, "10.0.0.7", false)
	pool := snmpPool(t, agent.Addr)
	cases := []struct {
		oid, typ, version, community string
		want                         any // or the error
	}{
		{"1.3.6.1.2.1.1.5.0", "string", "2c", "", "switch-7"},
		{"1.3.6.1.2.1.1.3.0", "integer", "2c", "", 4200.0},
		{"1.3.6.1.4.1.1.1.0", "number", "1", "", -21.0},
		{"1.3.6.1.4.1.1.1.0", "", "2c", "psk_sc", -21.0},
		{"1.3.6.1.4.1.1.2.0", "number", "2c", "", 21.5},
		{"1.3.6.1.4.1.1.5.0", "number", "2c", "", 21.5},
		{"1.3.6.1.4.1.1.6.0", "string", "2c", "", "switch"},
		{"1.3.6.1.2.1.1.1.0", "string", "2c", "", "rev1\r\nboot2\tok"},
		{"1.3.6.1.2.1.4.20.1.1.10", "string", "2c", "", "10.0.0.7"},
		{"1.3.6.1.4.1.1.3.0", "string", "2c", "", "is not text"},
		{"1.3.6.1.2.1.2.2.1.6.1", "string", "2c", "", "is not text"},
		{"1.3.6.1.4.1.1.4.0", "integer", "2c", "", "outside the integers"},
		{"1.3.6.1.4.1.9.9.0", "integer", "2c", "", "has no object at 1.3.6.1.4.1.9.9.0 (NoSuchObject)"},
		{"1.3.6.1.4.1.9.9.0", "integer", "1", "", "the agent answers NoSuchName"},
	}
	for _, c := range cases {
		src := plan.Source{ID: "s", Device: snmpProperty(agent.Addr, c.oid, c.typ, c.version, c.community)}
		got, err := pool.Read(context.Background(), src)
		if want, ok := c.want.(string); ok && strings.Contains(want, " ") {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, %v, want %q", c.oid, got, err, want)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s v%s: got %#v, %v, want %#v", c.oid, c.version, got, err, c.want)
		}
	}
}

// TestReadSNMPUnanswered: an agent drops a request with a community it does
// not know, so the read times out, and the request reached only the
// allowlist's addresses.
func TestReadSNMPUnanswered(t *testing.T) {
	agent := snmpsim.New(t, "public", "private")
	agent.Set("1.3.6.1.2.1.1.5.0", gosnmp.OctetString, []byte("switch-7"), false)
	timeout := snmpTimeout
	snmpTimeout = 200 * time.Millisecond
	t.Cleanup(func() { snmpTimeout = timeout })

	t.Setenv("WRONG", "guess")
	pool := snmpPool(t, agent.Addr)
	pool.secrets[0].Key.Env = "WRONG"
	d := snmpProperty(agent.Addr, "1.3.6.1.2.1.1.5.0", "string", "2c", "psk_sc")
	if _, err := pool.Read(context.Background(), plan.Source{ID: "s", Device: d}); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("wrong community: %v", err)
	}

	elsewhere := NewPool(netguard.New(nil), nil, aasclient.Repository{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d = snmpProperty(agent.Addr, "1.3.6.1.2.1.1.5.0", "string", "2c", "")
	if _, err := elsewhere.Read(context.Background(), plan.Source{ID: "s", Device: d}); !errors.Is(err, netguard.ErrDenied) {
		t.Errorf("outside the allowlist: %v", err)
	}
	if n := agent.Requests(); n != 0 {
		t.Errorf("the agent answered %d requests", n)
	}

	unbound := snmpProperty(agent.Addr, "1.3.6.1.2.1.1.5.0", "string", "2c", "other_sc")
	if _, err := pool.Read(context.Background(), plan.Source{ID: "s", Device: unbound}); err == nil || !strings.Contains(err.Error(), "no credential is bound to other_sc") {
		t.Errorf("unbound scheme: %v", err)
	}
}

func TestWriteSNMP(t *testing.T) {
	agent := snmpsim.New(t, "public", "private")
	agent.Set("1.3.6.1.4.1.1.1.0", gosnmp.Integer, 0, true)
	agent.Set("1.3.6.1.4.1.1.2.0", gosnmp.OctetString, []byte(""), true)
	agent.Set("1.3.6.1.4.1.1.3.0", gosnmp.Gauge32, uint32(0), true)
	agent.Set("1.3.6.1.4.1.1.4.0", gosnmp.Integer, 0, false)
	agent.Set("1.3.6.1.4.1.1.5.0", gosnmp.Counter32, uint32(0), true)
	agent.Set("1.3.6.1.4.1.1.6.0", gosnmp.Null, nil, true)
	pool := snmpPool(t, agent.Addr)
	set := func(oid, typ string) *aid.Property { return snmpProperty(agent.Addr, oid, typ, "2c", "psk_sc") }

	r, o := write(t, pool, set("1.3.6.1.4.1.1.1.0", "integer"), -7.0)
	if o.Result != Written || r.DataType != "Integer" || r.Payload != "-7" || r.Target != "snmp://"+agent.Addr+"/1.3.6.1.4.1.1.1.0" || agent.Value("1.3.6.1.4.1.1.1.0") != -7 {
		t.Errorf("integer: %+v, %+v, %v", r, o, agent.Value("1.3.6.1.4.1.1.1.0"))
	}
	if _, o := write(t, pool, set("1.3.6.1.4.1.1.2.0", "string"), "eco"); o.Result != Written || string(agent.Value("1.3.6.1.4.1.1.2.0").([]byte)) != "eco" {
		t.Errorf("string: %+v, %v", o, agent.Value("1.3.6.1.4.1.1.2.0"))
	}
	// A number in an OCTET STRING is its lexical form, which a read parses back.
	if r, o := write(t, pool, set("1.3.6.1.4.1.1.2.0", "number"), 21.5); o.Result != Written || r.Payload != "21.5" || string(agent.Value("1.3.6.1.4.1.1.2.0").([]byte)) != "21.5" {
		t.Errorf("number in a string: %+v, %+v", r, o)
	}
	// A type that can not be set is not kept: once the agent has the
	// object, the next write reads its type again.
	if _, err := pool.Prepare(context.Background(), set("1.3.6.1.4.1.1.6.0", "integer"), 1.0); err == nil || !strings.Contains(err.Error(), "Null can not be set") {
		t.Errorf("Null: %v", err)
	}
	agent.Set("1.3.6.1.4.1.1.6.0", gosnmp.Integer, 0, true)
	if _, o := write(t, pool, set("1.3.6.1.4.1.1.6.0", "integer"), 1.0); o.Result != Written {
		t.Errorf("after Null: %+v", o)
	}
	if r, o := write(t, pool, set("1.3.6.1.4.1.1.3.0", "integer"), 4e9); o.Result != Written || r.DataType != "Gauge32" || fmt.Sprint(agent.Value("1.3.6.1.4.1.1.3.0")) != "4000000000" {
		t.Errorf("gauge: %+v, %+v, %v", r, o, agent.Value("1.3.6.1.4.1.1.3.0"))
	}

	// Values that do not fit the object's type are refused before anything is sent.
	for _, c := range []struct {
		oid   string
		value any
		want  string
	}{
		{"1.3.6.1.4.1.1.3.0", -1.0, "does not fit an object of type Gauge32"},
		{"1.3.6.1.4.1.1.1.0", 1.5, "does not fit an object of type Integer"},
		{"1.3.6.1.4.1.1.1.0", 3e9, "does not fit an object of type Integer"},
		{"1.3.6.1.4.1.1.5.0", 1.0, "an object of type Counter32 can not be set"},
		{"1.3.6.1.4.1.9.9.0", 1.0, "reading the type"},
	} {
		_, err := pool.Prepare(context.Background(), set(c.oid, ""), c.value)
		if err == nil || !strings.Contains(err.Error(), c.want) || NotSent(err) {
			t.Errorf("%s %v: %v", c.oid, c.value, err)
		}
	}

	// The agent refuses: an object that is not writable, and a SET with the
	// read community.
	if _, o := write(t, pool, set("1.3.6.1.4.1.1.4.0", "integer"), 1.0); o.Result != Refused || o.Answer != "the agent answers NotWritable" || !o.Reached {
		t.Errorf("not writable: %+v", o)
	}
	public := snmpProperty(agent.Addr, "1.3.6.1.4.1.1.1.0", "integer", "1", "")
	if _, o := write(t, pool, public, 1.0); o.Result != Refused || o.Answer != "the agent answers NoSuchName" {
		t.Errorf("read community, SNMPv1: %+v", o)
	}

	// Statuses that say the agent could not take the value now are failures,
	// which the writer tries again.
	for _, status := range []gosnmp.SNMPError{gosnmp.GenErr, gosnmp.ResourceUnavailable, gosnmp.CommitFailed, gosnmp.UndoFailed} {
		agent.FailSets(status)
		if _, o := write(t, pool, set("1.3.6.1.4.1.1.1.0", "integer"), 2.0); o.Result != Failed || !o.Reached || !strings.Contains(o.Err.Error(), status.String()) {
			t.Errorf("%v: %+v", status, o)
		}
	}
	// tooBig does not change for the same value.
	agent.FailSets(gosnmp.TooBig)
	if _, o := write(t, pool, set("1.3.6.1.4.1.1.1.0", "integer"), 2.0); o.Result != Refused || o.Answer != "the agent answers TooBig" {
		t.Errorf("tooBig: %+v", o)
	}
}

// TestWriteSNMPUnanswered: a SET without an answer failed and may have
// reached the agent; one the allowlist stops did not.
func TestWriteSNMPUnanswered(t *testing.T) {
	agent := snmpsim.New(t, "public", "private")
	agent.Set("1.3.6.1.4.1.1.1.0", gosnmp.Integer, 0, true)
	timeout := snmpTimeout
	snmpTimeout = 200 * time.Millisecond
	t.Cleanup(func() { snmpTimeout = timeout })
	pool := snmpPool(t, agent.Addr)
	d := snmpProperty(agent.Addr, "1.3.6.1.4.1.1.1.0", "integer", "2c", "psk_sc")
	r, err := pool.Prepare(context.Background(), d, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SNMP_COMMUNITY", "guess")
	if o := pool.Send(context.Background(), d, r); o.Result != Failed || !o.Reached {
		t.Errorf("unanswered: %+v", o)
	}

	elsewhere := NewPool(netguard.New(nil), nil, aasclient.Repository{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := elsewhere.Prepare(context.Background(), snmpProperty(agent.Addr, "1.3.6.1.4.1.1.1.0", "integer", "2c", ""), 1.0); !NotSent(err) {
		t.Errorf("outside the allowlist: %v", err)
	}
}

// TestSNMPValue: what an agent can send that DataLink does not read
// exactly is an error, and an Opaque float is its shortest decimal.
func TestSNMPValue(t *testing.T) {
	d := snmpProperty("h:161", "1.3.6.1.4.1.1.1.0", "number", "2c", "")
	cases := []struct {
		v    gosnmp.SnmpPDU
		want any // or the error
	}{
		{gosnmp.SnmpPDU{Type: gosnmp.Counter64, Value: uint64(1<<53 - 1)}, float64(1<<53 - 1)},
		{gosnmp.SnmpPDU{Type: gosnmp.Counter64, Value: uint64(1<<53 + 1)}, "outside the integers DataLink reads exactly"},
		{gosnmp.SnmpPDU{Type: gosnmp.OpaqueFloat, Value: float32(0.1)}, 0.1},
		{gosnmp.SnmpPDU{Type: gosnmp.IPAddress, Value: nil}, "no value"},
	}
	for _, c := range cases {
		got, err := snmpValue(d, c.v)
		if want, ok := c.want.(string); ok {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%v %v: got %v, %v", c.v.Type, c.v.Value, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%v %v: got %v, %v", c.v.Type, c.v.Value, got, err)
		}
	}
}

// TestSNMPBreakerPerCommunity: requests with a community the agent drops
// open the breaker of that community only.
func TestSNMPBreakerPerCommunity(t *testing.T) {
	agent := snmpsim.New(t, "public", "private")
	agent.Set("1.3.6.1.2.1.1.5.0", gosnmp.OctetString, []byte("switch-7"), false)
	timeout := snmpTimeout
	snmpTimeout = 100 * time.Millisecond
	t.Cleanup(func() { snmpTimeout = timeout })
	t.Setenv("WRONG", "guess")
	pool := snmpPool(t, agent.Addr)
	pool.secrets[0].Key.Env = "WRONG"
	wrong := plan.Source{ID: "s", Device: snmpProperty(agent.Addr, "1.3.6.1.2.1.1.5.0", "string", "2c", "psk_sc")}
	for range breakerFailures + 1 {
		_, _ = pool.Read(context.Background(), wrong)
	}
	if _, err := pool.Read(context.Background(), wrong); err == nil || !strings.Contains(err.Error(), "not tried again yet") {
		t.Fatalf("the breaker of the wrong community is not open: %v", err)
	}
	public := plan.Source{ID: "s", Device: snmpProperty(agent.Addr, "1.3.6.1.2.1.1.5.0", "string", "2c", "")}
	if got, err := pool.Read(context.Background(), public); err != nil || got != "switch-7" {
		t.Errorf("public: %v, %v", got, err)
	}
}
