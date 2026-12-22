// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
)

// reconnectBackoff gives the delay before a connection is tried again. It
// stays short, since changes take effect only once DataLink is connected.
var reconnectBackoff = autopaho.NewExponentialBackoff(time.Second, 5*time.Second, 2*time.Second, 1.5)

// maxPacket is far above an event, whose data is the submodel's ID, the IDs
// of its assets and its semantic ID.
const maxPacket = 64 << 10

// MQTT subscribes to the topics on which BaSyx Go publishes its submodel
// events: {prefix}/submodelrepository/submodel/{created,updated,deleted}.
type MQTT struct {
	Broker      *url.URL // mqtt://, or mqtts:// or tls:// for TLS; with a port
	TopicPrefix string
	ClientID    string         // datalink- and a random suffix if empty
	RootCAs     *x509.CertPool // to check the broker's certificate; the system's if nil
	// ClientCertificate gives DataLink's client certificate to a broker that
	// asks for one (mTLS); none if nil.
	ClientCertificate func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	// Credential gives the user name and password, read at each connection
	// so that a rotated secret is used on the next one.
	Credential func() (user, password string, err error)
	Log        *slog.Logger
	Retry      time.Duration // between attempts to subscribe; 10s if zero
}

// Run delivers the events until ctx is done. An event can be delivered
// twice. The session starts clean at every connection, so lost is called
// once the subscription is in place again: events in between are missing.
// That includes the first connection, which may come after the first
// discovery started. deliver should not block: paho holds the following
// messages in memory meanwhile.
func (m *MQTT) Run(ctx context.Context, deliver func(Event), lost func()) {
	topic := m.TopicPrefix + "/submodelrepository/submodel/+"
	clientID := m.ClientID
	if clientID == "" {
		id := make([]byte, 6)
		_, _ = rand.Read(id)
		clientID = "datalink-" + hex.EncodeToString(id)
	}
	retry := m.Retry
	if retry == 0 {
		retry = 10 * time.Second
	}
	// One subscription loop at a time: a new connection stops the previous
	// one, which may still be waiting to retry.
	var mu sync.Mutex
	stopLoop := func() {}
	cfg := autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{m.Broker},
		KeepAlive:                     10, // seconds, to notice a broker that vanished
		CleanStartOnInitialConnection: true,
		ReconnectBackoff:              reconnectBackoff,
		// Asks MQTT 5 brokers not to send larger packets, since paho reads a
		// whole packet into memory before handing it over.
		ConnectPacketBuilder: func(c *paho.Connect, _ *url.URL) (*paho.Connect, error) {
			if m.Credential != nil {
				user, password, err := m.Credential()
				if err != nil {
					return nil, err
				}
				c.Username, c.UsernameFlag = user, user != ""
				c.Password, c.PasswordFlag = []byte(password), password != ""
			}
			if c.Properties == nil {
				c.Properties = &paho.ConnectProperties{}
			}
			size := uint32(maxPacket)
			c.Properties.MaximumPacketSize = &size
			return c, nil
		},
		OnConnectionUp: func(cm *autopaho.ConnectionManager, _ *paho.Connack) {
			m.Log.Info("connected to the MQTT broker of the events", "broker", m.Broker.Host)
			mu.Lock()
			stopLoop()
			lctx, cancel := context.WithCancel(ctx)
			stopLoop = cancel
			mu.Unlock()
			go m.subscribe(lctx, cm, topic, retry, lost)
		},
		OnConnectError: func(err error) {
			m.Log.Warn("connecting to the MQTT broker of the events failed", "broker", m.Broker.Host, "error", err)
		},
		ClientConfig: paho.ClientConfig{
			ClientID: clientID,
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){func(pr paho.PublishReceived) (bool, error) {
				m.receive(pr.Packet, deliver)
				return true, nil
			}},
		},
	}
	if m.Broker.Scheme != "mqtt" {
		cfg.TlsCfg = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: m.Broker.Hostname(), RootCAs: m.RootCAs,
			GetClientCertificate: m.ClientCertificate}
	}
	cm, err := autopaho.NewConnection(ctx, cfg)
	if err != nil {
		m.Log.Error("starting the MQTT client of the events failed", "error", err)
		return
	}
	<-ctx.Done()
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = cm.Disconnect(stop)
}

// subscribe subscribes until it succeeds, the connection drops (the next
// connection subscribes again) or ctx is done, which a new connection does.
func (m *MQTT) subscribe(ctx context.Context, cm *autopaho.ConnectionManager, topic string, retry time.Duration, lost func()) {
	for {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		// paho turns a refusal in the SUBACK into an error.
		_, err := cm.Subscribe(sctx, &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: topic, QoS: 1}}})
		cancel()
		switch {
		case ctx.Err() != nil, errors.Is(err, autopaho.ConnectionDownError):
			return
		case err == nil:
			m.Log.Info("following the events", "topic", topic)
			lost()
			return
		}
		m.Log.Warn("subscribing to the events failed", "topic", topic, "error", err, "retry", retry.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

func (m *MQTT) receive(p *paho.Publish, deliver func(Event)) {
	e, ok, err := parse(p.Payload)
	if err != nil {
		m.Log.Warn("an MQTT message is no event of a submodel", "topic", p.Topic, "error", err)
	} else if ok {
		deliver(e)
	}
}

// parse reads a CloudEvent in the structured JSON format in which BaSyx Go
// publishes to brokers. ok is false for an event of a kind DataLink does
// not follow, such as a change of a shell.
func parse(payload []byte) (e Event, ok bool, err error) {
	var r record
	if err := json.Unmarshal(payload, &r); err != nil {
		return Event{}, false, err
	}
	if r.Type != SubmodelCreated && r.Type != SubmodelUpdated && r.Type != SubmodelDeleted {
		return Event{}, false, nil
	}
	if r.ID == "" || r.Subject == "" {
		return Event{}, false, errors.New("the event has no id or subject")
	}
	return r.event(), true, nil
}
