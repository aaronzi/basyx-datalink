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
	"math"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/modbussim"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func modbusServer(t *testing.T) (*modbussim.Server, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := modbussim.New()
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { _ = l.Close() })
	return s, l.Addr().String()
}

func modbusSource(host string, m aid.Modbus, typ string) plan.Source {
	m.Host, m.Unit = host, 1
	if m.Timeout == 0 {
		m.Timeout = time.Second
	}
	return plan.Source{ID: "s", Device: &aid.Property{Binding: aid.BindingModbus, Href: "modbus+tcp://" + host, Type: typ, Modbus: &m}}
}

func localPool() *Pool {
	return NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), nil, client.Server{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestReadModbus(t *testing.T) {
	s, host := modbusServer(t)
	s.SetFloat(3000, 4.75)
	s.SetFloat(3002, 7.959168)
	// -2 as int32 and 70000 as uint32, words in both orders.
	s.SetHolding(3010, 0xffff, 0xfffe, 0x0001, 0x1170, 0x1170, 0x0001)
	s.SetHolding(3020, 0x0102) // bytes swapped: 0x0201
	s.SetInput(10, 'P'<<8|'M', '-'<<8|'2', 0)
	s.SetCoil(5, true)
	s.SetCoil(6, false)
	s.SetDiscrete(7, true)
	s.SetHolding(3060, 1, 2, 3)
	bits := math.Float64bits(1.5)
	s.SetHolding(3030, uint16(bits>>48), uint16(bits>>32), uint16(bits>>16), uint16(bits))
	s.SetHolding(3040, 0xffff, 0xffff, 0xffff, 0xffff) // long -1, unsignedLong too large
	s.SetHolding(3050, 0x0040, 0, 0, 0)                // 2^54, too large for both

	pool := localPool()
	holding := func(address, quantity uint16, typ string) aid.Modbus {
		return aid.Modbus{Function: aid.ReadHoldingRegisters, Address: address, Quantity: quantity, Type: typ}
	}
	cases := []struct {
		name string
		m    aid.Modbus
		typ  string
		want any
	}{
		{"float", holding(3000, 2, "float"), "number", 4.75},
		{"float as written", holding(3002, 2, "float"), "number", 7.959168},
		{"int", holding(3010, 2, "int"), "integer", -2.0},
		{"unsignedInt", holding(3012, 2, "unsignedInt"), "integer", 70000.0},
		{"large unsignedInt", holding(3040, 2, "unsignedInt"), "integer", 4294967295.0},
		{"words swapped", aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 3014, Quantity: 2, Type: "unsignedInt", SwapWords: true}, "integer", 70000.0},
		{"bytes swapped", aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 3020, Quantity: 1, Type: "unsignedShort", SwapBytes: true}, "integer", 513.0},
		{"short", holding(3010, 1, "short"), "integer", -1.0},
		{"integer by quantity", holding(3010, 2, "integer"), "integer", -2.0},
		{"double", holding(3030, 4, "double"), "number", 1.5},
		{"long", holding(3040, 4, "long"), "integer", -1.0},
		{"raw register", holding(3020, 1, ""), "", 258.0},
		{"raw registers", holding(3012, 2, ""), "", []any{1.0, 4464.0}},
		{"string", aid.Modbus{Function: aid.ReadInputRegisters, Address: 10, Quantity: 3, Type: "string"}, "string", "PM-2"},
		{"coil", aid.Modbus{Function: aid.ReadCoils, Address: 5, Quantity: 1}, "boolean", true},
		{"discrete input", aid.Modbus{Function: aid.ReadDiscreteInputs, Address: 7, Quantity: 1}, "boolean", true},
		// Word order is for numbers only; byte order applies to strings too.
		{"string, words swapped", aid.Modbus{Function: aid.ReadInputRegisters, Address: 10, Quantity: 3, Type: "string", SwapWords: true}, "string", "PM-2"},
		{"string, bytes swapped", aid.Modbus{Function: aid.ReadInputRegisters, Address: 10, Quantity: 2, Type: "string", SwapBytes: true}, "string", "MP2-"},
		{"raw registers, words swapped", aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 3060, Quantity: 3, SwapWords: true}, "", []any{1.0, 2.0, 3.0}},
		{"coils", aid.Modbus{Function: aid.ReadCoils, Address: 5, Quantity: 2}, "", []any{true, false}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, err := pool.Read(context.Background(), modbusSource(host, c.m, c.typ))
			if err != nil {
				t.Fatal(err)
			}
			if a, ok := c.want.([]any); ok {
				b, _ := v.([]any)
				if len(a) != len(b) {
					t.Fatalf("got %v, want %v", v, c.want)
				}
				for i := range a {
					if a[i] != b[i] {
						t.Fatalf("got %v, want %v", v, c.want)
					}
				}
				return
			}
			if v != c.want {
				t.Fatalf("got %v (%T), want %v", v, v, c.want)
			}
		})
	}
	// One connection for all reads of the unit.
	if n := len(pool.modbus); n != 1 {
		t.Errorf("%d connections", n)
	}

	for name, m := range map[string]aid.Modbus{
		"unsignedLong beyond 2^53": holding(3040, 4, "unsignedLong"),
		"long beyond 2^53":         holding(3050, 4, "long"),
		"missing address":          holding(9000, 2, "float"),
	} {
		if _, err := pool.Read(context.Background(), modbusSource(host, m, "number")); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	var exception ModbusException
	if _, err := pool.Read(context.Background(), modbusSource(host, holding(9000, 1, ""), "")); !errors.As(err, &exception) || exception != 2 {
		t.Errorf("got %v, want exception 2", err)
	}
}

func TestModbusReconnects(t *testing.T) {
	s, host := modbusServer(t)
	s.SetHolding(1, 7)
	pool := localPool()
	src := modbusSource(host, aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1}, "integer")
	if _, err := pool.Read(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { modbusBackoff = d }(modbusBackoff)
	modbusBackoff = 50 * time.Millisecond
	// The connection breaks (closed here on DataLink's side); the next read
	// fails, and reads fail at once until the backoff ends.
	c := pool.modbus[host+"/1"]
	c.lock <- struct{}{}
	_ = c.conn.Close()
	<-c.lock
	_, failed := pool.Read(context.Background(), src)
	if failed == nil {
		t.Fatal("a read on the broken connection succeeded")
	}
	if _, err := pool.Read(context.Background(), src); err == nil || err.Error() != failed.Error() || s.Requests() != 1 {
		t.Fatalf("during the backoff: %v, %d requests", err, s.Requests())
	}
	start := time.Now()
	for {
		v, err := pool.Read(context.Background(), src)
		if err == nil && v == 7.0 {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("after the backoff: %v, %v", v, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d := time.Since(start); d < 20*time.Millisecond || c.wait != 0 {
		t.Fatalf("dialed again after %v, backoff %v", d, c.wait)
	}
}

func TestModbusBackoffDoubles(t *testing.T) {
	// A device that accepts and closes every connection.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var accepted atomic.Int32
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()
	defer func(d time.Duration) { modbusBackoff = d }(modbusBackoff)
	modbusBackoff = time.Second
	pool := localPool()
	src := modbusSource(l.Addr().String(), aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1}, "")
	for range 5 {
		if _, err := pool.Read(context.Background(), src); err == nil {
			t.Fatal("no error")
		}
	}
	c := pool.modbus[l.Addr().String()+"/1"]
	if n := accepted.Load(); n != 1 || c.wait != time.Second {
		t.Fatalf("%d connections, backoff %v", n, c.wait)
	}
	for range 10 {
		c.retry = time.Time{} // as if the backoff had ended
		_, _ = pool.Read(context.Background(), src)
	}
	if n := accepted.Load(); n != 11 || c.wait != 30*time.Second || time.Until(c.retry) < 15*time.Second {
		t.Fatalf("%d connections, backoff %v, retry in %v", n, c.wait, time.Until(c.retry))
	}
}

func TestModbusStopWhileWaiting(t *testing.T) {
	// One plan reads a device that does not answer; another plan of the same
	// device stops while it waits for that read.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()
	pool := localPool()
	src := modbusSource(l.Addr().String(), aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1, Timeout: time.Minute}, "")
	first, stopFirst := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = pool.Read(first, src)
	}()
	defer func() { stopFirst(); <-done }()
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		pool.mu.Lock()
		c := pool.modbus[l.Addr().String()+"/1"]
		pool.mu.Unlock()
		if c != nil && len(c.lock) == 1 {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("the first read did not start")
		}
	}
	second, stop := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, stop)
	start := time.Now()
	if _, err := pool.Read(second, src); !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("got %v after %v, want context.Canceled at once", err, time.Since(start))
	}
}

func TestModbusTimeoutAndIdle(t *testing.T) {
	// A device that accepts but never answers.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()
	pool := localPool()
	src := modbusSource(l.Addr().String(), aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1, Timeout: 50 * time.Millisecond}, "")
	start := time.Now()
	if _, err := pool.Read(context.Background(), src); err == nil || time.Since(start) > time.Second {
		t.Fatalf("got %v after %v, want a timeout", err, time.Since(start))
	}

	defer func(d time.Duration) { modbusIdle = d }(modbusIdle)
	modbusIdle = 10 * time.Millisecond
	s, host := modbusServer(t)
	s.SetHolding(1, 1)
	ok := modbusSource(host, aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1}, "")
	if _, err := pool.Read(context.Background(), ok); err != nil {
		t.Fatal(err)
	}
	c, start := pool.modbus[host+"/1"], time.Now()
	for open := true; open; {
		if time.Since(start) > 5*time.Second {
			t.Fatal("the idle connection is still open")
		}
		time.Sleep(time.Millisecond)
		c.lock <- struct{}{}
		open = c.conn != nil
		<-c.lock
	}
}

func TestModbusCancel(t *testing.T) {
	// A device that accepts but never answers, read with a long timeout.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()
	pool := localPool()
	src := modbusSource(l.Addr().String(), aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1, Timeout: time.Minute}, "")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	if _, err := pool.Read(ctx, src); !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("got %v after %v, want context.Canceled at once", err, time.Since(start))
	}

	// A cancel racing with a read that succeeds must not break the next read
	// on the shared connection.
	s, host := modbusServer(t)
	s.SetHolding(1, 7)
	ok := modbusSource(host, aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1}, "integer")
	// An already cancelled read sends nothing and leaves the connection open.
	if _, err := pool.Read(context.Background(), ok); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	before := s.Requests()
	if _, err := pool.Read(cancelled, ok); !errors.Is(err, context.Canceled) || s.Requests() != before || pool.modbus[host+"/1"].conn == nil {
		t.Fatalf("cancelled read: %v, %d requests, connection open %v", err, s.Requests()-before, pool.modbus[host+"/1"].conn != nil)
	}
	for i := range 3000 {
		ctx, cancel := context.WithCancel(context.Background())
		go cancel()
		_, _ = pool.Read(ctx, ok)
		if v, err := pool.Read(context.Background(), ok); err != nil || v != 7.0 {
			t.Fatalf("read %d after a cancel: %v, %v", i, v, err)
		}
	}
}

func TestModbusConcurrentReads(t *testing.T) {
	s, host := modbusServer(t)
	for i := range uint16(20) {
		s.SetHolding(100+i, i)
	}
	pool := localPool()
	errs := make(chan error, 20)
	for i := range uint16(20) {
		go func() {
			src := modbusSource(host, aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 100 + i, Quantity: 1}, "integer")
			v, err := pool.Read(context.Background(), src)
			if err == nil && v != float64(i) {
				err = fmt.Errorf("register %d: got %v", 100+i, v)
			}
			errs <- err
		}()
	}
	for range 20 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if len(pool.modbus) != 1 || s.Requests() != 20 {
		t.Errorf("%d connections, %d requests", len(pool.modbus), s.Requests())
	}
}

func TestModbusAllowlist(t *testing.T) {
	_, host := modbusServer(t)
	denied := NewPool(netguard.New(nil), nil, client.Server{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	src := modbusSource(host, aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 1}, "")
	if _, err := denied.Read(context.Background(), src); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("got %v, want ErrDenied", err)
	}
	// A failed dial starts the backoff too, and reads give its error.
	if _, err := denied.Read(context.Background(), src); !errors.Is(err, netguard.ErrDenied) || denied.modbus[host+"/1"].wait == 0 {
		t.Fatalf("got %v and no backoff", err)
	}
}

func TestModbusShortResponse(t *testing.T) {
	// A device that answers a read of two registers with one.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req := make([]byte, 12)
		if _, err := io.ReadFull(conn, req); err != nil {
			return
		}
		_, _ = conn.Write([]byte{req[0], req[1], 0, 0, 0, 5, 1, 3, 2, 0, 7})
	}()
	src := modbusSource(l.Addr().String(), aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 1, Quantity: 2, Type: "int"}, "integer")
	if v, err := localPool().Read(context.Background(), src); err == nil {
		t.Fatalf("got %v from a short response", v)
	}
}
