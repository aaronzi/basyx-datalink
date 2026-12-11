// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package opcuasim

import (
	"context"
	"testing"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/monitor"
	"github.com/gopcua/opcua/ua"
)

func TestServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, host, err := NewLocal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Set("Device.Temperature", 41.5)

	c, err := opcua.NewClient("opc.tcp://"+host, opcua.SecurityMode(ua.MessageSecurityModeNone))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	id := ua.MustParseNodeID("ns=2;s=Device.Temperature")
	resp, err := c.Read(ctx, &ua.ReadRequest{NodesToRead: []*ua.ReadValueID{{NodeID: id, AttributeID: ua.AttributeIDValue}}})
	if err != nil || resp.Results[0].Status != ua.StatusOK || resp.Results[0].Value.Value() != 41.5 {
		t.Fatalf("read: %v %+v", err, resp)
	}
	m, err := monitor.NewNodeMonitor(c)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan any, 10)
	sub, err := m.Subscribe(ctx, &opcua.SubscriptionParameters{Interval: 50 * time.Millisecond}, func(_ *monitor.Subscription, msg *monitor.DataChangeMessage) {
		if msg.Error == nil {
			got <- msg.Value.Value()
		}
	}, "ns=2;s=Device.Temperature")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe(ctx) }()
	select {
	case v := <-got:
		if v != 41.5 {
			t.Fatalf("first: got %v", v)
		}
	case <-ctx.Done():
		t.Fatal("no first value")
	}
	s.Set("Device.Temperature", 42.5)
	select {
	case v := <-got:
		if v != 42.5 {
			t.Fatalf("got %v", v)
		}
	case <-ctx.Done():
		t.Fatal("no change notification")
	}
}
