// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package snmpsim is a minimal SNMPv1 and SNMPv2c agent for the tests. It
// answers GET and SET of single objects. The read community may GET, the
// write community GET and SET; a request with another community gets no
// answer, as from a real agent.
package snmpsim

import (
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/gosnmp/gosnmp"
)

// Agent serves objects by OID.
type Agent struct {
	Addr string // host:port, on 127.0.0.1

	read, write string
	conn        net.PacketConn

	mu       sync.Mutex
	objects  map[string]gosnmp.SnmpPDU
	writable map[string]bool
	requests int
	status   gosnmp.SNMPError // the answer to each SET, if not NoError
}

// New starts an agent with the communities until the test ends.
func New(t testing.TB, read, write string) *Agent {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{Addr: conn.LocalAddr().String(), read: read, write: write, conn: conn,
		objects: map[string]gosnmp.SnmpPDU{}, writable: map[string]bool{}}
	t.Cleanup(func() { _ = conn.Close() })
	go a.serve()
	return a
}

// Set sets an object, such as Integer and an int, Gauge32 and a uint32, or
// OctetString and a []byte; writable lets a SET change it.
func (a *Agent) Set(oid string, t gosnmp.Asn1BER, value any, writable bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	oid = strings.TrimPrefix(oid, ".")
	a.objects[oid] = gosnmp.SnmpPDU{Name: oid, Type: t, Value: value}
	a.writable[oid] = writable
}

// Value gives the value of an object, nil if the agent has none.
func (a *Agent) Value(oid string) any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.objects[strings.TrimPrefix(oid, ".")].Value
}

// FailSets makes the agent answer each SET with the error status, such as
// GenErr; NoError sets again.
func (a *Agent) FailSets(status gosnmp.SNMPError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status = status
}

// Requests gives how many requests the agent answered.
func (a *Agent) Requests() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.requests
}

func (a *Agent) serve() {
	codec := &gosnmp.GoSNMP{}
	buf := make([]byte, 65535)
	for {
		n, from, err := a.conn.ReadFrom(buf)
		if err != nil {
			return
		}
		req, err := codec.SnmpDecodePacket(buf[:n])
		if err != nil || req.Community != a.read && req.Community != a.write {
			continue
		}
		resp := a.answer(req)
		if b, err := resp.MarshalMsg(); err == nil {
			_, _ = a.conn.WriteTo(b, from)
		}
	}
}

func (a *Agent) answer(req *gosnmp.SnmpPacket) *gosnmp.SnmpPacket {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests++
	v1 := req.Version == gosnmp.Version1
	resp := *req
	resp.PDUType = gosnmp.GetResponse
	resp.Variables = nil
	fail := func(i int, v2, v1Status gosnmp.SNMPError) *gosnmp.SnmpPacket {
		resp.Error, resp.ErrorIndex, resp.Variables = v2, uint8(i+1), req.Variables
		if v1 {
			resp.Error = v1Status
		}
		return &resp
	}
	for i, v := range req.Variables {
		oid := strings.TrimPrefix(v.Name, ".")
		object, ok := a.objects[oid]
		switch {
		case req.PDUType == gosnmp.GetRequest && ok:
			resp.Variables = append(resp.Variables, object)
		case req.PDUType == gosnmp.GetRequest && v1:
			return fail(i, gosnmp.NoSuchName, gosnmp.NoSuchName)
		case req.PDUType == gosnmp.GetRequest:
			resp.Variables = append(resp.Variables, gosnmp.SnmpPDU{Name: oid, Type: gosnmp.NoSuchObject})
		case req.PDUType != gosnmp.SetRequest:
			return fail(i, gosnmp.GenErr, gosnmp.GenErr)
		case a.status != gosnmp.NoError:
			return fail(i, a.status, a.status)
		case req.Community != a.write:
			return fail(i, gosnmp.NoAccess, gosnmp.NoSuchName)
		case !ok:
			return fail(i, gosnmp.NoCreation, gosnmp.NoSuchName)
		case !a.writable[oid]:
			return fail(i, gosnmp.NotWritable, gosnmp.NoSuchName)
		case v.Type != object.Type:
			return fail(i, gosnmp.WrongType, gosnmp.BadValue)
		default:
			a.objects[oid] = gosnmp.SnmpPDU{Name: oid, Type: v.Type, Value: v.Value}
			resp.Variables = append(resp.Variables, v)
		}
	}
	return &resp
}
