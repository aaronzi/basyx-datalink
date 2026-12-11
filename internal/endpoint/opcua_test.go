// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/opcuasim"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

func opcuaServer(t *testing.T) (*opcuasim.Server, string) {
	t.Helper()
	s, host, err := opcuasim.NewLocal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, host
}

func opcuaSource(host, node, typ string) plan.Source {
	endpoint := "opc.tcp://" + host
	return plan.Source{ID: node, Device: &aid.Property{Binding: aid.BindingOPCUA, Href: endpoint + "?id=" + node, Type: typ,
		OPCUA: &aid.OPCUA{Endpoint: endpoint, Host: host, NodeID: node}}}
}

func TestReadOPCUA(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("Float", float32(7.959168))
	s.Set("Double", 41.5)
	s.Set("Int64", int64(-3))
	s.Set("Large", uint64(1<<60))
	s.Set("Bool", true)
	s.Set("Text", "running")
	s.Set("Array", []float64{1, 2})
	s.Set("Time", time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC))
	pool := localPool()
	t.Cleanup(pool.Close) // before the server closes
	cases := []struct {
		node, typ string
		want      any
	}{
		{"ns=2;s=Float", "number", 7.959168},
		{"ns=2;s=Double", "number", 41.5},
		{"ns=2;s=Int64", "integer", -3.0},
		{"ns=2;s=Bool", "boolean", true},
		{"ns=2;s=Text", "string", "running"},
		{"ns=2;s=Time", "string", "2026-12-11T09:00:00Z"},
	}
	for _, c := range cases {
		v, err := pool.Read(context.Background(), opcuaSource(host, c.node, c.typ))
		if err != nil || v != c.want {
			t.Errorf("%s: got %v (%T), %v, want %v", c.node, v, v, err, c.want)
		}
	}
	if v, err := pool.Read(context.Background(), opcuaSource(host, "ns=2;s=Array", "array")); err != nil || len(v.([]any)) != 2 || v.([]any)[1] != 2.0 {
		t.Errorf("array: %v, %v", v, err)
	}
	for _, node := range []string{"ns=2;s=Large", "ns=2;s=Missing"} {
		if v, err := pool.Read(context.Background(), opcuaSource(host, node, "integer")); err == nil {
			t.Errorf("%s: got %v, want an error", node, v)
		}
	}
	if len(pool.opcua) != 1 {
		t.Errorf("%d sessions, want one for the server", len(pool.opcua))
	}
}

func TestSubscribeOPCUA(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("Device.Temperature", 41.5)
	pool := localPool()
	t.Cleanup(pool.Close) // before the server closes
	src := opcuaSource(host, "ns=2;s=Device.Temperature", "number")
	first, second := make(chan any, 10), make(chan any, 10)
	subscribe := func(ch chan any) func() {
		stop, err := pool.Subscribe(context.Background(), src, func(v any, err error) {
			if err != nil {
				v = err
			}
			ch <- v
		})
		if err != nil {
			t.Fatal(err)
		}
		return stop
	}
	expect := func(ch chan any, want any) {
		t.Helper()
		select {
		case v := <-ch:
			if v != want {
				t.Fatalf("got %v, want %v", v, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no value, want %v", want)
		}
	}
	stopFirst := subscribe(first)
	expect(first, 41.5) // the current value
	stopSecond := subscribe(second)
	expect(second, 41.5) // read, since the item exists already
	s.Set("Device.Temperature", 42.5)
	expect(first, 42.5)
	expect(second, 42.5)

	stopFirst()
	s.Set("Device.Temperature", 43.5)
	expect(second, 43.5)
	select {
	case v := <-first:
		t.Fatalf("value %v after the subscription ended", v)
	default:
	}
	stopSecond()
	session := pool.opcua["opc.tcp://"+host]
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.sub != nil || len(session.handlers) != 0 {
		t.Fatalf("subscription %v, handlers %v after the last plan", session.sub, session.handlers)
	}
}

func TestOPCUAIdleClose(t *testing.T) {
	defer func(d time.Duration) { opcuaIdle = d }(opcuaIdle)
	opcuaIdle = 10 * time.Millisecond
	s, host := opcuaServer(t)
	s.Set("X", 1.0)
	pool := localPool()
	t.Cleanup(pool.Close) // before the server closes
	if _, err := pool.Read(context.Background(), opcuaSource(host, "ns=2;s=X", "number")); err != nil {
		t.Fatal(err)
	}
	session := pool.opcua["opc.tcp://"+host]
	waitClosed(t, session)
	// The next read connects again.
	if v, err := pool.Read(context.Background(), opcuaSource(host, "ns=2;s=X", "number")); err != nil || v != 1.0 {
		t.Fatalf("after the idle close: %v, %v", v, err)
	}
	// So does a subscription, and its session closes when its plan stops.
	stop, err := pool.Subscribe(context.Background(), opcuaSource(host, "ns=2;s=X", "number"), func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	stop()
	waitClosed(t, session)
	// Close ends an open session.
	opcuaIdle = time.Hour
	if _, err := pool.Read(context.Background(), opcuaSource(host, "ns=2;s=X", "number")); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.client != nil {
		t.Fatal("Close left the session open")
	}
}

func waitClosed(t *testing.T, session *opcuaSession) {
	t.Helper()
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		session.mu.Lock()
		open := session.client != nil
		session.mu.Unlock()
		if !open {
			return
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("the idle session is still open")
		}
	}
}

func TestOPCUAAllowlist(t *testing.T) {
	_, host := opcuaServer(t)
	denied := NewPool(netguard.New(nil), nil, client.Server{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	src := opcuaSource(host, "ns=2;s=X", "number")
	if _, err := denied.Read(context.Background(), src); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("read: got %v, want ErrDenied", err)
	}
	if _, err := denied.Subscribe(context.Background(), src, func(any, error) {}); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("subscribe: got %v, want ErrDenied", err)
	}
}

// proxy forwards connections to target and can cut them all, as a device
// that restarts does.
type proxy struct {
	mu     sync.Mutex
	target string
	conns  []net.Conn
	resume chan struct{} // while it hangs
}

func newProxy(t *testing.T, target string) (*proxy, string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	p := &proxy{target: target}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			out, err := net.Dial("tcp", p.target)
			if err != nil {
				p.mu.Unlock()
				_ = in.Close()
				continue
			}
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(out, p.gate(in)); _ = out.Close() }()
			go func() { _, _ = io.Copy(in, p.gate(out)); _ = in.Close() }()
		}
	}()
	return p, l.Addr().String()
}

// hang stops or resumes forwarding, while the connections stay open, as a
// device that hangs does.
func (p *proxy) hang(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if on && p.resume == nil {
		p.resume = make(chan struct{})
	} else if !on && p.resume != nil {
		close(p.resume)
		p.resume = nil
	}
}

// gate is r, but its reads wait while the proxy hangs.
func (p *proxy) gate(r io.Reader) io.Reader {
	return readerFunc(func(b []byte) (int, error) {
		n, err := r.Read(b)
		p.mu.Lock()
		resume := p.resume
		p.mu.Unlock()
		if resume != nil {
			<-resume
		}
		return n, err
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// restart cuts every connection and forwards new ones to target.
func (p *proxy) restart(target string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns, p.target = nil, target
}

func TestOPCUAReconnects(t *testing.T) {
	defer func(d time.Duration) { opcuaReconnect = d }(opcuaReconnect)
	opcuaReconnect = 100 * time.Millisecond
	s, server := opcuaServer(t)
	s.Set("Device.Temperature", 41.5)
	restarted, restartedAt := opcuaServer(t) // before the pool, which closes first
	restarted.Set("Device.Temperature", 44.5)
	device, host := newProxy(t, server)
	pool := localPool()
	t.Cleanup(pool.Close)
	got := make(chan any, 100)
	stop, err := pool.Subscribe(context.Background(), opcuaSource(host, "ns=2;s=Device.Temperature", "number"), func(v any, err error) {
		if err != nil {
			v = err
		}
		got <- v
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next := func() any {
		t.Helper()
		select {
		case v := <-got:
			return v
		case <-time.After(20 * time.Second):
			t.Fatal("nothing delivered")
			return nil
		}
	}
	if v := next(); v != 41.5 {
		t.Fatalf("got %v", v)
	}

	// The device restarts: the plan hears of the lost connection, then gets
	// the current value once gopcua has reconnected and recreated the item.
	device.restart(restartedAt)
	if _, ok := next().(error); !ok {
		t.Fatal("no error for the lost connection")
	}
	for {
		v := next()
		if v == 44.5 {
			break
		}
		if _, ok := v.(error); !ok {
			t.Fatalf("got %v", v)
		}
	}
}

func TestOPCUAValue(t *testing.T) {
	d := &aid.Property{Href: "opc.tcp://ua?id=ns=2;s=X", Type: "number"}
	if v, err := opcuaValue(d, &ua.DataValue{Status: ua.StatusBadSensorFailure, Value: ua.MustVariant(1.0)}); err == nil {
		t.Errorf("bad status: got %v", v)
	}
	if v, err := opcuaValue(d, &ua.DataValue{Status: ua.StatusUncertain, Value: ua.MustVariant(1.0)}); err == nil {
		t.Errorf("uncertain status: got %v", v)
	}
	for _, v := range []any{uint64(1 << 60), int64(-1 << 60)} {
		if got, err := plainValue(v); err == nil {
			t.Errorf("%v: got %v", v, got)
		}
	}
	if got, err := plainValue(uint64(1<<53 - 1)); err != nil || got != float64(1<<53-1) {
		t.Errorf("2^53 - 1: got %v, %v", got, err)
	}
}

func TestOPCUAItemsFollowPlans(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("A", 1.0)
	s.Set("B", 2.0)
	pool := localPool()
	t.Cleanup(pool.Close)
	var stops []func()
	for _, node := range []string{"ns=2;s=A", "ns=2;s=B"} {
		stop, err := pool.Subscribe(context.Background(), opcuaSource(host, node, "number"), func(any, error) {})
		if err != nil {
			t.Fatal(err)
		}
		stops = append(stops, stop)
	}
	session := pool.opcua["opc.tcp://"+host]
	items := func() int {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.sub.Subscribed()
	}
	if n := items(); n != 2 {
		t.Fatalf("%d items, want 2", n)
	}
	stops[0]()
	if n := items(); n != 1 {
		t.Fatalf("%d items after a plan stopped, want 1", n)
	}
	stops[1]()
}

// TestOPCUARefresh: a restored session sends only the changes it missed, so
// after a lost connection the plans read their values again.
func TestOPCUARefresh(t *testing.T) {
	defer func(d time.Duration) { opcuaWatch = d }(opcuaWatch)
	opcuaWatch = time.Hour // so that only the reconnect refreshes
	s, host := opcuaServer(t)
	s.Set("X", 1.0)
	pool := localPool()
	t.Cleanup(pool.Close)
	got := make(chan any, 10)
	stop, err := pool.Subscribe(context.Background(), opcuaSource(host, "ns=2;s=X", "number"), func(v any, err error) {
		if err != nil {
			v = err
		}
		got <- v
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	expect(t, got, 1.0)
	session := pool.opcua["opc.tcp://"+host]
	// Without a loss, a connect reads nothing.
	session.stateChanged(opcua.Connected)
	select {
	case v := <-got:
		t.Fatalf("got %v without a lost connection", v)
	case <-time.After(300 * time.Millisecond):
	}
	session.stateChanged(opcua.Reconnecting)
	if _, ok := (<-got).(error); !ok {
		t.Fatal("no error for the lost connection")
	}
	session.stateChanged(opcua.Connected)
	expect(t, got, 1.0)
}

// TestOPCUAWatch: a server that stops answering while its connection stays
// open is reported, and its values are read again once it answers.
func TestOPCUAWatch(t *testing.T) {
	defer func(d time.Duration) { opcuaWatch = d }(opcuaWatch)
	opcuaWatch = 50 * time.Millisecond
	s, server := opcuaServer(t)
	s.Set("X", 1.0)
	device, host := newProxy(t, server)
	pool := localPool()
	t.Cleanup(pool.Close)
	got := make(chan any, 100)
	stop, err := pool.Subscribe(context.Background(), opcuaSource(host, "ns=2;s=X", "number"), func(v any, err error) {
		if err != nil {
			v = err
		}
		got <- v
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	expect(t, got, 1.0)
	device.hang(true)
	for v := range got {
		if err, ok := v.(error); ok && strings.Contains(err.Error(), "does not answer") {
			break
		}
	}
	device.hang(false)
	for v := range got {
		if v == 1.0 {
			break
		}
	}
}

// TestOPCUASilentServer: a server that accepts the connection but never
// answers does not hold the session, or the plans that wait for it, longer
// than the timeout.
func TestOPCUASilentServer(t *testing.T) {
	defer func(d time.Duration) { opcuaTimeout = d }(opcuaTimeout)
	opcuaTimeout = 200 * time.Millisecond
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	pool := localPool()
	t.Cleanup(pool.Close)
	done := make(chan error)
	go func() {
		_, err := pool.Read(context.Background(), opcuaSource(l.Addr().String(), "ns=2;s=X", "number"))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read still waits")
	}
}

func TestOPCUASampling(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("X", 1.0)
	pool := localPool()
	t.Cleanup(pool.Close)
	src := opcuaSource(host, "ns=2;s=X", "number")
	for _, sampling := range []time.Duration{time.Second, 200 * time.Millisecond, 500 * time.Millisecond} {
		src.Sampling = sampling
		stop, err := pool.Subscribe(context.Background(), src, func(any, error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
	}
	session := pool.opcua["opc.tcp://"+host]
	session.mu.Lock()
	defer session.mu.Unlock()
	// opcuasim can not modify items, so the first interval stays.
	if got := session.sampling["ns=2;s=X"]; got != time.Second {
		t.Fatalf("sampling %v", got)
	}
}

func expect(t *testing.T, got chan any, want any) {
	t.Helper()
	select {
	case v := <-got:
		if v != want {
			t.Fatalf("got %v, want %v", v, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nothing delivered")
	}
}
