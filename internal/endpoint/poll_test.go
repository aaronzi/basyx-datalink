// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// TestPollShares: sources with the same request and interval share one
// request per tick and each decode their own value from it; one that joins
// gets the newest answer at once. Another interval is another request.
// Once all stop, nothing is polled any more.
func TestPollShares(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"voltage": 230, "current": 4.5}`)
	}))
	defer server.Close()
	pool := localPool()
	source := func(key string, interval time.Duration) plan.Source {
		return plan.Source{ID: key, Interval: interval, Device: &aid.Property{Binding: aid.BindingHTTP, Method: "GET",
			Href: server.URL + "/status", Type: "number", Keys: []string{key}}}
	}
	values := make(chan any, 16)
	deliver := func(v any, _ Metadata, err error) {
		if err != nil {
			v = err
		}
		values <- v
	}
	expect := func(want any) {
		t.Helper()
		select {
		case v := <-values:
			if v != want {
				t.Fatalf("got %v, want %v", v, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("no value, want %v", want)
		}
	}

	stopVoltage := pool.Poll(source("voltage", time.Hour), deliver)
	expect(230.0)
	stopCurrent := pool.Poll(source("current", time.Hour), deliver)
	expect(4.5) // the voltage's answer
	if n := requests.Load(); n != 1 {
		t.Fatalf("%d requests for two sources", n)
	}
	stopOther := pool.Poll(source("current", time.Minute), deliver)
	expect(4.5)
	if n := requests.Load(); n != 2 {
		t.Fatalf("%d requests with another interval", n)
	}
	stopVoltage()
	stopCurrent()
	stopOther()
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.polls) != 0 {
		t.Fatalf("polls left: %v", pool.polls)
	}
}

// counting is an AAS whose values count up, as fast as they are read.
type counting struct {
	aasclient.Submodels
	n atomic.Int64
}

func (c *counting) Value(context.Context, string, string) (types.JsonValue, error) {
	return float64(c.n.Add(1)), nil
}

// TestPollOrder: a source that joins while the group polls never gets an
// older answer after a newer one.
func TestPollOrder(t *testing.T) {
	pool := NewPool(netguard.New(nil), nil, &counting{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	src := plan.Source{ID: "s", Submodel: "urn:sm", Path: "counter", Interval: time.Microsecond}
	stop := pool.Poll(src, func(any, Metadata, error) {}) // keeps the group polling
	defer stop()
	var failed atomic.Value
	for begin := time.Now(); time.Since(begin) < 300*time.Millisecond && failed.Load() == nil; {
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				var mu sync.Mutex
				var last float64
				stop := pool.Poll(src, func(v any, _ Metadata, err error) {
					mu.Lock()
					defer mu.Unlock()
					n, ok := v.(float64)
					switch {
					case !ok:
						failed.Store(fmt.Sprintf("got %v, %v", v, err))
					case n < last:
						failed.Store(fmt.Sprintf("%v after %v", n, last))
					}
					last = n
				})
				time.Sleep(time.Millisecond)
				stop()
			})
		}
		wg.Wait()
	}
	if f := failed.Load(); f != nil {
		t.Fatalf("an older answer came later: %v", f)
	}
}

// TestPollStops: a group polls every interval until its last source stops.
func TestPollStops(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `1`)
	}))
	defer server.Close()
	pool := localPool()
	src := plan.Source{ID: "s", Interval: 10 * time.Millisecond, Device: &aid.Property{Binding: aid.BindingHTTP,
		Method: "GET", Href: server.URL, Type: "integer"}}
	var got atomic.Int32
	stop := pool.Poll(src, func(any, Metadata, error) { got.Add(1) })
	deadline := time.Now().Add(3 * time.Second)
	for got.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("not polled every interval")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	time.Sleep(20 * time.Millisecond) // a request on its way
	before := requests.Load()
	time.Sleep(50 * time.Millisecond)
	if n := requests.Load(); n != before {
		t.Fatalf("%d requests after the stop", n-before)
	}
}

func TestRequestKey(t *testing.T) {
	http := func(change func(*aid.Property)) plan.Source {
		d := &aid.Property{Binding: aid.BindingHTTP, AIDSubmodelID: "urn:aid", Interface: "i", Method: "GET",
			Href: "http://pm/api/status", ContentType: "application/json", Type: "number", Keys: []string{"voltage"},
			Security: map[string]string{"basic_sc": "basic"}}
		if change != nil {
			change(d)
		}
		return plan.Source{Device: d}
	}
	modbus := func(change func(*aid.Modbus)) plan.Source {
		m := &aid.Modbus{Host: "pm:502", Unit: 1, Function: aid.ReadHoldingRegisters, Address: 3000, Quantity: 2, Type: "float"}
		if change != nil {
			change(m)
		}
		return plan.Source{Device: &aid.Property{Binding: aid.BindingModbus, Modbus: m}}
	}
	same := map[string][2]plan.Source{
		"another key":           {http(nil), http(func(d *aid.Property) { d.Keys = []string{"current"} })},
		"another type":          {http(nil), http(func(d *aid.Property) { d.Type = "string" })},
		"another Modbus type":   {modbus(nil), modbus(func(m *aid.Modbus) { m.Type = "int32"; m.SwapWords = true })},
		"nosec of another AID":  {http(func(d *aid.Property) { d.Security = nil }), http(func(d *aid.Property) { d.Security = nil; d.AIDSubmodelID = "urn:other" })},
		"the same OPC UA node":  {{Device: &aid.Property{OPCUA: &aid.OPCUA{Endpoint: "opc.tcp://pm", NodeID: "ns=2;s=V"}, Type: "number"}}, {Device: &aid.Property{OPCUA: &aid.OPCUA{Endpoint: "opc.tcp://pm", NodeID: "ns=2;s=V"}, Type: "string"}}},
		"the same AAS property": {{Submodel: "urn:sm", Path: "a.b"}, {ID: "other", Submodel: "urn:sm", Path: "a.b"}},
	}
	for name, pair := range same {
		if requestKey(pair[0]) != requestKey(pair[1]) {
			t.Errorf("%s: different requests", name)
		}
	}
	different := map[string][2]plan.Source{
		"another href":                        {http(nil), http(func(d *aid.Property) { d.Href = "http://pm/api/other" })},
		"another method":                      {http(nil), http(func(d *aid.Property) { d.Method = "POST" })},
		"another content type":                {http(nil), http(func(d *aid.Property) { d.ContentType = "text/plain" })},
		"the credential of another AID":       {http(nil), http(func(d *aid.Property) { d.AIDSubmodelID = "urn:other" })},
		"the credential of another interface": {http(nil), http(func(d *aid.Property) { d.Interface = "j" })},
		"another credential":                  {http(nil), http(func(d *aid.Property) { d.Security = map[string]string{"other_sc": "basic"} })},
		"another Modbus device":               {modbus(nil), modbus(func(m *aid.Modbus) { m.Host = "pm2:502" })},
		"another function":                    {modbus(nil), modbus(func(m *aid.Modbus) { m.Function = aid.ReadInputRegisters })},
		"another quantity":                    {modbus(nil), modbus(func(m *aid.Modbus) { m.Quantity = 4 })},
		"another timeout":                     {modbus(nil), modbus(func(m *aid.Modbus) { m.Timeout = time.Second })},
		"another OPC UA server":               {{Device: &aid.Property{OPCUA: &aid.OPCUA{Endpoint: "opc.tcp://pm", NodeID: "ns=2;s=V"}}}, {Device: &aid.Property{OPCUA: &aid.OPCUA{Endpoint: "opc.tcp://pm2", NodeID: "ns=2;s=V"}}}},
		"another register":                    {modbus(nil), modbus(func(m *aid.Modbus) { m.Address = 3002 })},
		"another unit":                        {modbus(nil), modbus(func(m *aid.Modbus) { m.Unit = 2 })},
		"another OPC UA node":                 {{Device: &aid.Property{OPCUA: &aid.OPCUA{Endpoint: "opc.tcp://pm", NodeID: "ns=2;s=V"}}}, {Device: &aid.Property{OPCUA: &aid.OPCUA{Endpoint: "opc.tcp://pm", NodeID: "ns=2;s=I"}}}},
		"another AAS submodel":                {{Submodel: "urn:sm", Path: "a"}, {Submodel: "urn:sm2", Path: "a"}},
	}
	for name, pair := range different {
		if requestKey(pair[0]) == requestKey(pair[1]) {
			t.Errorf("%s: the same request", name)
		}
	}
}

// TestPollSharesModbus: sources that read the same registers as different
// types share one request.
func TestPollSharesModbus(t *testing.T) {
	sim, host := modbusServer(t)
	sim.SetFloat(3000, 7.5)
	pool := localPool()
	registers := aid.Modbus{Function: aid.ReadHoldingRegisters, Address: 3000, Quantity: 2}
	asFloat, asBits := registers, registers
	asFloat.Type, asBits.Type = "float", "unsignedInt"
	values := make(chan any, 4)
	var first time.Time
	deliver := func(v any, meta Metadata, err error) {
		if first.IsZero() {
			first = meta.ReceivedAt
		}
		if first.IsZero() || meta.ReceivedAt != first || meta.OPCUAMetadata != nil {
			t.Errorf("shared register read: %+v, first receipt %v", meta, first)
		}
		if err != nil {
			v = err
		}
		values <- v
	}
	for _, want := range []struct {
		src   plan.Source
		value any
	}{{withInterval(modbusSource(host, asFloat, "number")), 7.5}, {withInterval(modbusSource(host, asBits, "integer")), float64(0x40F00000)}} {
		defer pool.Poll(want.src, deliver)()
		select {
		case v := <-values:
			if v != want.value {
				t.Fatalf("got %v, want %v", v, want.value)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no value")
		}
	}
	if n := sim.Requests(); n != 1 {
		t.Fatalf("%d requests", n)
	}
}

// TestPollSharesOPCUA: sources that read the same node share one group.
func TestPollSharesOPCUA(t *testing.T) {
	sim, host := opcuaServer(t)
	dv := timedValue(41.5)
	sim.Set("Device.Temperature", dv)
	pool := localPool()
	t.Cleanup(pool.Close)
	values := make(chan any, 4)
	for range 2 {
		defer pool.Poll(withInterval(opcuaSource(host, "ns=2;s=Device.Temperature", "number")), func(v any, meta Metadata, err error) {
			checkTimedValue(t, meta, dv)
			if err != nil {
				v = err
			}
			values <- v
		})()
		select {
		case v := <-values:
			if v != 41.5 {
				t.Fatalf("got %v", v)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no value")
		}
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.polls) != 1 {
		t.Fatalf("%d groups", len(pool.polls))
	}
}

// TestPollErrorReachesAll: a failed request is the error of every source
// that shares it.
func TestPollErrorReachesAll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	pool := localPool()
	errs := make(chan error, 4)
	for _, key := range []string{"voltage", "current"} {
		defer pool.Poll(plan.Source{ID: key, Interval: time.Hour, Device: &aid.Property{Binding: aid.BindingHTTP, Method: "GET",
			Href: server.URL, Type: "number", Keys: []string{key}}}, func(_ any, _ Metadata, err error) { errs <- err })()
		select {
		case err := <-errs:
			if err == nil || !strings.Contains(err.Error(), "503") {
				t.Fatalf("%s: got %v", key, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: no error", key)
		}
	}
}

func withInterval(src plan.Source) plan.Source {
	src.Interval = time.Hour
	return src
}
