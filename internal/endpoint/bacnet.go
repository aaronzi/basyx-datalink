// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/client"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// A connected socket pins both directions to the one peer the guard allowed.
type bacnetSocket struct {
	net.Conn
	peer bip.Endpoint
}

func (s *bacnetSocket) Local() bip.Endpoint {
	return bip.NewEndpoint(s.LocalAddr().(*net.UDPAddr).AddrPort())
}

func (s *bacnetSocket) Send(ctx context.Context, pkt bip.OutboundPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if pkt.Broadcast || pkt.Destination != s.peer {
		return errors.New("BACnet destination is not the configured peer")
	}
	_, err := s.Write(pkt.Data)
	return err
}

func (s *bacnetSocket) Recv(_ context.Context) (bip.InboundPacket, error) {
	// Closing the client closes the socket and unblocks Read.
	buf := make([]byte, 65535)
	n, err := s.Read(buf)
	if err != nil {
		return bip.InboundPacket{}, err
	}
	return bip.InboundPacket{Data: buf[:n], ImmediatePeer: s.peer, ReceivedAt: time.Now()}, nil
}

func (p *Pool) bacnetClient(ctx context.Context, b *aid.BACnet) (*client.Client, client.Target, error) {
	conn, err := p.guard.DialContext(ctx, "udp4", b.Host)
	if err != nil {
		return nil, client.Target{}, err
	}
	peer := bip.NewEndpoint(conn.RemoteAddr().(*net.UDPAddr).AddrPort())
	if !peer.Addr.Addr().IsGlobalUnicast() && !peer.Addr.Addr().IsLoopback() && !peer.Addr.Addr().IsLinkLocalUnicast() {
		_ = conn.Close()
		return nil, client.Target{}, errors.New("BACnet needs a unicast address")
	}
	c, err := client.New(client.WithTransport(&bacnetSocket{Conn: conn, peer: peer}), client.WithTransactionOptions(5*time.Second, 0, 0))
	if err != nil {
		_ = conn.Close()
		return nil, client.Target{}, err
	}
	return c, client.Target{Endpoint: peer}, nil
}

func (p *Pool) fetchBACnet(ctx context.Context, b *aid.BACnet) (any, error) {
	c, target, err := p.bacnetClient(ctx, b)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.ReadProperty(ctx, target, b.Object, b.Property)
}

func (p *Pool) subscribeBACnet(ctx context.Context, d *aid.Property, deliver func(any, error)) (func(), error) {
	b := d.BACnet
	c, target, err := p.bacnetClient(ctx, b)
	if err != nil {
		return nil, err
	}
	sub, err := c.SubscribeCOV(ctx, target, b.Object, client.COVOptions{IssueConfirmed: true})
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	go func() {
		for event := range sub.Events() {
			if event.Err != nil {
				deliver(nil, event.Err)
				continue
			}
			if event.Notification == nil {
				continue
			}
			for _, v := range event.Notification.Values {
				if v.Property.Equal(b.Property) {
					deliver(bacnetValue(d, v.Value))
				}
			}
		}
	}()
	return func() { _ = sub.Close(); _ = c.Close() }, nil
}

func bacnetValue(d *aid.Property, v bacnet.ApplicationValue) (any, error) {
	b := d.BACnet
	var kind string
	var value any
	switch v.Kind {
	case bacnet.ValueReal:
		kind, value = "Real", v.Real
	case bacnet.ValueDouble:
		kind, value = "Double", v.Double
	case bacnet.ValueUnsigned:
		kind, value = "Unsigned", v.Unsigned
	case bacnet.ValueSigned:
		kind, value = "Signed", v.Signed
	case bacnet.ValueBoolean:
		kind, value = "Boolean", v.Boolean
	case bacnet.ValueCharacterString:
		text, err := v.Character.Text()
		if err != nil {
			return nil, err
		}
		kind, value = "String", text
	case bacnet.ValueEnumerated:
		kind, value = "Enumerated", v.Enumerated
		if b.Values != nil {
			var ok bool
			value, ok = b.Values[v.Enumerated]
			if !ok {
				return nil, fmt.Errorf("BACnet value %d is missing from bacv_hasValueMap", v.Enumerated)
			}
		}
	default:
		return nil, fmt.Errorf("unsupported BACnet value kind %d", v.Kind)
	}
	if b.DataType != "" && b.DataType != kind {
		return nil, fmt.Errorf("expected BACnet %s, got %s", b.DataType, kind)
	}
	plain, err := plainValue(value)
	if err != nil {
		return nil, err
	}
	return convert(plain, d.Type)
}

func (r *Request) prepareBACnet(b *aid.BACnet, v any) error {
	var value bacnet.ApplicationValue
	f, _ := v.(float64)
	switch b.DataType {
	case "Real":
		if math.Abs(f) > math.MaxFloat32 {
			return fmt.Errorf("%v is outside BACnet Real", f)
		}
		value = bacnet.RealValue(float32(f))
	case "Double":
		value = bacnet.DoubleValue(f)
	case "Signed", "Unsigned", "Enumerated":
		if b.Values != nil {
			found := false
			for n, logical := range b.Values {
				if logical == v {
					f, found = float64(n), true
					break
				}
			}
			if !found {
				return fmt.Errorf("%v is missing from bacv_hasValueMap", v)
			}
		}
		if f != math.Trunc(f) {
			return fmt.Errorf("%v is not an integer", f)
		}
		if b.DataType == "Signed" {
			if f < math.MinInt32 || f > math.MaxInt32 {
				return fmt.Errorf("%v is outside BACnet Signed", f)
			}
			value = bacnet.SignedValue(int64(f))
		} else {
			if f < 0 || f > math.MaxUint32 {
				return fmt.Errorf("%v is outside BACnet %s", f, b.DataType)
			}
			if b.DataType == "Unsigned" {
				value = bacnet.UnsignedValue(uint64(f))
			} else {
				value = bacnet.EnumValue(uint32(f))
			}
		}
	case "Boolean":
		value = bacnet.BoolValue(v.(bool))
	case "String":
		value = bacnet.ApplicationValue{Kind: bacnet.ValueCharacterString, Character: bacnet.CharacterString{Value: v.(string)}}
	default:
		return fmt.Errorf("unsupported BACnet data type %q", b.DataType)
	}
	r.bacnet = &value
	r.Method, r.DataType, r.Payload = "WriteProperty", b.DataType, lexical(v)
	if value.Kind == bacnet.ValueReal {
		r.Payload = strconv.FormatFloat(float64(value.Real), 'f', -1, 32)
	} else if b.Values != nil {
		r.Payload = lexical(f)
	}
	return nil
}

func (p *Pool) sendBACnet(ctx context.Context, b *aid.BACnet, r *Request) Outcome {
	c, target, err := p.bacnetClient(ctx, b)
	if err != nil {
		return Outcome{Result: Failed, Err: err}
	}
	defer c.Close()
	err = c.WriteProperty(ctx, target, b.Object, b.Property, *r.bacnet, nil)
	if err == nil {
		return Outcome{Result: Written, Reached: true}
	}
	var response *bacnet.ErrorResponse
	var reject *bacnet.RejectError
	if errors.As(err, &response) || errors.As(err, &reject) || errors.Is(err, bacnet.ErrAPDUTooLarge) {
		return Outcome{Result: Refused, Err: err, Answer: err.Error()}
	}
	return Outcome{Result: Failed, Reached: true, Err: err}
}
