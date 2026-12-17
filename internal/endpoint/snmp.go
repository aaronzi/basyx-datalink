// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/gosnmp/gosnmp"
)

// snmpTimeout is how long an SNMP request waits for the agent's answer. A
// variable for tests.
var snmpTimeout = 5 * time.Second

// snmpRefusal is an answer of the agent that refuses the request for good,
// such as an error status of notWritable or no object at the OID.
type snmpRefusal struct{ error }

func (r snmpRefusal) Unwrap() error { return r.error }

// community gives the community string: the key bound to the property's psk
// scheme, else public.
func (p *Pool) community(d *aid.Property) (string, error) {
	if d.SNMP.Community == "" {
		return "public", nil
	}
	return p.secrets.Key(d.AIDSubmodelID, d.Interface, d.SNMP.Community, d.Href)
}

// snmpRequest sends one request to the agent of the property, over a UDP
// socket of its own: SNMP keeps no connection that the pool could share.
// Its errors from the agent's answers are answers.
func (p *Pool) snmpRequest(ctx context.Context, d *aid.Property, community string, send func(*gosnmp.GoSNMP) (*gosnmp.SnmpPacket, error)) (gosnmp.SnmpPDU, error) {
	host, portText, err := net.SplitHostPort(d.SNMP.Host)
	if err != nil {
		return gosnmp.SnmpPDU{}, err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return gosnmp.SnmpPDU{}, fmt.Errorf("port %q: %w", portText, err)
	}
	dialer := p.guard.Dialer(host, int(port))
	c := &gosnmp.GoSNMP{
		Target: host, Port: uint16(port), Community: community, Version: gosnmp.Version2c,
		Timeout: snmpTimeout, Retries: 0, Context: ctx, MaxOids: 1,
		Control: func(network, address string, conn syscall.RawConn) error {
			return dialer.ControlContext(ctx, network, address, conn)
		},
	}
	if d.SNMP.Version == "1" {
		c.Version = gosnmp.Version1
	}
	if err := c.Connect(); err != nil {
		return gosnmp.SnmpPDU{}, err
	}
	defer c.Conn.Close()
	resp, err := send(c)
	if err != nil {
		return gosnmp.SnmpPDU{}, err
	}
	switch resp.Error {
	case gosnmp.NoError:
	case gosnmp.GenErr, gosnmp.ResourceUnavailable, gosnmp.CommitFailed, gosnmp.UndoFailed:
		return gosnmp.SnmpPDU{}, answer{fmt.Errorf("the agent answers %v", resp.Error)}
	default:
		return gosnmp.SnmpPDU{}, answer{snmpRefusal{fmt.Errorf("the agent answers %v", resp.Error)}}
	}
	if len(resp.Variables) != 1 {
		return gosnmp.SnmpPDU{}, answer{fmt.Errorf("%d variables for one OID", len(resp.Variables))}
	}
	v := resp.Variables[0]
	switch v.Type {
	case gosnmp.NoSuchObject, gosnmp.NoSuchInstance, gosnmp.EndOfMibView:
		return gosnmp.SnmpPDU{}, answer{snmpRefusal{fmt.Errorf("the agent has no object at %s (%v)", d.SNMP.OID, v.Type)}}
	}
	return v, nil
}

// snmpBreaker keys the circuit breaker by agent, version and community: an
// agent drops the requests of a version or community it does not take
// without an answer, which must not stop the others.
func snmpBreaker(d *aid.Property) string {
	return "snmp " + d.SNMP.Host + "\x00" + d.SNMP.Version + "\x00" + d.AIDSubmodelID + "\x00" + d.Interface + "\x00" + d.SNMP.Community
}

func (p *Pool) fetchSNMP(ctx context.Context, d *aid.Property) (gosnmp.SnmpPDU, error) {
	community, err := p.community(d)
	if err != nil {
		return gosnmp.SnmpPDU{}, err
	}
	got, err := p.guarded(ctx, snmpBreaker(d), d.Href, func() (any, error) {
		return p.snmpRequest(ctx, d, community, func(c *gosnmp.GoSNMP) (*gosnmp.SnmpPacket, error) {
			return c.Get([]string{d.SNMP.OID})
		})
	})
	if err != nil {
		return gosnmp.SnmpPDU{}, fmt.Errorf("%s: %w", d.Href, err)
	}
	return got.(gosnmp.SnmpPDU), nil
}

// snmpValue gives the value of a variable as DataLink reads it: a number
// for the integer types, text for an OCTET STRING, an IP address or an
// OID, then converted to the property's type.
func snmpValue(d *aid.Property, v gosnmp.SnmpPDU) (any, error) {
	var x any
	switch v.Type {
	case gosnmp.Integer, gosnmp.Counter32, gosnmp.Gauge32, gosnmp.TimeTicks, gosnmp.Uinteger32, gosnmp.Counter64:
		n := gosnmp.ToBigInt(v.Value)
		// Beyond 2^53 a float64 rounds integers, as Modbus and OPC UA refuse too.
		if n.CmpAbs(big.NewInt(1<<53-1)) > 0 {
			return nil, fmt.Errorf("%s: %v is outside the integers DataLink reads exactly", d.Href, n)
		}
		x, _ = n.Float64()
	case gosnmp.OpaqueFloat, gosnmp.OpaqueDouble:
		var err error
		if x, err = plainValue(v.Value); err != nil {
			return nil, fmt.Errorf("%s: %w", d.Href, err)
		}
	case gosnmp.OctetString:
		b, _ := v.Value.([]byte)
		// Padded as text/plain is, or ended by NULs as Modbus strings are.
		s := strings.TrimSpace(strings.TrimRight(string(b), "\x00"))
		// Binary values, such as a MAC address, are often valid UTF-8 too.
		if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n' }) {
			return nil, fmt.Errorf("%s: an OCTET STRING of %d bytes that is not text", d.Href, len(b))
		}
		x = s
	case gosnmp.IPAddress, gosnmp.ObjectIdentifier:
		s, ok := v.Value.(string)
		if !ok {
			return nil, fmt.Errorf("%s: no value", d.Href)
		}
		x = s
	default:
		return nil, fmt.Errorf("%s: a value of type %v can not be read", d.Href, v.Type)
	}
	got, err := convert(x, d.Type)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.Href, err)
	}
	return got, nil
}

// prepareSNMP converts the value to the type of the agent's object, which
// a GET reads once per pool.
func (p *Pool) prepareSNMP(ctx context.Context, d *aid.Property, r *Request, v any) error {
	key := "snmp\x00" + d.Href
	typ, ok := p.dataTypes.Load(key)
	if !ok {
		pdu, err := p.fetchSNMP(ctx, d)
		var refusal snmpRefusal
		switch {
		case errors.As(err, &refusal):
			return fmt.Errorf("reading the type: %w", err)
		case err != nil:
			return notSent{fmt.Errorf("reading the type: %w", err)}
		}
		typ = pdu.Type
		// shortcut: an object's type is read once per process; an agent
		// that changes it needs a restart of DataLink. A type that can not
		// be set, such as Null, is read again by the next write.
		if settable(pdu.Type) {
			p.dataTypes.Store(key, typ)
		}
	}
	t := typ.(gosnmp.Asn1BER)
	x, err := snmpConvert(t, v)
	if err != nil {
		return fmt.Errorf("%s: %w", d.Href, err)
	}
	r.DataType, r.Payload = t.String(), lexical(v)
	r.snmp = &gosnmp.SnmpPDU{Name: d.SNMP.OID, Type: t, Value: x}
	return nil
}

// settable tells whether DataLink sets objects of a type. Counters are
// read-only in SMIv2.
func settable(t gosnmp.Asn1BER) bool {
	return slices.Contains([]gosnmp.Asn1BER{gosnmp.OctetString, gosnmp.Integer, gosnmp.Gauge32, gosnmp.TimeTicks, gosnmp.Uinteger32}, t)
}

// snmpConvert converts a value to an SNMP type that can be set, with a
// range check.
func snmpConvert(t gosnmp.Asn1BER, v any) (any, error) {
	misfit := fmt.Errorf("%s does not fit an object of type %v", describe(v), t)
	switch t {
	case gosnmp.OctetString:
		return lexical(v), nil // as text/plain, the inverse of reading text
	case gosnmp.Integer:
		if f, ok := v.(float64); ok && f == math.Trunc(f) && f >= math.MinInt32 && f <= math.MaxInt32 {
			return int(f), nil
		}
	case gosnmp.Gauge32, gosnmp.TimeTicks, gosnmp.Uinteger32:
		if f, ok := v.(float64); ok && f == math.Trunc(f) && f >= 0 && f <= math.MaxUint32 {
			return uint32(f), nil
		}
	default:
		return nil, fmt.Errorf("an object of type %v can not be set", t)
	}
	return nil, misfit
}

func (p *Pool) sendSNMP(ctx context.Context, d *aid.Property, r *Request) Outcome {
	community, err := p.community(d)
	if err != nil {
		return failed(err, false)
	}
	reached := false
	_, err = p.guarded(ctx, snmpBreaker(d), d.Href, func() (any, error) {
		return p.snmpRequest(ctx, d, community, func(c *gosnmp.GoSNMP) (*gosnmp.SnmpPacket, error) {
			reached = true
			return c.Set([]gosnmp.SnmpPDU{*r.snmp})
		})
	})
	var refusal snmpRefusal
	switch {
	case err == nil:
		return Outcome{Result: Written, Reached: true}
	case errors.As(err, &refusal):
		return refused(refusal.Error(), fmt.Errorf("%s: %w", d.Href, err))
	}
	// Such as no answer: the request may have arrived.
	return failed(fmt.Errorf("%s: %w", d.Href, err), reached)
}
