// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package endpoint reads the sources of plans: devices over HTTP, MQTT,
// Modbus TCP, EtherNet/IP, S7, OPC UA, BACnet/IP, SNMP and IO-Link masters' REST APIs through the
// allowlist, and AAS elements from the
// repository or the endpoints of the registries. It owns the connections and shares them between plans.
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
	"maps"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/packets"
	"github.com/eclipse/paho.golang/paho"
	"github.com/gopcua/opcua/ua"
	"github.com/gosnmp/gosnmp"
	"github.com/otfabric/go-bacnet"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// maxPayload bounds what DataLink reads from a device per value; maxPacket
// adds room for the MQTT header and properties.
const (
	maxPayload = 1 << 20
	maxPacket  = maxPayload + 1<<16
)

// subscribeRetry is the delay before a topic the broker refused is tried
// again. A variable for tests.
var subscribeRetry = 30 * time.Second

// reconnectBackoff gives the delay before an MQTT connection is tried again.
// It stays short, since messages published until then are lost.
var reconnectBackoff = autopaho.NewExponentialBackoff(time.Second, 5*time.Second, 2*time.Second, 1.5)

// Pool reads sources.
type Pool struct {
	guard   *netguard.Guard
	secrets secrets.Store
	aas     aasclient.Submodels
	http    *http.Client
	log     *slog.Logger

	mu       sync.Mutex
	brokers  map[string]*broker
	enip     map[aid.ENIPStation]*enipSession
	s7       map[aid.S7Station]*s7Session
	modbus   map[string]*modbusConn   // by host and unit
	breakers map[string]*breaker      // of failing HTTP and OPC UA endpoints
	polls    map[string]*pollGroup    // by request and interval
	opcua    map[string]*opcuaSession // by aid.OPCUA.Key
	// publishers are the MQTT connections for writes, apart from those of
	// the subscriptions, which close once no plan subscribes.
	publishers map[string]*publisher
	dataTypes  sync.Map // the OPC UA data types of written nodes, by session key and node

	// OPCUAQueueSize is the requested queue size per monitored item.
	// Set it before using the pool. Zero keeps the default of one.
	OPCUAQueueSize uint32
	// OPCUASecurity is for OPC UA channels with a security policy. Set it
	// before the pool is used.
	OPCUASecurity OPCUASecurity
	// MQTTSecurity is for mqtts brokers. Set it before the pool is used.
	MQTTSecurity MQTTSecurity
}

// connections counts the connections to devices and brokers that the pool
// holds. Modbus, EtherNet/IP, S7 and secured OPC UA connections count down when they drop and
// up when they are dialed again; MQTT connections and unsecured OPC UA
// sessions reconnect on their own and count while they do. HTTP connections
// are pooled by net/http and not counted.
var (
	connections, _ = otel.Meter("github.com/eclipse-basyx/basyx-datalink/internal/endpoint").Int64UpDownCounter("datalink.connections",
		metric.WithDescription("Connections the pool holds to devices and brokers by protocol: mqtt, modbus, ethernetip, s7 or opcua. MQTT and unsecured OPC UA ones count while they reconnect"))
	mqttConnection   = metric.WithAttributeSet(attribute.NewSet(attribute.String("protocol", "mqtt")))
	enipConnection   = metric.WithAttributeSet(attribute.NewSet(attribute.String("protocol", "ethernetip")))
	s7Connection     = metric.WithAttributeSet(attribute.NewSet(attribute.String("protocol", "s7")))
	modbusConnection = metric.WithAttributeSet(attribute.NewSet(attribute.String("protocol", "modbus")))
	opcuaConnection  = metric.WithAttributeSet(attribute.NewSet(attribute.String("protocol", "opcua")))
)

// NewPool creates a pool. aas reads the AAS sources.
func NewPool(guard *netguard.Guard, store secrets.Store, aas aasclient.Submodels, log *slog.Logger) *Pool {
	transport := &http.Transport{
		DialContext:         guard.DialContext,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Pool{
		guard:   guard,
		secrets: store,
		aas:     aas,
		http: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
			// A redirect could carry the credential to another port of the host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		log:      log,
		brokers:  map[string]*broker{},
		enip:     map[aid.ENIPStation]*enipSession{},
		s7:       map[aid.S7Station]*s7Session{},
		modbus:   map[string]*modbusConn{},
		breakers: map[string]*breaker{},
		polls:    map[string]*pollGroup{},
		opcua:    map[string]*opcuaSession{},

		publishers: map[string]*publisher{},
	}
}

// Read reads a polled source once.
func (p *Pool) Read(ctx context.Context, src plan.Source) (any, error) {
	raw, err := p.fetch(ctx, src)
	if err != nil {
		return nil, err
	}
	return decode(src, raw)
}

// fetch sends the source's request and gives the answer, which sources
// with the same requestKey share.
func (p *Pool) fetch(ctx context.Context, src plan.Source) (any, error) {
	switch d := src.Device; {
	case d == nil:
		return p.aas.Value(ctx, src.Submodel, src.Path)
	case d.Binding == aid.BindingMTConnect:
		a, err := p.fetchHTTP(ctx, d)
		if err != nil {
			return nil, err
		}
		return parseMTConnect(a.body)
	case d.Modbus != nil:
		return p.fetchModbus(ctx, d)
	case d.S7 != nil:
		return p.fetchS7(ctx, d)
	case d.ENIP != nil:
		return p.fetchENIP(ctx, d)
	case d.OPCUA != nil:
		return p.fetchOPCUA(ctx, d)
	case d.BACnet != nil:
		return p.fetchBACnet(ctx, d.BACnet)
	case d.SNMP != nil:
		return p.fetchSNMP(ctx, d)
	default:
		return p.fetchHTTP(ctx, d)
	}
}

// decode gives the source's value in the answer of fetch.
func decode(src plan.Source, raw any) (any, error) {
	switch d := src.Device; {
	case d == nil:
		return raw, nil
	case d.Modbus != nil:
		return decodeModbusValue(d, raw.([]byte))
	case d.Binding == aid.BindingMTConnect:
		return raw.(mtSnapshot).value(d.MTConnectID, d.Type)
	case d.S7 != nil:
		return decodeS7(d.S7, raw.([]byte))
	case d.ENIP != nil:
		return decodeENIP(d.ENIP, raw.([]byte))
	case d.OPCUA != nil:
		return opcuaValue(d, raw.(*ua.DataValue))
	case d.BACnet != nil:
		return bacnetValue(d, raw.(bacnet.ApplicationValue))
	case d.SNMP != nil:
		return snmpValue(d, raw.(gosnmp.SnmpPDU))
	case d.IOLink != nil:
		return decodeIOLink(d, raw.(*httpAnswer).body)
	default:
		a := raw.(*httpAnswer)
		contentType := d.ContentType
		if contentType == "" {
			contentType = a.contentType
		}
		return Decode(contentType, d.Type, d.Keys, a.body)
	}
}

// requestKey is the same for sources whose fetch sends the same request:
// the same endpoint, form and credential.
func requestKey(src plan.Source) string {
	switch d := src.Device; {
	case d == nil:
		return "aas\x00" + src.Submodel + "\x00" + src.Path
	case d.Modbus != nil:
		m := d.Modbus
		return fmt.Sprintf("modbus\x00%s\x00%d\x00%d\x00%d\x00%d\x00%s", m.Host, m.Unit, m.Function, m.Address, m.Quantity, m.Timeout)
	case d.OPCUA != nil:
		return "opcua\x00" + d.OPCUA.Key() + "\x00" + d.OPCUA.NodeID
	case d.BACnet != nil:
		return d.Href
	case d.S7 != nil:
		return fmt.Sprintf("%s/%d", d.Href, d.S7.Address.Size)
	case d.ENIP != nil:
		return d.Href + "/" + d.ENIP.Type.String()
	case d.SNMP != nil:
		s := d.SNMP
		return "snmp\x00" + d.Href + "\x00" + s.Version + "\x00" + d.AIDSubmodelID + "\x00" + d.Interface + "\x00" + s.Community
	default:
		credential := ""
		if name := basicScheme(d); name != "" {
			credential = d.AIDSubmodelID + "\x00" + d.Interface + "\x00" + name
		}
		return d.Binding + "\x00" + d.Method + "\x00" + d.Href + "\x00" + d.ContentType + "\x00" + credential
	}
}

func (p *Pool) fetchHTTP(ctx context.Context, d *aid.Property) (*httpAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, d.Method, d.Href, nil)
	if err != nil {
		return nil, err
	}
	if d.ContentType != "" {
		req.Header.Set("Accept", d.ContentType)
	}
	user, password, basic, err := p.credential(d, d.Href)
	if err != nil {
		return nil, err
	}
	if basic {
		req.SetBasicAuth(user, password)
	}
	got, err := p.guarded(ctx, "http "+req.URL.Scheme+"://"+req.URL.Host, d.Method+" "+d.Href, func() (any, error) {
		resp, err := p.http.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxPayload+1))
		if err != nil {
			return nil, err
		}
		return httpResponse{resp, body}, nil
	})
	if err != nil {
		return nil, err
	}
	resp, body := got.(httpResponse).resp, got.(httpResponse).body
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s %s: %s", d.Method, d.Href, resp.Status)
	}
	if len(body) > maxPayload {
		return nil, fmt.Errorf("%s %s: response larger than %d bytes", d.Method, d.Href, maxPayload)
	}
	return &httpAnswer{contentType: resp.Header.Get("Content-Type"), body: body}, nil
}

// httpResponse is a response with its body read.
type httpResponse struct {
	resp *http.Response
	body []byte
}

// httpAnswer is the part of a response that decode needs.
type httpAnswer struct {
	contentType string
	body        []byte
}

// credential gives the basic credential if the endpoint's security needs
// one, checked against the URL it will be sent to. nosec needs none; the plan
// compiler rejects other schemes.
func (p *Pool) credential(d *aid.Property, target string) (user, password string, basic bool, err error) {
	if name := basicScheme(d); name != "" {
		user, password, err = p.secrets.Basic(d.AIDSubmodelID, d.Interface, name, target)
		return user, password, true, err
	}
	return "", "", false, nil
}

// basicScheme gives the name of the property's basic scheme, or "" for
// nosec.
func basicScheme(d *aid.Property) string {
	var names []string
	for name, scheme := range d.Security {
		if scheme == "basic" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return slices.Min(names)
}

// Metadata belongs to one observation, including a rejected reading.
// The native fields are absent when the protocol supplies no quality.
type Metadata struct {
	ReceivedAt time.Time `json:"receivedAt,omitzero"`
	*OPCUAMetadata
}

// Deliver passes a decoded value and its metadata together to a runner.
type Deliver func(value any, meta Metadata, err error)

func (deliver Deliver) plain(value any, err error) {
	deliver(value, Metadata{ReceivedAt: time.Now().UTC()}, err)
}

// Subscribe subscribes a pushed source. deliver is called with each value
// or decoding error, from any goroutine. The returned function ends the
// subscription.
func (p *Pool) Subscribe(ctx context.Context, src plan.Source, deliver func(any, error)) (func(), error) {
	return p.SubscribeSamples(ctx, src, func(v any, _ Metadata, err error) { deliver(v, err) })
}

// SubscribeSamples includes acquisition metadata for running plans.
func (p *Pool) SubscribeSamples(ctx context.Context, src plan.Source, deliver Deliver) (func(), error) {
	d := src.Device
	if d.CAN != nil {
		return p.subscribeCAN(ctx, d, deliver.plain)
	}
	if d.BACnet != nil {
		return p.subscribeBACnet(ctx, d, deliver.plain)
	}
	if d.OPCUA != nil {
		return p.subscribeOPCUA(ctx, d, src.Sampling, deliver)
	}
	u, err := aid.MQTTBroker(d.Base)
	if err != nil {
		return nil, err
	}
	// A secret that can not be read yet fails the subscription, which the
	// runner tries again.
	if _, _, _, err := p.credential(d, d.Base); err != nil {
		return nil, err
	}
	topics := []string{d.Href}
	if d.SparkplugMetric != "" {
		parts := strings.Split(d.Href, "/")
		prefix, node, device := parts[0]+"/"+parts[1]+"/", "/"+parts[3], "/"+parts[4]
		topics = []string{prefix + "NDEATH" + node, prefix + "NBIRTH" + node, prefix + "DDEATH" + node + device, prefix + "DBIRTH" + node + device, d.Href}
	}

	// One connection per broker and credential binding, whose secret it
	// reads on reconnecting; nosec sources share one without a credential.
	key := brokerKey(u, d)
	p.mu.Lock()
	b, ok := p.brokers[key]
	if !ok {
		// Read on every connection attempt, so that a corrected or rotated
		// secret is used without a restart.
		credential := func() (string, string, error) {
			user, password, _, err := p.credential(d, d.Base)
			return user, password, err
		}
		b, err = p.connect(u, credential)
		if err != nil {
			p.mu.Unlock()
			return nil, err
		}
		p.brokers[key] = b
		connections.Add(context.Background(), 1, mqttConnection)
	}
	h := &handler{device: d, deliver: deliver, topics: topics}
	first, refused := b.add(h)
	p.mu.Unlock()
	if refused != nil {
		h.deliver.plain(nil, refused)
	}
	for _, topic := range first {
		b.subscribe(ctx, b.cm, topic, d.QoS)
	}
	return func() {
		p.mu.Lock()
		var last []string
		var empty bool
		for _, topic := range topics {
			var removed bool
			removed, empty = b.remove(topic, h)
			if removed {
				last = append(last, topic)
			}
		}
		if empty {
			delete(p.brokers, key)
			connections.Add(context.Background(), -1, mqttConnection)
		}
		p.mu.Unlock()
		if empty {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = b.cm.Disconnect(ctx)
		} else if len(last) > 0 {
			b.unsubscribe(last)
		}
	}, nil
}

type handler struct {
	sparkplug sparkplugState
	topics    []string
	device    *aid.Property
	deliver   Deliver
}

// broker is one MQTT connection, shared by every plan that uses the broker
// with the same credential binding, or by all nosec plans of the broker.
type broker struct {
	cm    *autopaho.ConnectionManager
	log   *slog.Logger
	retry time.Duration

	changes sync.RWMutex // order UNSUBSCRIBE against replacement SUBSCRIBEs
	mu      sync.Mutex
	topics  map[string]map[*handler]bool
	qos     map[string]byte
	blocked map[string]error       // nil while awaiting SUBACK, otherwise the refusal
	retries map[string]*time.Timer // at most one pending retry per topic
}

// brokerKey names a connection: by TLS or not, broker and credential binding.
func brokerKey(u *url.URL, d *aid.Property) string {
	key := u.Host + "\x00"
	if u.Scheme == "mqtts" {
		key = "mqtts://" + key
	}
	if name := basicScheme(d); name != "" {
		key += strings.Join([]string{d.AIDSubmodelID, d.Interface, name}, "\x00")
	}
	return key
}

func (p *Pool) connect(server *url.URL, credential func() (string, string, error)) (*broker, error) {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	b := &broker{log: p.log.With("broker", server.Host), retry: subscribeRetry,
		blocked: map[string]error{}, topics: map[string]map[*handler]bool{}, qos: map[string]byte{}, retries: map[string]*time.Timer{}}
	cm, err := autopaho.NewConnection(context.Background(), autopaho.ClientConfig{
		// Without a login in the base, since autopaho's errors have the URL.
		ServerUrls:                    []*url.URL{{Scheme: server.Scheme, Host: server.Host}},
		KeepAlive:                     10, // seconds, to notice a broker that vanished
		CleanStartOnInitialConnection: true,
		ReconnectBackoff:              reconnectBackoff,
		// Asks MQTT 5 brokers not to send packets DataLink would refuse anyway,
		// since paho reads a whole packet into memory before handing it over.
		ConnectPacketBuilder: func(c *paho.Connect, _ *url.URL) (*paho.Connect, error) {
			user, password, err := credential()
			if err != nil {
				return nil, err
			}
			c.Username, c.UsernameFlag = user, user != ""
			c.Password, c.PasswordFlag = []byte(password), password != ""
			if c.Properties == nil {
				c.Properties = &paho.ConnectProperties{}
			}
			size := uint32(maxPacket)
			c.Properties.MaximumPacketSize = &size
			return c, nil
		},
		AttemptConnection: func(ctx context.Context, _ autopaho.ClientConfig, u *url.URL) (net.Conn, error) {
			conn, err := p.dialMQTT(ctx, u)
			if err != nil {
				return nil, err
			}
			return packets.NewThreadSafeConn(conn), nil
		},
		OnConnectionUp: func(cm *autopaho.ConnectionManager, _ *paho.Connack) {
			b.log.Info("connected to MQTT broker")
			go b.resubscribe(cm) // b.cm may not be set yet
		},
		OnConnectionDown: func() bool {
			b.resetSparkplug()
			return true
		},
		OnConnectError: func(err error) {
			b.log.Warn("MQTT connection failed", "error", err)
			b.fail("", err)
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

// Register all topics together so a new source inherits existing refusals.
func (b *broker) add(h *handler) (first []string, refused error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, topic := range h.topics {
		if b.topics[topic] == nil {
			b.blocked[topic] = nil
			b.topics[topic] = map[*handler]bool{}
			b.qos[topic] = h.device.QoS
			first = append(first, topic)
		}
		b.topics[topic][h] = true
		if err := b.blocked[topic]; err != nil && h.device.SparkplugMetric != "" {
			refused = err
		}
	}
	return first, refused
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
		delete(b.blocked, topic)
		b.stopRetry(topic)
		last = true
	}
	return last, len(b.topics) == 0
}

func (b *broker) subscribe(ctx context.Context, cm *autopaho.ConnectionManager, topic string, qos byte) {
	b.changes.RLock()
	defer b.changes.RUnlock()
	// This attempt replaces a pending retry, such as after a reconnection.
	// A topic whose last plan stopped meanwhile is not subscribed again.
	b.mu.Lock()
	b.stopRetry(topic)
	used := len(b.topics[topic]) > 0
	b.mu.Unlock()
	if !used {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := cm.Subscribe(ctx, &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: topic, QoS: qos}}})
	switch {
	case err == nil:
		b.mu.Lock()
		delete(b.blocked, topic)
		b.mu.Unlock()
	case errors.Is(err, autopaho.ConnectionDownError):
		// resubscribe covers it once the connection is up.
		b.log.Debug("MQTT subscribe deferred", "topic", topic)
	default:
		b.log.Warn("MQTT subscribe failed", "topic", topic, "error", err, "retry", b.retry.String())
		b.fail(topic, fmt.Errorf("subscribing to %s: %w", topic, err))
		// The broker may allow it later, such as after an ACL change.
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(b.topics[topic]) > 0 && b.retries[topic] == nil {
			b.retries[topic] = time.AfterFunc(b.retry, func() {
				b.subscribe(context.Background(), cm, topic, qos)
			})
		}
	}
}

// stopRetry stops the topic's pending retry. The caller holds b.mu.
func (b *broker) stopRetry(topic string) {
	if t := b.retries[topic]; t != nil {
		t.Stop()
		delete(b.retries, topic)
	}
}

func (b *broker) unsubscribe(topics []string) {
	// A new mapping may have registered since the last reader left. If
	// it registers later, its SUBSCRIBE must follow this UNSUBSCRIBE.
	b.changes.Lock()
	defer b.changes.Unlock()
	b.mu.Lock()
	topics = slices.DeleteFunc(topics, func(topic string) bool { return len(b.topics[topic]) > 0 })
	b.mu.Unlock()
	if len(topics) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = b.cm.Unsubscribe(ctx, &paho.Unsubscribe{Topics: topics})
}

// resubscribe subscribes every topic after a (re)connection, since the
// session starts clean.
func (b *broker) resubscribe(cm *autopaho.ConnectionManager) {
	b.mu.Lock()
	qos := maps.Clone(b.qos)
	b.mu.Unlock()
	// One topic per SUBSCRIBE, so a refused topic fails only its own plans.
	topics := slices.Collect(maps.Keys(qos))
	slices.SortFunc(topics, func(a, b string) int { return sparkplugOrder(a) - sparkplugOrder(b) })
	for _, topic := range topics {
		b.subscribe(context.Background(), cm, topic, qos[topic])
	}
}

func (b *broker) receive(pr paho.PublishReceived) (bool, error) {
	meta := Metadata{ReceivedAt: time.Now().UTC()}
	b.mu.Lock()
	var handlers []*handler
	// Shared topics may already deliver while the other SUBACKs are
	// pending. A Sparkplug value requires all earlier lifecycle topics.
	// Always process lifecycle events so a death cannot go unnoticed.
	order := sparkplugOrder(pr.Packet.Topic)
collect:
	for h := range b.topics[pr.Packet.Topic] {
		if h.device.SparkplugMetric != "" && order > 0 {
			for _, topic := range h.topics {
				if err, pending := b.blocked[topic]; pending && (err != nil || sparkplugOrder(topic) < order) {
					continue collect
				}
			}
		}
		handlers = append(handlers, h)
	}
	b.mu.Unlock()
	for _, h := range handlers {
		if h.device.SparkplugMetric != "" {
			h.sparkplug.receive(h, pr.Packet.Topic, pr.Packet.Payload, meta)
			continue
		}
		contentType := h.device.ContentType
		if contentType == "" && pr.Packet.Properties != nil {
			contentType = pr.Packet.Properties.ContentType
		}
		if len(pr.Packet.Payload) > maxPayload {
			h.deliver(nil, meta, fmt.Errorf("MQTT message larger than %d bytes", maxPayload))
			continue
		}
		v, err := Decode(contentType, h.device.Type, h.device.Keys, pr.Packet.Payload)
		h.deliver(v, meta, err)
	}
	return true, nil
}

// fail reports an error to the handlers of the topic, or with topic "" to
// every handler.
func (b *broker) fail(topic string, err error) {
	b.mu.Lock()
	if topic != "" && len(b.topics[topic]) > 0 {
		b.blocked[topic] = err
	}
	handlers := map[*handler]bool{}
	for t, hs := range b.topics {
		if topic != "" && t != topic {
			continue
		}
		for h := range hs {
			handlers[h] = true
		}
	}
	b.mu.Unlock()
	for h := range handlers {
		if h.device.SparkplugMetric != "" {
			h.sparkplug.disconnect()
		}
		h.deliver.plain(nil, err)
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

// describe names a decoded value in an error without quoting a payload of
// up to maxPayload bytes into the log.
func describe(v any) string {
	switch x := v.(type) {
	case string:
		if len(x) > 64 {
			return fmt.Sprintf("a string of %d bytes", len(x))
		}
		return strconv.Quote(x)
	case map[string]any:
		return "a JSON object"
	case []any:
		return "a JSON array"
	case nil:
		return "null"
	}
	return fmt.Sprint(v)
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
				return nil, fmt.Errorf("%s is not a number", describe(x))
			}
		default:
			return nil, fmt.Errorf("%s is not a number", describe(v))
		}
		if math.IsNaN(f) || math.IsInf(f, 0) || (typ == "integer" && f != math.Trunc(f)) {
			return nil, fmt.Errorf("%v is not a valid %s", f, typ)
		}
		// Beyond 2^53 a float64 rounds integers, as the AAS client refuses too.
		if typ == "integer" && math.Abs(f) > 1<<53-1 {
			return nil, fmt.Errorf("%v is outside the integers DataLink reads exactly", f)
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
		return nil, fmt.Errorf("%s is not a boolean", describe(v))
	case "string":
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("%s is not a string", describe(v))
	}
	if v == nil {
		return nil, errors.New("no value")
	}
	return v, nil
}

// JSONValue gives a value as JSON can encode it. A device can deliver NaN
// or infinity as a float without a type in the AID, which JSON has not;
// they come as text, as would anything else JSON refuses.
func JSONValue(v any) any {
	if _, err := json.Marshal(v); err != nil {
		return fmt.Sprint(v)
	}
	return v
}
