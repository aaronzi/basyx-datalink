// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
)

// modbusIdle is how long a Modbus connection stays open without a read, so
// that a device no plan reads any more is disconnected. A variable for tests.
var modbusIdle = time.Minute

// After a failed connection or read, a device is not dialed again for a
// backoff from modbusBackoff, doubled up to 30 seconds. A variable for tests.
var modbusBackoff = time.Second

// modbusConn is the connection to one host and unit. Its reads are
// serialized, as most devices handle one request at a time.
type modbusConn struct {
	// lock is held by the running read. Unlike a mutex, a read whose plan
	// stops can give up waiting for it.
	lock  chan struct{}
	conn  net.Conn
	id    uint16 // the last transaction ID
	idle  *time.Timer
	wait  time.Duration // the current backoff, 0 after a read that worked
	retry time.Time     // no dial before
	err   error         // the failure that started the backoff
}

// ModbusException is an exception response of the device, such as for an
// address it does not have.
type ModbusException byte

func (e ModbusException) Error() string {
	names := map[ModbusException]string{1: "illegal function", 2: "illegal data address", 3: "illegal data value",
		4: "server device failure", 6: "server device busy", 10: "gateway path unavailable", 11: "gateway target failed to respond"}
	if name, ok := names[e]; ok {
		return fmt.Sprintf("Modbus exception %d (%s)", byte(e), name)
	}
	return fmt.Sprintf("Modbus exception %d", byte(e))
}

func (p *Pool) fetchModbus(ctx context.Context, d *aid.Property) ([]byte, error) {
	m := d.Modbus
	key := fmt.Sprintf("%s/%d", m.Host, m.Unit)
	p.mu.Lock()
	c := p.modbus[key]
	if c == nil {
		c = &modbusConn{lock: make(chan struct{}, 1)}
		p.modbus[key] = c
	}
	p.mu.Unlock()
	data, err := c.read(ctx, p.guard, m)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.Href, err)
	}
	return data, nil
}

func decodeModbusValue(d *aid.Property, data []byte) (any, error) {
	v, err := decodeModbus(d.Modbus, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.Href, err)
	}
	return convert(v, d.Type)
}

// read sends one read request and gives the data bytes of the response. A
// connection that fails is closed and dialed again after the backoff; until
// then reads fail at once with the error that started it.
func (c *modbusConn) read(ctx context.Context, guard *netguard.Guard, m *aid.Modbus) ([]byte, error) {
	select {
	case c.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.lock }()
	if err := ctx.Err(); err != nil { // a stopped plan sends nothing more
		return nil, err
	}
	if c.idle != nil {
		c.idle.Stop()
	}
	defer func() { c.idle = time.AfterFunc(modbusIdle, c.close) }()

	deadline := time.Now().Add(m.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if c.conn == nil {
		if time.Now().Before(c.retry) {
			return nil, c.err
		}
		dctx, cancel := context.WithDeadline(ctx, deadline)
		conn, err := guard.DialContext(dctx, "tcp", m.Host)
		cancel()
		if ctx.Err() != nil {
			if conn != nil { // dialed just before the cancel
				_ = conn.Close()
			}
			return nil, ctx.Err()
		}
		if err != nil {
			c.fail(err)
			return nil, err
		}
		c.conn = conn
		connections.Add(context.Background(), 1, modbusConnection)
	}
	conn := c.conn
	_ = conn.SetDeadline(deadline)
	c.id++
	// A cancel ends the exchange at once rather than after the timeout.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	data, err := exchange(conn, c.id, m)
	if !stop() {
		// The cancel may still move the deadline of the next read, so the
		// connection is not used again.
		_ = conn.Close()
		c.conn = nil
		connections.Add(context.Background(), -1, modbusConnection)
		return nil, ctx.Err()
	}
	var exception ModbusException
	if err != nil && !errors.As(err, &exception) {
		_ = c.conn.Close()
		c.conn = nil
		connections.Add(context.Background(), -1, modbusConnection)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		c.fail(err)
		return nil, err
	}
	c.wait = 0
	return data, err
}

// fail starts or doubles the backoff, with jitter so that the plans of
// many devices do not dial again at the same moment.
func (c *modbusConn) fail(err error) {
	c.wait = min(max(2*c.wait, modbusBackoff), 30*time.Second)
	c.retry = time.Now().Add(c.wait/2 + rand.N(c.wait/2+1))
	c.err = err
}

func (c *modbusConn) close() {
	c.lock <- struct{}{}
	defer func() { <-c.lock }()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
		connections.Add(context.Background(), -1, modbusConnection)
	}
}

// exchange writes a read request in Modbus TCP framing (MBAP header and
// PDU) and reads its response.
func exchange(conn net.Conn, id uint16, m *aid.Modbus) ([]byte, error) {
	req := make([]byte, 12)
	binary.BigEndian.PutUint16(req[0:], id)
	binary.BigEndian.PutUint16(req[4:], 6) // unit, function, address, quantity
	req[6], req[7] = m.Unit, m.Function
	binary.BigEndian.PutUint16(req[8:], m.Address)
	binary.BigEndian.PutUint16(req[10:], m.Quantity)
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}

	header := make([]byte, 7)
	if _, err := io.ReadFull(conn, header); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint16(header[4:])
	if binary.BigEndian.Uint16(header[0:]) != id || binary.BigEndian.Uint16(header[2:]) != 0 ||
		length < 3 || length > 254 || header[6] != m.Unit {
		return nil, fmt.Errorf("invalid Modbus TCP response header % x", header)
	}
	pdu := make([]byte, length-1)
	if _, err := io.ReadFull(conn, pdu); err != nil {
		return nil, err
	}
	switch {
	case pdu[0] == m.Function|0x80:
		return nil, ModbusException(pdu[1])
	case pdu[0] != m.Function:
		return nil, fmt.Errorf("response for function %d, not %d", pdu[0], m.Function)
	}
	size := 2 * int(m.Quantity)
	if m.Function == aid.ReadCoils || m.Function == aid.ReadDiscreteInputs {
		size = (int(m.Quantity) + 7) / 8
	}
	if int(pdu[1]) != size || len(pdu) != 2+size {
		return nil, fmt.Errorf("response with %d data bytes, want %d", len(pdu)-2, size)
	}
	return pdu[2:], nil
}

// decodeModbus turns coils or registers into a value by modv_type and the
// byte and word order.
func decodeModbus(m *aid.Modbus, data []byte) (any, error) {
	if m.Function == aid.ReadCoils || m.Function == aid.ReadDiscreteInputs {
		bits := make([]any, m.Quantity)
		for i := range bits {
			bits[i] = data[i/8]&(1<<(i%8)) != 0
		}
		if len(bits) == 1 {
			return bits[0], nil
		}
		return bits, nil
	}

	words := make([][]byte, m.Quantity)
	for i := range words {
		w := data[2*i : 2*i+2]
		if m.SwapBytes {
			w = []byte{w[1], w[0]}
		}
		words[i] = w
	}
	// Word order is for numbers of several registers, not for strings or
	// raw registers.
	if m.SwapWords && m.Type != "string" && m.Type != "" {
		for i, j := 0, len(words)-1; i < j; i, j = i+1, j-1 {
			words[i], words[j] = words[j], words[i]
		}
	}
	b := make([]byte, 0, len(data))
	for _, w := range words {
		b = append(b, w...)
	}

	be := binary.BigEndian
	typ := m.Type
	switch {
	case typ == "integer" && len(b) == 2:
		typ = "short"
	case typ == "integer" && len(b) == 4:
		typ = "int"
	case typ == "integer":
		typ = "long"
	case typ == "decimal" && len(b) == 4:
		typ = "float"
	case typ == "decimal":
		typ = "double"
	}
	switch typ {
	case "":
		if len(b) == 2 {
			return float64(be.Uint16(b)), nil
		}
		registers := make([]any, len(b)/2)
		for i := range registers {
			registers[i] = float64(be.Uint16(b[2*i:]))
		}
		return registers, nil
	case "boolean":
		return be.Uint16(b) != 0, nil
	case "short":
		return float64(int16(be.Uint16(b))), nil
	case "unsignedShort":
		return float64(be.Uint16(b)), nil
	case "int":
		return float64(int32(be.Uint32(b))), nil
	case "unsignedInt":
		return float64(be.Uint32(b)), nil
	case "float":
		// The shortest decimal of the float32, such as 7.959168 rather than
		// 7.959167957305908.
		f := math.Float32frombits(be.Uint32(b))
		return strconv.ParseFloat(strconv.FormatFloat(float64(f), 'g', -1, 32), 64)
	case "double":
		return math.Float64frombits(be.Uint64(b)), nil
	case "long", "unsignedLong":
		// Beyond 2^53 a float64 rounds integers, as for JSON values.
		if v := int64(be.Uint64(b)); typ == "long" && v >= -(1<<53-1) && v <= 1<<53-1 {
			return float64(v), nil
		}
		if v := be.Uint64(b); typ == "unsignedLong" && v <= 1<<53-1 {
			return float64(v), nil
		}
		return nil, fmt.Errorf("%s % x is outside the integers DataLink reads exactly", typ, b)
	case "string":
		return strings.TrimRight(string(b), "\x00"), nil
	}
	return nil, fmt.Errorf("modv_type %s is not supported", m.Type)
}
