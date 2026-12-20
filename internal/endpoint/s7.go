// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/otfabric/go-s7comm/client"
	"github.com/otfabric/go-s7comm/model"
	"github.com/otfabric/go-s7comm/wire"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

var errS7Size = errors.New("S7 value exceeds the negotiated request size")

// The library also returns S7Error for malformed replies without a PLC code.
func s7Refused(err error) bool {
	var e *wire.S7Error
	return errors.As(err, &e) && (e.Class != 0 || e.Code != 0)
}

// One outstanding operation per station, including connection setup.
type s7Session struct {
	lock chan struct{}
	c    *client.Client
	idle *time.Timer
}

func (s *s7Session) close() {
	if s.c != nil {
		_ = s.c.Close()
		s.c = nil
		connections.Add(context.Background(), -1, s7Connection)
	}
}

func (p *Pool) withS7(ctx context.Context, station aid.S7Station, run func(context.Context, *client.Client) error) error {
	p.mu.Lock()
	s := p.s7[station]
	if s == nil {
		s = &s7Session{lock: make(chan struct{}, 1)}
		p.s7[station] = s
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
		c := client.New(station.Host, client.WithPort(station.Port), client.WithRackSlot(station.Rack, station.Slot), client.WithDialer(p.guard.DialContext))
		if err := c.Connect(ctx); err != nil {
			_ = c.Close()
			return notSent{err}
		}
		s.c = c
		connections.Add(context.Background(), 1, s7Connection)
	}
	err := run(ctx, s.c)
	if err != nil && !s7Refused(err) && !errors.Is(err, errS7Size) {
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

func bitAddress(s *aid.S7) model.BitAddress {
	a := s.Address
	return model.BitAddress{Area: a.Area, DBNumber: a.DBNumber, ByteOffset: a.Start, BitOffset: s.Bit}
}

func (p *Pool) fetchS7(ctx context.Context, d *aid.Property) (any, error) {
	s := d.S7
	key := fmt.Sprintf("s7:%v", s.S7Station)
	return p.guarded(ctx, key, d.Href, func() (any, error) {
		data, err := p.readS7(ctx, s)
		if errors.Is(err, errS7Size) || (!NotSent(err) && s7Refused(err)) {
			return nil, answer{err}
		}
		return data, err
	})
}

func (p *Pool) readS7(ctx context.Context, s *aid.S7) ([]byte, error) {
	var data []byte
	err := p.withS7(ctx, s.S7Station, func(ctx context.Context, c *client.Client) error {
		if s.Type == "BOOL" {
			bit, err := c.ReadBit(ctx, bitAddress(s))
			data = []byte{0}
			if bit {
				data[0] = 1
			}
			return err
		}
		// One scalar must come from a single response, even for long strings.
		if s.Address.Size > c.PDUSize()-wire.ReadVarRequestOverhead {
			return errS7Size
		}
		res, err := c.ReadArea(ctx, s.Address)
		if err != nil {
			return err
		}
		// Item refusals have a return code but no wrapped cause in ReadResult.Err.
		if res.Status == client.ReadStatusRejected && res.ReturnCode != 0 {
			return wire.ReturnCodeError(res.ReturnCode)
		}
		if err = res.Err(); err != nil {
			return err
		}
		data = res.Data
		return nil
	})
	return data, err
}

func (p *Pool) sendS7(ctx context.Context, s *aid.S7, r *Request) Outcome {
	err := p.withS7(ctx, s.S7Station, func(ctx context.Context, c *client.Client) error {
		if s.Type == "BOOL" {
			return c.WriteBit(ctx, bitAddress(s), r.pdu[0] != 0)
		}
		// WriteArea splits large values. Never leave a partial STRING on the PLC.
		if len(r.pdu) > (c.PDUSize()-wire.WriteVarRequestOverhead)&^1 {
			return errS7Size
		}
		return c.WriteArea(ctx, s.Address, r.pdu)
	})
	return s7Outcome(err)
}

func s7Outcome(err error) Outcome {
	switch {
	case err == nil:
		return Outcome{Result: Written, Reached: true}
	case NotSent(err):
		return failed(err, false)
	case errors.Is(err, errS7Size):
		return Outcome{Result: Refused, Err: err}
	case s7Refused(err):
		return refused(err.Error(), err)
	default:
		return failed(err, true)
	}
}

func asciiS7(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] > 127 {
			return false
		}
	}
	return true
}

func decodeS7(s *aid.S7, b []byte) (any, error) {
	if len(b) != s.Address.Size {
		return nil, fmt.Errorf("wrong S7 value size %d", len(b))
	}
	be := binary.BigEndian
	switch s.Type {
	case "BOOL":
		return b[0] != 0, nil
	case "SINT":
		return float64(int8(b[0])), nil
	case "BYTE", "USINT":
		return float64(b[0]), nil
	case "INT":
		return float64(int16(be.Uint16(b))), nil
	case "WORD", "UINT":
		return float64(be.Uint16(b)), nil
	case "DINT":
		return float64(int32(be.Uint32(b))), nil
	case "DWORD", "UDINT":
		return float64(be.Uint32(b)), nil
	case "REAL":
		return convert(float64(math.Float32frombits(be.Uint32(b))), "number")
	case "LREAL":
		return convert(math.Float64frombits(be.Uint64(b)), "number")
	case "STRING":
		if int(b[0]) != len(b)-2 || b[1] > b[0] {
			return nil, errors.New("invalid S7 STRING length or capacity")
		}
		text := string(b[2 : 2+int(b[1])])
		if !asciiS7(text) {
			return nil, errors.New("S7 STRING must be ASCII")
		}
		return text, nil
	}
	return nil, fmt.Errorf("unsupported s7_type %s", s.Type)
}

func (r *Request) prepareS7(d *aid.Property, v any) error {
	s := d.S7
	b := make([]byte, s.Address.Size)
	be := binary.BigEndian
	switch x := v.(type) {
	case bool:
		if x {
			b[0] = 1
		}
	case string:
		if len(x) > len(b)-2 || !asciiS7(x) {
			return fmt.Errorf("S7 STRING takes at most %d ASCII characters", len(b)-2)
		}
		b[0], b[1] = byte(len(b)-2), byte(len(x))
		copy(b[2:], x)
	case float64:
		switch s.Type {
		case "REAL":
			if math.Abs(x) > math.MaxFloat32 {
				return errors.New("S7 REAL out of range")
			}
			x = float64(float32(x))
			if _, err := checkValue(d, x); err != nil {
				return err
			}
			be.PutUint32(b, math.Float32bits(float32(x)))
			v = x
		case "LREAL":
			be.PutUint64(b, math.Float64bits(x))
		default:
			// Round trip the exact integer width and signedness before sending.
			if x != math.Trunc(x) || x < math.MinInt32 || x > math.MaxUint32 {
				return fmt.Errorf("%v does not fit %s", x, s.Type)
			}
			full := be.AppendUint32(nil, uint32(int64(x)))
			copy(b, full[4-len(b):])
			if decoded, err := decodeS7(s, b); err != nil || decoded != x {
				return fmt.Errorf("%v does not fit %s", x, s.Type)
			}
		}
	}
	r.pdu, r.DataType, r.Payload = b, s.Type, lexical(v)
	return nil
}
