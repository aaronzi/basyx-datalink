// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/monitor"
	"github.com/gopcua/opcua/ua"
	"github.com/gopcua/opcua/uacp"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// opcuaIdle is how long a session without subscriptions stays open after
// its last read. A variable for tests.
var opcuaIdle = time.Minute

// opcuaReconnect is the delay between gopcua's attempts to reconnect a lost
// session. A variable for tests.
var opcuaReconnect = 5 * time.Second

// opcuaInterval is the publishing interval of the subscription, how often
// the server sends the changed values.
var opcuaInterval = 100 * time.Millisecond

// opcuaWatch is how often a session with a subscription checks that the
// server still answers, since gopcua notices a hung server only when TCP
// does. A variable for tests.
var opcuaWatch = 5 * time.Second

// opcuaTimeout bounds connecting and each request. A variable for tests.
var opcuaTimeout = 10 * time.Second

// opcuaSession is the session with one OPC UA server, shared by every plan
// that reads it. Its one subscription carries the monitored items of all
// plans.
type opcuaSession struct {
	endpoint string
	dialer   *net.Dialer

	mu        sync.Mutex // held for the calls that change the session
	client    *opcua.Client
	sub       *monitor.Subscription
	stopWatch context.CancelFunc
	sampling  map[string]time.Duration // of each node's item
	idle      *time.Timer

	// hmu guards handlers alone, so that gopcua's callbacks can deliver
	// while mu's holder waits for the server.
	hmu      sync.Mutex
	handlers map[string][]*handler // by node ID
	stale    atomic.Bool           // the plans were told the connection is lost
}

func (p *Pool) opcuaSession(server *aid.OPCUA) (*opcuaSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.opcua[server.Endpoint]; s != nil {
		return s, nil
	}
	s, err := p.newOPCUASession(server)
	if err != nil {
		return nil, err
	}
	p.opcua[server.Endpoint] = s
	return s, nil
}

// newOPCUASession gives a session that is not connected yet and not in the
// pool.
func (p *Pool) newOPCUASession(server *aid.OPCUA) (*opcuaSession, error) {
	host, port, err := net.SplitHostPort(server.Host)
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return nil, err
	}
	return &opcuaSession{
		endpoint: server.Endpoint,
		dialer:   p.guard.Dialer(host, n),
		handlers: map[string][]*handler{},
		sampling: map[string]time.Duration{},
	}, nil
}

// connect gives the client, connecting it first if needed. The caller holds
// s.mu.
func (s *opcuaSession) connect(ctx context.Context) (*opcua.Client, error) {
	if s.client != nil {
		return s.client, nil
	}
	c, err := opcua.NewClient(s.endpoint,
		opcua.SecurityMode(ua.MessageSecurityModeNone),
		opcua.SecurityPolicy(ua.SecurityPolicyURINone),
		opcua.AuthAnonymous(),
		// gopcua dials with a net.Dialer of its own unless given one, and
		// asks for no message size limit unless told.
		// shortcut: a server that answers with larger limits is not held to
		// these; gopcua takes its answer as it is. Clamp it there.
		opcua.Dialer(&uacp.Dialer{Dialer: s.dialer, ClientACK: &uacp.Acknowledge{
			ReceiveBufSize: uacp.DefaultReceiveBufSize,
			SendBufSize:    uacp.DefaultSendBufSize,
			MaxMessageSize: uacp.DefaultMaxMessageSize,
			MaxChunkCount:  uacp.DefaultMaxChunkCount,
		}}),
		opcua.RequestTimeout(opcuaTimeout),
		opcua.AutoReconnect(true),
		opcua.ReconnectInterval(opcuaReconnect),
		opcua.StateChangedFunc(s.stateChanged),
	)
	if err != nil {
		return nil, err
	}
	// gopcua's handshake waits only as long as ctx, and a polling plan's has
	// no deadline.
	ctx, cancel := context.WithTimeout(ctx, opcuaTimeout)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		_ = c.Close(context.Background())
		return nil, fmt.Errorf("%s: %w", s.endpoint, err)
	}
	s.client = c
	return c, nil
}

// stateChanged tells the subscribers when the connection is lost, and reads
// their values again once it is back: a restored session sends only the
// changes it missed. gopcua calls it with or without s.mu held, so it does
// not take it.
func (s *opcuaSession) stateChanged(state opcua.ConnState) {
	switch state {
	case opcua.Disconnected, opcua.Reconnecting:
		s.lost(fmt.Errorf("%s: connection lost, reconnecting", s.endpoint))
	case opcua.Connected:
		go s.refresh()
	}
}

// lost delivers err to every subscriber.
func (s *opcuaSession) lost(err error) {
	s.stale.Store(true)
	s.hmu.Lock()
	var all []*handler
	for _, hs := range s.handlers {
		all = append(all, hs...)
	}
	s.hmu.Unlock()
	for _, h := range all {
		h.deliver(nil, err)
	}
}

// refresh reads and delivers the value of every subscribed node, if the
// subscribers were told the connection is lost.
func (s *opcuaSession) refresh() {
	if !s.stale.Swap(false) {
		return
	}
	s.mu.Lock()
	c := s.client
	s.mu.Unlock()
	s.hmu.Lock()
	keys := slices.Collect(maps.Keys(s.handlers))
	s.hmu.Unlock()
	if c == nil || len(keys) == 0 {
		return
	}
	req := &ua.ReadRequest{TimestampsToReturn: ua.TimestampsToReturnNeither}
	for _, key := range keys {
		req.NodesToRead = append(req.NodesToRead, &ua.ReadValueID{NodeID: ua.MustParseNodeID(key), AttributeID: ua.AttributeIDValue})
	}
	ctx, cancel := context.WithTimeout(context.Background(), opcuaTimeout)
	defer cancel()
	resp, err := c.Read(ctx, req)
	if err != nil || len(resp.Results) != len(keys) {
		s.stale.Store(true) // the watchdog tries again
		return
	}
	for i, key := range keys {
		s.deliver(key, resp.Results[i])
	}
}

// watch reads the server's clock every opcuaWatch until ctx ends. A failed
// read is delivered as the subscribers' error, the next good one refreshes
// their values.
func (s *opcuaSession) watch(ctx context.Context, c *opcua.Client) {
	ticker := time.NewTicker(opcuaWatch)
	defer ticker.Stop()
	clock := &ua.ReadRequest{NodesToRead: []*ua.ReadValueID{{
		NodeID: ua.NewNumericNodeID(0, id.Server_ServerStatus_CurrentTime), AttributeID: ua.AttributeIDValue,
	}}}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		rctx, cancel := context.WithTimeout(ctx, opcuaWatch)
		_, err := c.Read(rctx, clock)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			s.lost(fmt.Errorf("%s: the server does not answer: %w", s.endpoint, err))
		default:
			s.refresh()
		}
	}
}

// Close ends the OPC UA sessions, so that the servers free them at once
// rather than after their timeout. Call it after the runners stopped.
func (p *Pool) Close() {
	p.mu.Lock()
	sessions := slices.Collect(maps.Values(p.opcua))
	p.mu.Unlock()
	for _, s := range sessions {
		s.mu.Lock()
		if s.idle != nil {
			s.idle.Stop()
		}
		s.close()
		s.mu.Unlock()
	}
}

// close ends the session. The caller holds s.mu.
func (s *opcuaSession) close() {
	if s.stopWatch != nil {
		s.stopWatch()
		s.stopWatch = nil
	}
	if s.client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.client.Close(ctx)
		cancel()
		s.client, s.sub = nil, nil
	}
}

// release starts the idle timer once no plan subscribes. The caller holds
// s.mu.
func (s *opcuaSession) release() {
	if s.idle != nil {
		s.idle.Stop()
	}
	s.idle = time.AfterFunc(opcuaIdle, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.sub == nil {
			s.close()
		}
	})
}

// opcuaClient gives the session's client for one request, connecting it
// first if needed.
func (p *Pool) opcuaClient(ctx context.Context, server *aid.OPCUA) (*opcua.Client, error) {
	s, err := p.opcuaSession(server)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if c != nil && s.sub == nil {
		s.release()
	}
	return c, err
}

// fetchOPCUA reads a polled node, through the endpoint's breaker.
func (p *Pool) fetchOPCUA(ctx context.Context, d *aid.Property) (*ua.DataValue, error) {
	v, err := p.guarded(ctx, "opcua "+d.OPCUA.Endpoint, d.Href, func() (any, error) { return p.readNode(ctx, d) })
	if err != nil {
		return nil, err
	}
	return v.(*ua.DataValue), nil
}

// readNode reads the node once. Its errors are answers, except those of
// reaching the server.
func (p *Pool) readNode(ctx context.Context, d *aid.Property) (*ua.DataValue, error) {
	nodeID, err := ua.ParseNodeID(d.OPCUA.NodeID)
	if err != nil {
		return nil, answer{err}
	}
	c, err := p.opcuaClient(ctx, d.OPCUA)
	if err != nil {
		return nil, err
	}
	resp, err := c.Read(ctx, &ua.ReadRequest{
		NodesToRead:        []*ua.ReadValueID{{NodeID: nodeID, AttributeID: ua.AttributeIDValue}},
		TimestampsToReturn: ua.TimestampsToReturnNeither,
	})
	if err != nil {
		err = fmt.Errorf("%s: %w", d.Href, err)
		if !unreachable(err) {
			err = answer{err}
		}
		return nil, err
	}
	if len(resp.Results) != 1 {
		return nil, answer{fmt.Errorf("%s: %d results for one node", d.Href, len(resp.Results))}
	}
	// A bad status of the node is an answer too, which decode reports.
	return resp.Results[0], nil
}

// unreachable tells whether a failed request means that the server could
// not be reached. gopcua gives a service fault of the server as its status
// code, which is the answer to the request, but uses status codes for its
// own timeouts and lost connections as well.
func unreachable(err error) bool {
	var code ua.StatusCode
	if !errors.As(err, &code) {
		return true
	}
	switch code {
	case ua.StatusBadTimeout, ua.StatusBadServerNotConnected, ua.StatusBadConnectionClosed,
		ua.StatusBadSecureChannelIDInvalid, ua.StatusBadSecureChannelClosed, ua.StatusBadSecureChannelTokenUnknown,
		ua.StatusBadSessionIDInvalid, ua.StatusBadSessionClosed, ua.StatusBadSessionNotActivated:
		return true
	}
	return false
}

// subscribeOPCUA monitors the node, which the server samples every
// sampling (the plan's polling interval) and sends when it changed.
func (p *Pool) subscribeOPCUA(ctx context.Context, d *aid.Property, sampling time.Duration, deliver func(any, error)) (func(), error) {
	s, err := p.opcuaSession(d.OPCUA)
	if err != nil {
		return nil, err
	}
	nodeID, err := ua.ParseNodeID(d.OPCUA.NodeID)
	if err != nil {
		return nil, err
	}
	key := nodeID.String()
	h := &handler{device: d, deliver: deliver}

	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	if s.sub == nil {
		if err := s.subscribe(c); err != nil {
			s.release()
			return nil, err
		}
	}
	if s.idle != nil {
		s.idle.Stop()
	}
	// One value queued per item: the plan uses only the newest.
	item := monitor.Request{NodeID: nodeID, MonitoringMode: ua.MonitoringModeReporting, MonitoringParameters: &ua.MonitoringParameters{
		SamplingInterval: float64(sampling.Milliseconds()), QueueSize: 1, DiscardOldest: true,
	}}
	s.hmu.Lock()
	first := len(s.handlers[key]) == 0
	s.handlers[key] = append(s.handlers[key], h)
	s.hmu.Unlock()
	switch {
	case first:
		// The server sends the current value of a new item.
		if _, err := s.sub.AddMonitorItems(ctx, item); err != nil {
			s.remove(key, h)
			return nil, fmt.Errorf("%s: %w", d.Href, err)
		}
		s.sampling[key] = sampling
	default:
		// shortcut: the item keeps the shortest interval until its last plan
		// stops; recompute it on remove if longer-lived plans need that.
		// A server that can not modify items keeps sampling at the first
		// plan's interval.
		if sampling < s.sampling[key] && s.sub.ModifyMonitorItems(ctx, item) == nil {
			s.sampling[key] = sampling
		}
		// The item exists already, so the new plan reads the value itself,
		// past the breaker of the polled reads: the session works.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), opcuaTimeout)
			defer cancel()
			dv, err := p.readNode(ctx, d)
			var a answer
			if errors.As(err, &a) {
				err = a.error
			}
			if err != nil {
				deliver(nil, err)
				return
			}
			deliver(opcuaValue(d, dv))
		}()
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.remove(key, h)
	}, nil
}

// subscribe creates the subscription and starts its watchdog. The caller
// holds s.mu.
func (s *opcuaSession) subscribe(c *opcua.Client) error {
	m, err := monitor.NewNodeMonitor(c)
	if err != nil {
		return err
	}
	sub, err := m.Subscribe(context.Background(), &opcua.SubscriptionParameters{
		Interval: opcuaInterval,
		// A keep-alive every 10 s at most; the server ends the subscription
		// 30 s after DataLink stops asking, rather than gopcua's 1000 s.
		MaxKeepAliveCount: uint32(10 * time.Second / opcuaInterval),
		LifetimeCount:     uint32(30 * time.Second / opcuaInterval),
	}, s.receive)
	if err != nil {
		return fmt.Errorf("%s: %w", s.endpoint, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.sub, s.stopWatch = sub, cancel
	go s.watch(ctx, c)
	return nil
}

// remove unregisters the handler, removes the node's item after its last
// one, and the subscription after the last item. The caller holds s.mu.
func (s *opcuaSession) remove(key string, h *handler) {
	s.hmu.Lock()
	hs := slices.DeleteFunc(s.handlers[key], func(x *handler) bool { return x == h })
	if len(hs) > 0 {
		s.handlers[key] = hs
	} else {
		delete(s.handlers, key)
	}
	rest := len(s.handlers)
	s.hmu.Unlock()
	if len(hs) > 0 || s.sub == nil {
		return
	}
	delete(s.sampling, key)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if rest > 0 {
		_ = s.sub.RemoveNodes(ctx, key)
		return
	}
	_ = s.sub.Unsubscribe(ctx)
	s.sub = nil
	s.stopWatch()
	s.stopWatch = nil
	s.release()
}

// receive delivers a changed value to the plans that subscribe to its node.
func (s *opcuaSession) receive(_ *monitor.Subscription, msg *monitor.DataChangeMessage) {
	if msg.Error != nil || msg.NodeID == nil {
		return // a notification for no item DataLink knows
	}
	s.deliver(msg.NodeID.String(), msg.DataValue)
}

// deliver gives a node's value to the plans that subscribe to it.
func (s *opcuaSession) deliver(key string, dv *ua.DataValue) {
	s.hmu.Lock()
	hs := slices.Clone(s.handlers[key])
	s.hmu.Unlock()
	for _, h := range hs {
		h.deliver(opcuaValue(h.device, dv))
	}
}

// opcuaValue turns a data value into a value of the property's type.
func opcuaValue(d *aid.Property, dv *ua.DataValue) (any, error) {
	if dv == nil {
		return nil, fmt.Errorf("%s: no value", d.Href)
	}
	// Severity bits: 00 good, 01 uncertain, 10 bad.
	if uint32(dv.Status)&0xC0000000 != 0 {
		return nil, fmt.Errorf("%s: %w", d.Href, dv.Status)
	}
	v, err := plainValue(dv.Value.Value())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.Href, err)
	}
	return convert(v, d.Type)
}

// plainValue turns a variant's value into the values DataLink works with:
// float64, bool, string, and []any for arrays.
func plainValue(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, errors.New("no value")
	case bool, string:
		return x, nil
	case float32:
		// The shortest decimal of the float32, as for Modbus.
		return strconv.ParseFloat(strconv.FormatFloat(float64(x), 'g', -1, 32), 64)
	case float64:
		return x, nil
	case int8, int16, int32, uint8, uint16, uint32:
		return reflect.ValueOf(x).Convert(reflect.TypeFor[float64]()).Float(), nil
	case int64:
		if x < -(1<<53-1) || x > 1<<53-1 {
			return nil, fmt.Errorf("%d is outside the integers DataLink reads exactly", x)
		}
		return float64(x), nil
	case uint64:
		if x > 1<<53-1 {
			return nil, fmt.Errorf("%d is outside the integers DataLink reads exactly", x)
		}
		return float64(x), nil
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano), nil
	case []byte:
		return base64.StdEncoding.EncodeToString(x), nil
	case *ua.LocalizedText:
		return x.Text, nil
	case *ua.QualifiedName:
		return x.Name, nil
	case *ua.NodeID:
		return x.String(), nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Slice {
		out := make([]any, rv.Len())
		for i := range out {
			e, err := plainValue(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = e
		}
		return out, nil
	}
	return nil, fmt.Errorf("an OPC UA value of type %T is not supported", v)
}
