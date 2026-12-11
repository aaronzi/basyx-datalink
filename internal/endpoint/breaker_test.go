// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopcua/opcua/ua"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// TestBreaker: three failures open it; then requests fail at once with the
// last error, until one request tries again after the backoff, alone. A
// failed try doubles the backoff, one that worked closes it. A stopped
// request counts for nothing.
func TestBreaker(t *testing.T) {
	breakerBackoff = 40 * time.Millisecond
	t.Cleanup(func() { breakerBackoff = time.Second })
	var b breaker
	for i := range 3 {
		if trial, err := b.allow(); trial || err != nil {
			t.Fatalf("request %d: %v %v", i, trial, err)
		}
		b.done(false, true, errors.New("refused"))
	}
	if _, err := b.allow(); err == nil || err.Error() != "refused" {
		t.Fatalf("open breaker gave %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	trial, err := b.allow()
	if !trial || err != nil {
		t.Fatalf("no try after the backoff: %v %v", trial, err)
	}
	if _, err := b.allow(); err == nil {
		t.Fatal("a second request during the try")
	}
	b.done(true, false, nil) // stopped
	if trial, _ := b.allow(); !trial {
		t.Fatal("no new try after a stopped one")
	}
	b.done(true, true, errors.New("timeout"))
	if b.wait != 80*time.Millisecond || b.err.Error() != "timeout" {
		t.Fatalf("backoff %v, error %v", b.wait, b.err)
	}
	time.Sleep(90 * time.Millisecond)
	if trial, _ := b.allow(); !trial {
		t.Fatal("no try after the doubled backoff")
	}
	if !b.done(true, true, nil) {
		t.Fatal("not closed after a try that worked")
	}
	if trial, err := b.allow(); trial || err != nil {
		t.Fatalf("closed breaker gave %v %v", trial, err)
	}
}

// TestBreakerFailuresTogether: reads that were on their way when the
// endpoint failed count, but do not lengthen the first backoff.
func TestBreakerFailuresTogether(t *testing.T) {
	var b breaker
	for range 8 {
		if _, err := b.allow(); err != nil {
			t.Fatal(err)
		}
	}
	for range 8 {
		b.done(false, true, errors.New("timeout"))
	}
	if b.failures != 8 || b.wait != breakerBackoff {
		t.Fatalf("%d failures, backoff %v", b.failures, b.wait)
	}
}

func TestUnreachable(t *testing.T) {
	for err, want := range map[error]bool{
		io.EOF:                         true,
		ua.StatusBadTimeout:            true,
		ua.StatusBadServerNotConnected: true,
		fmt.Errorf("opc.tcp://h?id=x: %w", ua.StatusBadSessionClosed):    true,
		ua.StatusBadTooManyOperations:                                    false,
		fmt.Errorf("opc.tcp://h?id=x: %w", ua.StatusBadResponseTooLarge): false,
	} {
		if got := unreachable(err); got != want {
			t.Errorf("%v: %v", err, got)
		}
	}
}

// TestBreakerHTTP: a device that drops the connection is not asked again
// during the backoff, neither an HTTP error status nor a stopped plan is a
// failure, and the pool forgets the breaker once the device answers.
func TestBreakerHTTP(t *testing.T) {
	breakerBackoff = 50 * time.Millisecond
	t.Cleanup(func() { breakerBackoff = time.Second })
	var requests atomic.Int32
	var mode atomic.Value // "drop", "404" or "ok"
	mode.Store("404")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		switch mode.Load() {
		case "drop":
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
		case "404":
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = io.WriteString(w, "42")
		}
	}))
	defer server.Close()
	pool := localPool()
	src := plan.Source{ID: "s", Device: &aid.Property{Binding: aid.BindingHTTP, Method: "GET",
		Href: server.URL + "/value", Type: "integer"}}
	read := func() error {
		_, err := pool.Read(context.Background(), src)
		return err
	}

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for range 3 { // plans that stopped
		_, _ = pool.Read(stopped, src)
	}
	for range 5 {
		if err := read(); err == nil {
			t.Fatal("no error for a 404")
		}
	}
	if n := requests.Load(); n != 5 {
		t.Fatalf("%d requests for 5 reads", n)
	}
	mode.Store("drop")
	for range 3 {
		_ = read()
	}
	// Go's client tries a dropped GET on a kept-alive connection once more.
	open := requests.Load()
	for range 7 {
		if err := read(); err == nil {
			t.Fatal("no error")
		}
	}
	other := src
	other.Device = &aid.Property{Binding: aid.BindingHTTP, Method: "GET", Href: server.URL + "/other", Type: "integer"}
	if _, err := pool.Read(context.Background(), other); err == nil || !strings.HasPrefix(err.Error(), "GET "+server.URL+"/other: not tried again") {
		t.Fatalf("got %v", err)
	}
	if n := requests.Load(); n != open {
		t.Fatalf("%d requests while open", n-open)
	}
	mode.Store("ok")
	deadline := time.Now().Add(3 * time.Second)
	for read() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the device was not asked again")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := requests.Load(); n != open+1 {
		t.Fatalf("%d requests after the backoff, want one try", n-open)
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.breakers) != 0 {
		t.Fatalf("breakers left: %v", pool.breakers)
	}
}

// TestBreakerOPCUA: a server that can not be reached is not dialed again
// during the backoff, and once it is back, a try reads from it.
func TestBreakerOPCUA(t *testing.T) {
	breakerBackoff = 50 * time.Millisecond
	t.Cleanup(func() { breakerBackoff = time.Second })
	s, host := opcuaServer(t)
	s.Set("Device.Temperature", 41.5)
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var dials atomic.Int32
	go func() {
		for {
			conn, err := gone.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			_ = conn.Close()
		}
	}()
	defer gone.Close()
	proxy, addr := newProxy(t, gone.Addr().String())
	pool := localPool()
	t.Cleanup(pool.Close)
	src := opcuaSource(addr, "ns=2;s=Device.Temperature", "number")
	for range 10 {
		if _, err := pool.Read(context.Background(), src); err == nil {
			t.Fatal("no error")
		}
	}
	if n := dials.Load(); n != 3 {
		t.Fatalf("%d dials", n)
	}
	proxy.mu.Lock()
	proxy.target = host
	proxy.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v, err := pool.Read(context.Background(), src)
		if err == nil {
			if v != 41.5 {
				t.Fatalf("got %v", v)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not read again: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestBreakerOPCUANodeErrors: bad nodes are answers of a working server
// and leave its other nodes readable.
func TestBreakerOPCUANodeErrors(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("Device.Temperature", 41.5)
	pool := localPool()
	t.Cleanup(pool.Close)
	for range 5 {
		if _, err := pool.Read(context.Background(), opcuaSource(host, "ns=2;s=Missing", "number")); err == nil {
			t.Fatal("no error for a missing node")
		}
	}
	if v, err := pool.Read(context.Background(), opcuaSource(host, "ns=2;s=Device.Temperature", "number")); err != nil || v != 41.5 {
		t.Fatalf("got %v, %v", v, err)
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.breakers) != 0 {
		t.Fatalf("breakers left: %v", pool.breakers)
	}
}

// TestBreakerSkipsSubscribers: a plan that subscribes to a monitored node
// reads its value past an open breaker of the polled reads.
func TestBreakerSkipsSubscribers(t *testing.T) {
	s, host := opcuaServer(t)
	s.Set("Device.Temperature", 41.5)
	pool := localPool()
	t.Cleanup(pool.Close)
	src := opcuaSource(host, "ns=2;s=Device.Temperature", "number")
	got := make(chan any, 4)
	for range 2 {
		stop, err := pool.Subscribe(context.Background(), src, func(v any, err error) {
			if err != nil {
				v = err
			}
			got <- v
		})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		select {
		case v := <-got:
			if v != 41.5 {
				t.Fatalf("got %v", v)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no value")
		}
		pool.mu.Lock()
		pool.breakers["opcua opc.tcp://"+host] = &breaker{failures: breakerFailures, retry: time.Now().Add(time.Hour), err: errors.New("stale")}
		pool.mu.Unlock()
	}
}
