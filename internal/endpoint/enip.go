// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/otfabric/go-ethernetip"
	"github.com/otfabric/go-ethernetip/cip"
	"github.com/otfabric/go-ethernetip/client"
	"github.com/otfabric/go-ethernetip/logix"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// Serialize operations per route. Never reconnect and replay an in-flight write.
type enipSession struct {
	lock chan struct{}
	c    *client.Client
	idle *time.Timer
}

func (s *enipSession) close() {
	if s.c != nil {
		_ = s.c.Close()
		s.c = nil
		connections.Add(context.Background(), -1, enipConnection)
	}
}

func (p *Pool) withENIP(ctx context.Context, station aid.ENIPStation, run func(context.Context, *client.Client) error) error {
	p.mu.Lock()
	s := p.enip[station]
	if s == nil {
		s = &enipSession{lock: make(chan struct{}, 1)}
		p.enip[station] = s
	}
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case s.lock <- struct{}{}:
	case <-ctx.Done():
		return notSent{ctx.Err()}
	}
	defer func() { <-s.lock }()
	if ctx.Err() != nil {
		return notSent{ctx.Err()}
	}
	if s.idle != nil {
		s.idle.Stop()
	}
	if s.c == nil {
		opts := []client.Option{client.WithDialer(p.guard), client.WithTimeout(5 * time.Second)}
		if station.Route != "" {
			route, err := cip.ParseRoute(station.Route)
			if err != nil {
				return notSent{err}
			}
			opts = append(opts, client.WithRoute(route))
		}
		c, err := client.Dial(ctx, station.Address, opts...)
		if err != nil {
			return notSent{err}
		}
		s.c = c
		connections.Add(context.Background(), 1, enipConnection)
	}
	err := run(ctx, s.c)
	var status *ethernetip.CIPError
	var reply answer
	if err != nil && !errors.As(err, &status) && !errors.As(err, &reply) {
		s.close()
		return err
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Minute, func() {
		s.lock <- struct{}{}
		if s.idle == timer {
			s.close()
		}
		<-s.lock
	})
	s.idle = timer
	return err
}

func (p *Pool) fetchENIP(ctx context.Context, d *aid.Property) (any, error) {
	e := d.ENIP
	return p.guarded(ctx, "enip:"+e.Address+"/"+e.Route, d.Href, func() (any, error) {
		var data []byte
		err := p.withENIP(ctx, e.ENIPStation, func(ctx context.Context, c *client.Client) error {
			if e.Tag == "" {
				var err error
				data, err = c.GetAttributeSingle(ctx, e.Class, e.Instance, e.Attribute)
				return err
			}
			v, err := logix.NewClient(c).Read(ctx, e.Tag, 1)
			if err != nil {
				return err
			}
			if v.Type != e.Type {
				return answer{fmt.Errorf("tag %s returned %s, expected %s", e.Tag, v.Type, e.Type)}
			}
			data = v.Data
			return nil
		})
		var status *ethernetip.CIPError
		if errors.As(err, &status) {
			return nil, answer{err}
		}
		return data, err
	})
}

func decodeENIP(e *aid.ENIP, data []byte) (any, error) {
	if len(data) != e.Type.Size() {
		return nil, fmt.Errorf("expected %d bytes for %s, got %d", e.Type.Size(), e.Type, len(data))
	}
	v := logix.Value{Type: e.Type, Count: 1, Data: data}
	switch {
	case e.Type == cip.TypeBOOL:
		return v.Bool(0)
	case e.Type.IsFloat():
		n, err := v.Float(0)
		if err != nil {
			return nil, err
		}
		return convert(n, "number")
	default:
		n, err := v.Int(0)
		if err != nil {
			return nil, err
		}
		return convert(float64(n), "integer")
	}
}

func (r *Request) prepareENIP(d *aid.Property, value any) error {
	e := d.ENIP
	var v logix.Value
	var err error
	switch x := value.(type) {
	case bool:
		var n int64
		if x {
			n = 1
		}
		v, err = logix.Ints(e.Type, n)
		if err == nil && e.Tag == "" && x {
			// Logix encodes true as 0xff. A CIP attribute uses 1.
			v.Data[0] = 1
		}
	case float64:
		if e.Type.IsFloat() {
			v, err = logix.Floats(e.Type, x)
		} else {
			if x != math.Trunc(x) || math.Abs(x) > 1<<53-1 {
				return fmt.Errorf("%v is not an exact integer for %s", x, e.Type)
			}
			v, err = logix.Ints(e.Type, int64(x))
		}
	default:
		return errors.New("expected a boolean or number for EtherNet/IP")
	}
	if err != nil {
		return err
	}
	// Recheck limits and enumerations after REAL rounding.
	actual, err := decodeENIP(e, v.Data)
	if err != nil {
		return err
	}
	if _, err = checkValue(d, actual); err != nil {
		return err
	}
	r.pdu, r.DataType, r.Payload = v.Data, e.Type.String(), lexical(actual)
	return nil
}

func (p *Pool) sendENIP(ctx context.Context, e *aid.ENIP, r *Request) Outcome {
	err := p.withENIP(ctx, e.ENIPStation, func(ctx context.Context, c *client.Client) error {
		if e.Tag == "" {
			return c.SetAttributeSingle(ctx, e.Class, e.Instance, e.Attribute, r.pdu)
		}
		return logix.NewClient(c).Write(ctx, e.Tag, logix.Value{Type: e.Type, Count: 1, Data: r.pdu})
	})
	return enipWriteOutcome(err)
}

func enipWriteOutcome(err error) Outcome {
	var status *ethernetip.CIPError
	switch {
	case err == nil:
		return Outcome{Result: Written, Reached: true}
	// An idle disconnect detected before the request wraps the old
	// connection loss in ErrNotConnected. No bytes of this write left.
	case NotSent(err), errors.Is(err, ethernetip.ErrNotConnected):
		return failed(err, false)
	case errors.As(err, &status):
		// A bridge can lose the response after forwarding a successful write.
		switch status.Status {
		case cip.StatusInvalidReply, cip.StatusRoutingResponseTooLarge, cip.StatusReplyDataTooLarge, cip.StatusPartialTransfer:
			return failed(err, true)
		case cip.StatusConnectionFailure:
			if code, ok := status.ExtendedStatus(); ok && status.Service == cip.ServiceUnconnectedSend {
				switch cip.ConnectionStatus(code) {
				case cip.ConnStatusUnconnectedTimedOut, cip.ConnStatusUnconnectedAckNoReply, cip.ConnStatusTimedOut:
					return failed(err, true)
				}
			}
		}
		return refused(status.Error(), err)
	default:
		return failed(err, true)
	}
}
