// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package endpoint reads the sources of plans: devices over HTTP and MQTT
// through the allowlist, and AAS elements from the repository. It owns the
// connections and shares them between plans.
package endpoint

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/packets"
	"github.com/eclipse/paho.golang/paho"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// maxPayload bounds what DataLink reads from a device per value.
const maxPayload = 1 << 20

// Pool reads sources.
type Pool struct {
	guard   *netguard.Guard
	secrets secrets.Store
	aas     client.Server
	http    *http.Client
	log     *slog.Logger

	mu      sync.Mutex
	brokers map[string]*broker
}

// NewPool creates a pool. aas is the repository for AAS sources.
func NewPool(guard *netguard.Guard, store secrets.Store, aas client.Server, log *slog.Logger) *Pool {
	transport := &http.Transport{
		DialContext:         guard.DialContext,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Pool{
		guard:   guard,
		secrets: store,
		aas:     aas,
		http:    &http.Client{Transport: transport, Timeout: 10 * time.Second},
		log:     log,
		brokers: map[string]*broker{},
	}
}

// Read reads a polled source once.
func (p *Pool) Read(ctx context.Context, src plan.Source) (any, error) {
	if src.Device == nil {
		v, err := submodelrepository.GetSubmodelElementByPathValueOnly(ctx, p.aas, src.Submodel, src.Path, nil)
		if err != nil {
			return nil, err
		}
		return v, nil
	}
	return p.readHTTP(ctx, src.Device)
}

func (p *Pool) readHTTP(ctx context.Context, d *aid.Property) (any, error) {
	req, err := http.NewRequestWithContext(ctx, d.Method, d.Href, nil)
	if err != nil {
		return nil, err
	}
	if d.ContentType != "" {
		req.Header.Set("Accept", d.ContentType)
	}
	user, password, basic, err := p.credential(d)
	if err != nil {
		return nil, err
	}
	if basic {
		req.SetBasicAuth(user, password)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPayload+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s %s: %s", d.Method, d.Href, resp.Status)
	}
	if len(body) > maxPayload {
		return nil, fmt.Errorf("%s %s: response larger than %d bytes", d.Method, d.Href, maxPayload)
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = d.ContentType
	}
	return Decode(contentType, d.Type, d.Keys, body)
}

// credential gives the basic credential if the endpoint's security needs
// one. nosec needs none; the plan compiler rejects other schemes.
func (p *Pool) credential(d *aid.Property) (user, password string, basic bool, err error) {
	for name, scheme := range d.Security {
		if scheme == "basic" {
			user, password, err = p.secrets.Basic(d.AIDSubmodelID, d.Interface, name, d.Base)
			return user, password, true, err
		}
	}
	return "", "", false, nil
}

// Subscribe subscribes a pushed source. deliver is called with each value
// or decoding error, from the MQTT client's goroutine. The returned function
// ends the subscription.
func (p *Pool) Subscribe(ctx context.Context, src plan.Source, deliver func(any, error)) (func(), error) {
	d := src.Device
	u, err := url.Parse(d.Base)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "mqtt" && u.Scheme != "tcp" {
		return nil, fmt.Errorf("MQTT over %s is not supported yet", u.Scheme)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "1883")
	}
	user, password, _, err := p.credential(d)
	if err != nil {
		return nil, err
	}
	topic := d.Href
	if t, err := url.Parse(d.Href); err == nil && t.IsAbs() {
		topic = strings.TrimPrefix(t.Path, "/")
	}

	key := host + "\x00" + user
	p.mu.Lock()
	b, ok := p.brokers[key]
	if !ok {
		b, err = p.connect(host, user, password)
		if err != nil {
			p.mu.Unlock()
			return nil, err
		}
		p.brokers[key] = b
	}
	h := &handler{device: d, deliver: deliver}
	first := b.add(topic, h)
	p.mu.Unlock()

	if first {
		b.subscribe(ctx, topic, d.QoS)
	}
	return func() {
		p.mu.Lock()
		last, empty := b.remove(topic, h)
		if empty {
			delete(p.brokers, key)
		}
		p.mu.Unlock()
		if empty {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = b.cm.Disconnect(ctx)
		} else if last {
			b.unsubscribe(topic)
		}
	}, nil
}

type handler struct {
	device  *aid.Property
	deliver func(any, error)
}

// broker is one MQTT connection, shared by every plan that uses the broker
// with the same user.
type broker struct {
	cm  *autopaho.ConnectionManager
	log *slog.Logger

	mu     sync.Mutex
	topics map[string]map[*handler]bool
	qos    map[string]byte
}

func (p *Pool) connect(host, user, password string) (*broker, error) {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	b := &broker{log: p.log.With("broker", host), topics: map[string]map[*handler]bool{}, qos: map[string]byte{}}
	server := &url.URL{Scheme: "mqtt", Host: host}
	cm, err := autopaho.NewConnection(context.Background(), autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{server},
		KeepAlive:                     30,
		CleanStartOnInitialConnection: true,
		ReconnectBackoff:              autopaho.DefaultExponentialBackoff(),
		ConnectUsername:               user,
		ConnectPassword:               []byte(password),
		AttemptConnection: func(ctx context.Context, _ autopaho.ClientConfig, u *url.URL) (net.Conn, error) {
			conn, err := p.guard.DialContext(ctx, "tcp", u.Host)
			if err != nil {
				return nil, err
			}
			return packets.NewThreadSafeConn(conn), nil
		},
		OnConnectionUp: func(_ *autopaho.ConnectionManager, _ *paho.Connack) {
			b.log.Info("connected to MQTT broker")
			go b.resubscribe()
		},
		OnConnectError: func(err error) {
			b.log.Warn("MQTT connection failed", "error", err)
			b.fail(err)
		},
		ClientConfig: paho.ClientConfig{
			ClientID:          "datalink-" + hex.EncodeToString(id),
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){b.receive},
		},
	})
	if err != nil {
		return nil, err
	}
	b.cm = cm
	return b, nil
}

// add registers the handler and tells whether it is the topic's first.
func (b *broker) add(topic string, h *handler) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.topics[topic] == nil {
		b.topics[topic] = map[*handler]bool{}
		b.qos[topic] = h.device.QoS
	}
	b.topics[topic][h] = true
	return len(b.topics[topic]) == 1
}

// remove unregisters the handler and tells whether it was the topic's last
// and whether the broker has no topics left.
func (b *broker) remove(topic string, h *handler) (last, empty bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.topics[topic], h)
	if len(b.topics[topic]) == 0 {
		delete(b.topics, topic)
		delete(b.qos, topic)
		last = true
	}
	return last, len(b.topics) == 0
}

func (b *broker) subscribe(ctx context.Context, topic string, qos byte) {
	// Before the first connection, resubscribe in OnConnectionUp covers it.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := b.cm.Subscribe(ctx, &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: topic, QoS: qos}}}); err != nil {
		b.log.Debug("MQTT subscribe deferred", "topic", topic, "error", err)
	}
}

func (b *broker) unsubscribe(topic string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = b.cm.Unsubscribe(ctx, &paho.Unsubscribe{Topics: []string{topic}})
}

// resubscribe subscribes every topic after a (re)connection, since the
// session starts clean.
func (b *broker) resubscribe() {
	b.mu.Lock()
	var subs []paho.SubscribeOptions
	for topic := range b.topics {
		subs = append(subs, paho.SubscribeOptions{Topic: topic, QoS: b.qos[topic]})
	}
	b.mu.Unlock()
	if len(subs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := b.cm.Subscribe(ctx, &paho.Subscribe{Subscriptions: subs}); err != nil {
		b.log.Warn("MQTT subscribe failed", "error", err)
		b.fail(err)
	}
}

func (b *broker) receive(pr paho.PublishReceived) (bool, error) {
	b.mu.Lock()
	var handlers []*handler
	for h := range b.topics[pr.Packet.Topic] {
		handlers = append(handlers, h)
	}
	b.mu.Unlock()
	for _, h := range handlers {
		contentType := h.device.ContentType
		if pr.Packet.Properties != nil && pr.Packet.Properties.ContentType != "" {
			contentType = pr.Packet.Properties.ContentType
		}
		if len(pr.Packet.Payload) > maxPayload {
			h.deliver(nil, fmt.Errorf("MQTT message larger than %d bytes", maxPayload))
			continue
		}
		h.deliver(Decode(contentType, h.device.Type, h.device.Keys, pr.Packet.Payload))
	}
	return true, nil
}

// fail reports a connection error to every handler.
func (b *broker) fail(err error) {
	b.mu.Lock()
	var handlers []*handler
	for _, hs := range b.topics {
		for h := range hs {
			handlers = append(handlers, h)
		}
	}
	b.mu.Unlock()
	for _, h := range handlers {
		h.deliver(nil, err)
	}
}

// Decode turns a payload into a value of the AID type: float64 for number
// and integer, bool, string, or for object and array the decoded JSON. keys
// select a nested property.
func Decode(contentType, typ string, keys []string, payload []byte) (any, error) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if contentType == "" {
		mediaType, err = "application/json", nil
	}
	if err != nil {
		return nil, fmt.Errorf("content type %q: %w", contentType, err)
	}
	var v any
	switch {
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		if err := json.Unmarshal(payload, &v); err != nil {
			return nil, fmt.Errorf("payload is not JSON: %w", err)
		}
	case mediaType == "text/plain":
		v = strings.TrimSpace(string(payload))
	default:
		return nil, fmt.Errorf("content type %s is not supported yet", mediaType)
	}
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("value has no key %q", k)
		}
		if v, ok = m[k]; !ok {
			return nil, fmt.Errorf("value has no key %q", k)
		}
	}
	return convert(v, typ)
}

func convert(v any, typ string) (any, error) {
	switch typ {
	case "number", "integer":
		var f float64
		switch x := v.(type) {
		case float64:
			f = x
		case string:
			var err error
			if f, err = strconv.ParseFloat(x, 64); err != nil {
				return nil, fmt.Errorf("%q is not a number", x)
			}
		default:
			return nil, fmt.Errorf("%v is not a number", v)
		}
		if math.IsNaN(f) || math.IsInf(f, 0) || (typ == "integer" && f != math.Trunc(f)) {
			return nil, fmt.Errorf("%v is not a valid %s", f, typ)
		}
		return f, nil
	case "boolean":
		switch x := v.(type) {
		case bool:
			return x, nil
		case string:
			if b, err := strconv.ParseBool(x); err == nil {
				return b, nil
			}
		}
		return nil, fmt.Errorf("%v is not a boolean", v)
	case "string":
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("%v is not a string", v)
	}
	if v == nil {
		return nil, errors.New("no value")
	}
	return v, nil
}
