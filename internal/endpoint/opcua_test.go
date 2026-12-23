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
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/gopcua/opcua/uasc"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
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

func timedValue(v float64) *ua.DataValue {
	source := time.Date(2026, 12, 11, 9, 0, 0, 123456700, time.FixedZone("CET", 3600))
	dv := &ua.DataValue{Value: ua.MustVariant(v), Status: ua.StatusGoodClamped,
		SourceTimestamp: source, ServerTimestamp: source.Add(time.Minute)}
	dv.UpdateMask()
	return dv
}

func checkTimedValue(t *testing.T, meta Metadata, dv *ua.DataValue) {
	t.Helper()
	if meta.ReceivedAt.IsZero() || meta.OPCUAMetadata == nil ||
		meta.SourceTimestamp != dv.SourceTimestamp.UTC() || meta.ServerTimestamp != dv.ServerTimestamp.UTC() ||
		meta.StatusCode != uint32(dv.Status) || meta.Severity != "Good" {
		t.Errorf("received %v, native metadata %+v, want %+v", meta.ReceivedAt, meta.OPCUAMetadata, dv)
	}
}

// The simulator sends its stored timestamps regardless of the request.
func TestValueRequest(t *testing.T) {
	nodes := []*ua.NodeID{ua.NewStringNodeID(2, "X"), ua.NewStringNodeID(2, "Y")}
	for n := 1; n <= len(nodes); n++ {
		req := valueRequest(nodes[:n]...)
		if req.TimestampsToReturn != ua.TimestampsToReturnBoth || len(req.NodesToRead) != n {
			t.Fatal(req)
		}
		for i, item := range req.NodesToRead {
			if item.NodeID != nodes[i] || item.AttributeID != ua.AttributeIDValue {
				t.Fatal(item)
			}
		}
	}
}

func TestPollUnsupportedOPCUAValue(t *testing.T) {
	sim, host := opcuaServer(t)
	dv := timedValue(0)
	dv.Value = ua.MustVariant(ua.NewExtensionObject(nil))
	sim.Set("X", dv)
	pool := localPool()
	defer pool.Close()
	got := make(chan Metadata, 1)
	defer pool.Poll(withInterval(opcuaSource(host, "ns=2;s=X", "number")), func(v any, meta Metadata, err error) {
		if v != nil || err == nil {
			t.Errorf("accepted unsupported value %v", v)
		}
		got <- meta
	})()
	select {
	case meta := <-got:
		checkTimedValue(t, meta, dv)
	case <-time.After(5 * time.Second):
		t.Fatal("no poll result")
	}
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
	session := pool.opcua[(&aid.OPCUA{Endpoint: "opc.tcp://" + host}).Key()]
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
	session := pool.opcua[(&aid.OPCUA{Endpoint: "opc.tcp://" + host}).Key()]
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
	denied := NewPool(netguard.New(nil), nil, aasclient.Repository{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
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

// Check the create request recorded by the server, which revises the queue to one.
func checkOPCUAItem(t *testing.T, s *opcuasim.Server, name string, size uint32, sampling time.Duration) {
	t.Helper()
	params := s.MonitoringParameters(name)
	if len(params) != 1 || params[0].QueueSize != size || !params[0].DiscardOldest ||
		params[0].SamplingInterval != float64(sampling.Milliseconds()) {
		t.Fatalf("%s: got %+v, want one item with queue %d, discard oldest and sampling %v", name, params, size, sampling)
	}
}

func TestOPCUAReconnects(t *testing.T) {
	defer func(d time.Duration) { opcuaReconnect = d }(opcuaReconnect)
	opcuaReconnect = 100 * time.Millisecond
	s, server := opcuaServer(t)
	s.Set("Device.Temperature", 41.5)
	restarted, restartedAt := opcuaServer(t) // before the pool, which closes first
	dv := timedValue(44.5)
	restarted.Set("Device.Temperature", dv)
	device, host := newProxy(t, server)
	pool := localPool()
	pool.OPCUAQueueSize = 4
	t.Cleanup(pool.Close)
	got := make(chan any, 100)
	src := opcuaSource(host, "ns=2;s=Device.Temperature", "number")
	src.Sampling = 200 * time.Millisecond
	stop, err := pool.SubscribeSamples(context.Background(), src, func(v any, meta Metadata, err error) {
		if v == 44.5 {
			checkTimedValue(t, meta, dv)
		}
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
	checkOPCUAItem(t, s, "Device.Temperature", 4, src.Sampling)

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
	checkOPCUAItem(t, restarted, "Device.Temperature", 4, src.Sampling)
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
	session := pool.opcua[(&aid.OPCUA{Endpoint: "opc.tcp://" + host}).Key()]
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
	dv := timedValue(1.0)
	s.Set("X", dv)
	pool := localPool()
	t.Cleanup(pool.Close)
	got := make(chan any, 10)
	stop, err := pool.SubscribeSamples(context.Background(), opcuaSource(host, "ns=2;s=X", "number"), func(v any, meta Metadata, err error) {
		if err == nil {
			checkTimedValue(t, meta, dv)
		}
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
	session := pool.opcua[(&aid.OPCUA{Endpoint: "opc.tcp://" + host}).Key()]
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
	t.Run("unsupported", func(t *testing.T) {
		s, host := opcuaServer(t)
		// If modification fails, keep the first interval.
		checkSharedOPCUAItem(t, s, host, 0, time.Second)
	})
	for _, size := range []uint32{1, 4} {
		t.Run(fmt.Sprintf("queue-%d", size), func(t *testing.T) {
			// Accept the shorter interval but revise the queue to one.
			modified := make(chan ua.MonitoringParameters, 2)
			modify := func(_ *uasc.SecureChannel, r ua.Request, _ uint32) (ua.Response, error) {
				req := r.(*ua.ModifyMonitoredItemsRequest)
				if len(req.ItemsToModify) != 1 {
					return nil, ua.StatusBadInvalidArgument
				}
				p := *req.ItemsToModify[0].RequestedParameters
				modified <- p
				return &ua.ModifyMonitoredItemsResponse{
					ResponseHeader: &ua.ResponseHeader{RequestHandle: req.RequestHeader.RequestHandle, Timestamp: time.Now()},
					Results:        []*ua.MonitoredItemModifyResult{{RevisedSamplingInterval: p.SamplingInterval, RevisedQueueSize: 1}},
				}, nil
			}
			s, host, err := opcuasim.NewLocalWithModify(context.Background(), modify)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			checkSharedOPCUAItem(t, s, host, size, 200*time.Millisecond)
			if len(modified) != 1 {
				t.Fatalf("got %d modifications, want one", len(modified))
			}
			if p := <-modified; p.SamplingInterval != 200 || p.QueueSize != size || !p.DiscardOldest {
				t.Fatalf("modified parameters %+v", p)
			}
		})
	}
}

func checkSharedOPCUAItem(t *testing.T, s *opcuasim.Server, host string, size uint32, want time.Duration) {
	t.Helper()
	s.Set("X", 1.0)
	pool := localPool()
	pool.OPCUAQueueSize = size
	t.Cleanup(pool.Close)
	src := opcuaSource(host, "ns=2;s=X", "number")
	for _, sampling := range []time.Duration{time.Second, 200 * time.Millisecond, 500 * time.Millisecond} {
		src.Sampling = sampling
		got := make(chan any, 1)
		stop, err := pool.Subscribe(t.Context(), src, func(v any, err error) {
			if err != nil {
				v = err
			}
			got <- v
		})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		// A shared item starts an asynchronous read. Finish it before
		// teardown and before other tests change the reconnect interval.
		expect(t, got, 1.0)
	}
	session := pool.opcua[(&aid.OPCUA{Endpoint: "opc.tcp://" + host}).Key()]
	session.mu.Lock()
	defer session.mu.Unlock()
	checkOPCUAItem(t, s, "X", max(1, size), time.Second)
	if got := session.sampling["ns=2;s=X"]; got != want {
		t.Fatalf("sampling %v, want %v", got, want)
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

func TestBrowseOPCUA(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("Device.Temperature", 41.5)
	s.Set("Count", int64(3))
	s.Set("Running", true)
	s.Set("Text", "a")
	s.Set("Array", []float64{1, 2})
	s.Set("Tank#1 & 2+", 1.0)
	for _, name := range []string{"Duration", "State", "Vendor", "Guid", "WriteOnly"} {
		s.Set(name, 1.0)
	}
	s.SetAttribute("Duration", ua.AttributeIDDataType, ua.NewNumericNodeID(0, id.Duration)) // a Double
	s.SetAttribute("State", ua.AttributeIDDataType, ua.NewNumericNodeID(0, id.ServerState)) // an enumeration
	s.SetAttribute("Vendor", ua.AttributeIDDataType, ua.NewNumericNodeID(2, 3001))          // not on the server
	s.SetAttribute("Guid", ua.AttributeIDDataType, ua.NewNumericNodeID(0, id.GUID))
	s.SetAttribute("WriteOnly", ua.AttributeIDUserAccessLevel, uint8(ua.AccessLevelTypeCurrentWrite))
	pool := localPool()
	t.Cleanup(pool.Close)
	server := opcuaSource(host, "i=85", "").Device.OPCUA

	// The Objects folder has the simulator's folder.
	objects, truncated, err := pool.BrowseOPCUA(context.Background(), server, "i=85", "/Objects")
	if err != nil || truncated {
		t.Fatal(err, truncated)
	}
	i := slices.IndexFunc(objects, func(n Node) bool { return n.NodeID == "ns=2;i=85" })
	if i < 0 || objects[i].NodeClass != "Object" || objects[i].Type != "" || objects[i].Readable != nil ||
		objects[i].BrowseName != "0:urn:datalink:opcuasim" || objects[i].BrowsePath != "/Objects/urn&:datalink&:opcuasim" {
		t.Fatalf("objects: %+v", objects)
	}

	nodes, _, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;i=85", "/Objects/Sim")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Node{}
	for _, n := range nodes {
		got[n.DisplayName] = n
	}
	yes, no := true, false
	want := map[string]Node{
		"Device.Temperature": {NodeID: "ns=2;s=Device.Temperature", Href: "?id=ns=2;s=Device.Temperature", DataType: "Double", Type: "number"},
		"Count":              {NodeID: "ns=2;s=Count", Href: "?id=ns=2;s=Count", DataType: "Int64", Type: "integer"},
		"Running":            {NodeID: "ns=2;s=Running", Href: "?id=ns=2;s=Running", DataType: "Boolean", Type: "boolean"},
		"Text":               {NodeID: "ns=2;s=Text", Href: "?id=ns=2;s=Text", DataType: "String", Type: "string"},
		"Array":              {NodeID: "ns=2;s=Array", Href: "?id=ns=2;s=Array", DataType: "Double", Type: "array"},
		"Tank#1 & 2+":        {NodeID: "ns=2;s=Tank#1 & 2+", Href: "?id=ns=2;s=Tank%231%20%26%202%2B", DataType: "Double", Type: "number"},
		"Duration":           {NodeID: "ns=2;s=Duration", Href: "?id=ns=2;s=Duration", DataType: "Duration", Type: "number"},
		"State":              {NodeID: "ns=2;s=State", Href: "?id=ns=2;s=State", DataType: "ServerState", Type: "integer"},
		"Vendor":             {NodeID: "ns=2;s=Vendor", Href: "?id=ns=2;s=Vendor", DataType: "ns=2;i=3001"},
		"Guid":               {NodeID: "ns=2;s=Guid", Href: "?id=ns=2;s=Guid", DataType: "Guid"},
		"WriteOnly":          {NodeID: "ns=2;s=WriteOnly", Href: "?id=ns=2;s=WriteOnly", DataType: "Double", Readable: &no, Writable: &yes},
	}
	for name, w := range want {
		g := got[name]
		w.DisplayName, w.NodeClass = name, "Variable"
		w.BrowseName = "0:" + name
		w.BrowsePath = "/Objects/Sim/" + pathElement(&ua.QualifiedName{Name: name})
		if w.Readable == nil {
			w.Readable, w.Writable = &yes, &no
		}
		if g.Readable == nil || g.Writable == nil || *g.Readable != *w.Readable || *g.Writable != *w.Writable {
			t.Errorf("%s: access %v %v", name, g.Readable, g.Writable)
			continue
		}
		g.Readable, g.Writable = w.Readable, w.Writable
		if g != w {
			t.Errorf("%s: got %+v, want %+v", name, g, w)
		}
	}
	if got["Device.Temperature"].BrowsePath != "/Objects/Sim/Device&.Temperature" {
		t.Errorf("browse path %q", got["Device.Temperature"].BrowsePath)
	}

	// A node reached through two references is listed once.
	server2, _, err := pool.BrowseOPCUA(context.Background(), server, "i=2253", "")
	seen := map[string]bool{}
	for _, n := range server2 {
		if seen[n.NodeID] {
			t.Errorf("%s twice", n.NodeID)
		}
		seen[n.NodeID] = true
	}
	if err != nil || len(seen) == 0 {
		t.Errorf("server object: %v", err)
	}

	if _, _, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;s=Missing", ""); !errors.Is(err, ErrUnknownNode) {
		t.Errorf("unknown node: %v", err)
	}

	// The server's list comes in pages, the attributes in several reads,
	// and the list stops at maxBrowse nodes.
	defer func(n, page, chunk int) { maxBrowse, browsePage, readChunk = n, page, chunk }(maxBrowse, browsePage, readChunk)
	browsePage, readChunk = 2, 4
	paged, truncated, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;i=85", "/Objects/Sim")
	slices.SortFunc(paged, func(a, b Node) int { return strings.Compare(a.NodeID, b.NodeID) })
	slices.SortFunc(nodes, func(a, b Node) int { return strings.Compare(a.NodeID, b.NodeID) })
	if !slices.EqualFunc(paged, nodes, func(a, b Node) bool { return a.NodeID == b.NodeID && a.Type == b.Type && a.DataType == b.DataType }) || truncated || err != nil {
		t.Errorf("paged: %+v, truncated %v, %v", paged, truncated, err)
	}
	maxBrowse = 3
	if limited, truncated, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;i=85", ""); len(limited) > 3 || !truncated || err != nil {
		t.Errorf("limited: %d nodes, truncated %v, %v", len(limited), truncated, err)
	}
	browsePage = 1000
	if limited, truncated, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;i=85", ""); len(limited) != 3 || !truncated || err != nil {
		t.Errorf("limited by DataLink: %d nodes, truncated %v, %v", len(limited), truncated, err)
	}

}

// TestBrowseSessions: browsing uses a plan's session, else one of its own
// that it closes, so that it adds none to the pool.
func TestBrowseSessions(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("X", 1.0)
	pool := localPool()
	t.Cleanup(pool.Close)
	server := opcuaSource(host, "i=85", "").Device.OPCUA
	denied := opcuaSource("127.0.0.1:1", "i=85", "").Device.OPCUA
	if _, _, err := pool.BrowseOPCUA(context.Background(), server, "i=85", ""); err != nil {
		t.Fatal(err)
	}
	_, _, _ = pool.BrowseOPCUA(context.Background(), denied, "i=85", "")
	if len(pool.opcua) != 0 {
		t.Fatalf("%d sessions in the pool after browsing", len(pool.opcua))
	}
	stop, err := pool.Subscribe(context.Background(), opcuaSource(host, "ns=2;s=X", "number"), func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	session := pool.opcua[(&aid.OPCUA{Endpoint: "opc.tcp://" + host}).Key()]
	if _, _, err := pool.BrowseOPCUA(context.Background(), server, "i=85", ""); err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if len(pool.opcua) != 1 || session.client == nil {
		t.Fatal("browsing changed the plan's session")
	}
}

func TestHrefEscape(t *testing.T) {
	for _, id := range []string{"ns=2;s=a\tb\nc", "ns=2;s=100% #1 & 2+3", "ns=2;s=ä/?;=\"x\"", "ns=2;s=\x7f"} {
		href := hrefEscape(id)
		u, err := url.Parse("opc.tcp://h?id=" + href)
		if err != nil {
			t.Errorf("%q: %v", id, err)
			continue
		}
		raw, _ := strings.CutPrefix(u.RawQuery, "id=")
		if got, err := url.PathUnescape(raw); err != nil || got != id || strings.ContainsAny(raw, "&#+ ") {
			t.Errorf("%q: %q gives %q, %v", id, href, got, err)
		}
	}
}

func TestPathElement(t *testing.T) {
	for q, want := range map[ua.QualifiedName]string{
		{Name: "Objects"}:                        "Objects",
		{NamespaceIndex: 2, Name: "Device.Temp"}: "2:Device&.Temp",
		{Name: "a/b<c>d:e#f!g&h"}:                "a&/b&<c&>d&:e&#f&!g&&h",
	} {
		if got := pathElement(&q); got != want {
			t.Errorf("%v: got %q, want %q", q, got, want)
		}
	}
}
