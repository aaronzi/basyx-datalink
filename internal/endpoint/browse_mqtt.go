// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"mime"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eclipse/paho.golang/packets"
	"github.com/eclipse/paho.golang/paho"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// mqttListen is how long browsing an MQTT broker listens. A variable for
// tests.
var mqttListen = 5 * time.Second

// browseQueue is how many messages paho holds for browsing; a full queue
// holds up reading, so that a busy broker can not fill the memory.
// maxTopicLength leaves out longer topics, which no AID would name.
const browseQueue, maxTopicLength uint16 = 16, 1024

// Topic is an MQTT topic, as browsing lists it.
type Topic struct {
	Topic       string `json:"topic"`
	Href        string `json:"href"`                  // for the AID form: the topic after a /, as Studio writes it
	Type        string `json:"type,omitempty"`        // the AID type the payloads suggest, if they agree
	ContentType string `json:"contentType,omitempty"` // for the form, if not JSON, DataLink's default
}

// BrowseMQTT subscribes the filter on the broker, with the credential bound
// to the interface's basic scheme if it has one, listens for a few seconds and lists the topics of the messages it got,
// retained ones included, by name, at most 1000; truncated says there were
// more, or longer ones. Topics that publish nothing meanwhile are missing.
// A broker that closes the connection meanwhile gives an error.
func (p *Pool) BrowseMQTT(ctx context.Context, broker *url.URL, filter string, itf *aid.Property) (topics []Topic, truncated bool, err error) {
	user, password, _, err := p.credential(itf, broker.String())
	if err != nil {
		return nil, false, err
	}
	conn, err := p.guard.DialContext(ctx, "tcp", broker.Host)
	if err != nil {
		return nil, false, err
	}
	type seen struct {
		types, contentTypes map[string]bool
	}
	var mu sync.Mutex
	got, more := map[string]*seen{}, false // the callback runs on paho's goroutine until the disconnect
	var done atomic.Bool                   // past the listening: messages paho still holds are dropped
	lost := make(chan error, 1)
	report := func(err error) {
		select {
		case lost <- err:
		default:
		}
	}
	c := paho.NewClient(paho.ClientConfig{
		Conn:          packets.NewThreadSafeConn(conn),
		OnClientError: report,
		OnServerDisconnect: func(d *paho.Disconnect) {
			report(fmt.Errorf("the broker closed the connection (reason code 0x%02x)", d.ReasonCode))
		},
		OnPublishReceived: []func(paho.PublishReceived) (bool, error){func(pr paho.PublishReceived) (bool, error) {
			if done.Load() {
				return true, nil
			}
			mu.Lock()
			defer mu.Unlock()
			s, ok := got[pr.Packet.Topic]
			if !ok {
				if len(got) == maxBrowse || len(pr.Packet.Topic) > int(maxTopicLength) {
					more = true
					return true, nil
				}
				s = &seen{types: map[string]bool{}, contentTypes: map[string]bool{}}
				got[pr.Packet.Topic] = s
			}
			contentType := ""
			if pr.Packet.Properties != nil {
				contentType = pr.Packet.Properties.ContentType
			}
			typ, contentType := suggest(contentType, pr.Packet.Payload)
			s.types[typ], s.contentTypes[contentType] = true, true
			return true, nil
		}},
	})
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	size, queue := uint32(maxPacket), browseQueue
	// paho gives a refused connection or subscription as an error with its reason code.
	if _, err := c.Connect(ctx, &paho.Connect{ClientID: "datalink-browse-" + hex.EncodeToString(id), CleanStart: true, KeepAlive: 30,
		Username: user, UsernameFlag: user != "", Password: []byte(password), PasswordFlag: password != "",
		Properties: &paho.ConnectProperties{MaximumPacketSize: &size, ReceiveMaximum: &queue}}); err != nil {
		_ = conn.Close()
		return nil, false, err
	}
	defer func() { _ = c.Disconnect(&paho.Disconnect{}) }()
	defer done.Store(true) // before the disconnect, which waits for the callbacks
	if _, err := c.Subscribe(ctx, &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: filter}}}); err != nil {
		return nil, false, err
	}
	select {
	case <-time.After(mqttListen):
	case err := <-lost:
		return nil, false, err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	mu.Lock()
	defer mu.Unlock()
	topics = make([]Topic, 0, len(got))
	for name, s := range got {
		// After a /, a leading / or a colon in the topic stays part of it.
		topics = append(topics, Topic{Topic: name, Href: "/" + name, Type: agreed(s.types), ContentType: only(s.contentTypes)})
	}
	slices.SortFunc(topics, func(a, b Topic) int { return strings.Compare(a.Topic, b.Topic) })
	return topics, more, nil
}

// suggest gives the AID type of a payload and the content type the form
// needs to read it: the message's own, text/plain for a payload that is
// not JSON, else none, since DataLink reads JSON by default.
func suggest(contentType string, payload []byte) (typ, formContentType string) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	switch {
	case contentType == "":
		v, ok := decodeJSON(payload)
		if !ok {
			return "string", "text/plain"
		}
		return jsonType(v), ""
	case err != nil:
		return "", contentType
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		v, ok := decodeJSON(payload)
		if !ok {
			return "", contentType
		}
		return jsonType(v), contentType
	case mediaType == "text/plain":
		return "string", contentType
	}
	return "", contentType
}

// decodeJSON decodes a payload, keeping numbers as written.
func decodeJSON(payload []byte) (any, bool) {
	d := json.NewDecoder(bytes.NewReader(payload))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil || d.More() {
		return nil, false
	}
	return v, true
}

func jsonType(v any) string {
	switch x := v.(type) {
	case bool:
		return "boolean"
	case json.Number:
		// 21.0 is a number that happened to be whole: integer would refuse 21.5.
		if i, err := x.Int64(); err == nil && math.Abs(float64(i)) < 1<<53 {
			return "integer"
		}
		return "number"
	case string:
		return "string"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	return "" // null
}

// agreed is the type all payloads had, number where some were integers;
// none where they disagree or a payload suggested none.
func agreed(types map[string]bool) string {
	if len(types) == 2 && types["integer"] && types["number"] {
		return "number"
	}
	return only(types)
}

// only is the one key of the set, or "" if it has another number of keys.
func only(set map[string]bool) string {
	if len(set) != 1 {
		return ""
	}
	for k := range set {
		return k
	}
	return ""
}
