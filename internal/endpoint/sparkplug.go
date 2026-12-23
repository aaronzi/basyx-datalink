// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

// Subscribe to lifecycle notifications before DBIRTH, then to DDATA.
// This order also applies when the broker reconnects with a clean session.
func sparkplugOrder(topic string) int {
	if strings.HasPrefix(topic, "spBv1.0/") {
		_, rest, _ := strings.Cut(topic[len("spBv1.0/"):], "/")
		verb, _, _ := strings.Cut(rest, "/")
		switch verb {
		case "DBIRTH":
			return 1
		case "DDATA":
			return 2
		}
	}
	return 0
}

// Each subscription remembers only its own DBIRTH entry. Alias zero is valid.
type sparkplugState struct {
	mu       sync.Mutex
	alias    uint64
	aliased  bool
	datatype uint64
	offline  bool
	seen     bool
}

func (s *sparkplugState) reset(offline bool) {
	s.aliased, s.datatype, s.offline = false, 0, offline
}

func (s *sparkplugState) disconnect() {
	s.mu.Lock()
	s.reset(s.offline)
	s.mu.Unlock()
}

// A DBIRTH may have gone by while our clean MQTT session was down.
func (b *broker) resetSparkplug() {
	b.mu.Lock()
	var active []*handler
	for topic, handlers := range b.topics {
		b.blocked[topic] = nil
		for h := range handlers {
			if h.device.SparkplugMetric != "" && topic == h.device.Href {
				active = append(active, h)
			}
		}
	}
	b.mu.Unlock()
	for _, h := range active {
		h.sparkplug.disconnect()
		h.deliver.plain(nil, errors.New("lost Sparkplug B connection"))
	}
}

func (s *sparkplugState) receive(h *handler, topic string, body []byte, meta Metadata) {
	verb := strings.Split(topic, "/")[2]
	s.mu.Lock()
	value, err := s.read(verb, h.device.SparkplugMetric, body)
	s.mu.Unlock()
	if value != nil {
		value, err = convert(value, h.device.Type)
	}
	if err != nil || value != nil {
		h.deliver(value, meta, err)
	}
}

func (s *sparkplugState) read(verb, name string, body []byte) (any, error) {
	birth := verb == "DBIRTH"
	switch verb {
	case "NBIRTH":
		// A new one-off read can see NBIRTH immediately before DBIRTH.
		if !s.seen {
			s.reset(true)
			return nil, nil
		}
		fallthrough
	case "NDEATH", "DDEATH":
		s.reset(true)
		return nil, fmt.Errorf("received Sparkplug B %s, waiting for DBIRTH", verb)
	case "DBIRTH":
		s.reset(true)
	case "DDATA":
		if s.offline {
			return nil, nil
		}
	}
	if len(body) > maxPayload {
		return nil, fmt.Errorf("MQTT message larger than %d bytes", maxPayload)
	}
	// Payload.metrics is repeated field 2. Validate the whole envelope before
	// saving an alias or delivering a value.
	var selected sparkMetric
	found := false
	aliases := map[uint64]bool{}
	for len(body) > 0 {
		num, typ, n := protowire.ConsumeField(body)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		field := body[:n]
		body = body[n:]
		if num != 2 {
			continue
		}
		if typ != protowire.BytesType {
			return nil, errMetric
		}
		_, _, tag := protowire.ConsumeTag(field)
		raw, _ := protowire.ConsumeBytes(field[tag:])
		m, err := parseMetric(raw)
		if err != nil {
			return nil, err
		}
		if birth && m.aliased {
			if aliases[m.alias] {
				return nil, fmt.Errorf("duplicate DBIRTH alias %d", m.alias)
			}
			aliases[m.alias] = true
		}
		if m.name != name && !(m.name == "" && s.aliased && m.aliased && m.alias == s.alias) {
			continue
		}
		if m.historical {
			continue
		}
		if birth && found {
			return nil, errMetric
		}
		selected, found = m, true
	}
	if birth {
		if !found {
			return nil, fmt.Errorf("DBIRTH missing Sparkplug B metric %q", name)
		}
		s.alias, s.aliased, s.datatype, s.offline = selected.alias, selected.aliased, selected.datatype, false
	}
	if !found {
		return nil, nil
	}
	if selected.datatype == 0 {
		selected.datatype = s.datatype
	}
	s.seen = true
	return selected.scalar()
}

var errMetric = errors.New("invalid or unsupported Sparkplug B metric")

// Scalar subset of Eclipse Tahu's sparkplug_b.proto, Payload.Metric.
// ConsumeField skips metadata, properties and future fields without copying.
type sparkMetric struct {
	name                      string
	alias, datatype           uint64
	aliased, historical, null bool
	field                     protowire.Number
	bits                      uint64
	text                      []byte
}

func parseMetric(raw []byte) (sparkMetric, error) {
	var m sparkMetric
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeField(raw)
		if n < 0 {
			return m, protowire.ParseError(n)
		}
		_, _, tag := protowire.ConsumeTag(raw)
		v := raw[tag:n]
		raw = raw[n:]
		if num >= 10 && num <= 19 {
			m.field = num
		}
		switch num {
		case 1, 15:
			if typ != protowire.BytesType {
				return m, errMetric
			}
			b, _ := protowire.ConsumeBytes(v)
			if !utf8.Valid(b) {
				return m, errMetric
			}
			if num == 1 {
				m.name = string(b)
			} else {
				m.text = b
			}
		case 2, 4, 5, 7, 10, 11, 14:
			if typ != protowire.VarintType {
				return m, errMetric
			}
			x, _ := protowire.ConsumeVarint(v)
			switch num {
			case 2:
				m.alias, m.aliased = x, true
			case 4:
				m.datatype = x
			case 5:
				m.historical = x != 0
			case 7:
				m.null = x != 0
			default:
				m.bits = x
			}
		case 12:
			if typ != protowire.Fixed32Type {
				return m, errMetric
			}
			x, _ := protowire.ConsumeFixed32(v)
			m.bits = uint64(x)
		case 13:
			if typ != protowire.Fixed64Type {
				return m, errMetric
			}
			m.bits, _ = protowire.ConsumeFixed64(v)
		}
	}
	return m, nil
}

func (m sparkMetric) scalar() (any, error) {
	if m.null {
		return nil, errors.New("null Sparkplug B metric")
	}
	x := m.bits
	switch m.field {
	case 10: // int_value, including two's complement signed integers
		// Narrow signed values can also arrive sign-extended to 32 bits.
		// Reject other high bits instead of wrapping a counter to zero.
		if x > math.MaxUint32 {
			return nil, errMetric
		}
		switch m.datatype {
		case 1:
			if x <= math.MaxUint8 || int32(x) == int32(int8(x)) {
				return float64(int8(x)), nil
			}
		case 2:
			if x <= math.MaxUint16 || int32(x) == int32(int16(x)) {
				return float64(int16(x)), nil
			}
		case 3:
			return float64(int32(x)), nil
		case 5:
			if x <= math.MaxUint8 {
				return float64(x), nil
			}
		case 6:
			if x <= math.MaxUint16 {
				return float64(x), nil
			}
		case 7:
			return float64(x), nil
		}
	case 11:
		if m.datatype == 4 && math.Abs(float64(int64(x))) < 1<<53 {
			return float64(int64(x)), nil
		}
		if (m.datatype == 8 || m.datatype == 13) && x < 1<<53 {
			return float64(x), nil
		}
	case 12:
		if m.datatype == 9 {
			return float64(math.Float32frombits(uint32(x))), nil
		}
	case 13:
		if m.datatype == 10 {
			return math.Float64frombits(x), nil
		}
	case 14:
		if m.datatype == 11 {
			return x != 0, nil
		}
	case 15:
		if m.datatype == 12 || m.datatype == 14 || m.datatype == 15 {
			return string(m.text), nil
		}
	}
	return nil, errMetric
}

func sparkVarint(b []byte, field protowire.Number, x uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(b, field, protowire.VarintType), x)
}

// DCMD addresses the metric by name. A write-only mapping has no DBIRTH
// subscription and cannot assume an alias is still valid.
func sparkplugCommand(name, typ string, v any) ([]byte, string) {
	m := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), name)
	switch typ {
	case "boolean":
		var bit uint64
		if v.(bool) {
			bit = 1
		}
		return sparkVarint(sparkVarint(m, 4, 11), 14, bit), "Boolean"
	case "integer":
		return sparkVarint(sparkVarint(m, 4, 4), 11, uint64(int64(v.(float64)))), "Int64"
	case "number":
		m = protowire.AppendTag(sparkVarint(m, 4, 10), 13, protowire.Fixed64Type)
		return protowire.AppendFixed64(m, math.Float64bits(v.(float64))), "Double"
	default:
		m = protowire.AppendTag(sparkVarint(m, 4, 12), 15, protowire.BytesType)
		return protowire.AppendString(m, v.(string)), "String"
	}
}

func timestampCommand(metric []byte, now time.Time) []byte {
	b := sparkVarint(nil, 1, uint64(now.UnixMilli()))
	return protowire.AppendBytes(protowire.AppendTag(b, 2, protowire.BytesType), metric)
}
