// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

func decodeCAN(d *aid.Property, data []byte) (any, error) {
	c := d.CAN
	if len(data) < c.Offset+c.Length {
		return nil, fmt.Errorf("CAN frame has %d bytes, need %d", len(data), c.Offset+c.Length)
	}
	var raw uint64
	for i, b := range data[c.Offset : c.Offset+c.Length] {
		raw |= uint64(b) << canBitOffset(c, i)
	}
	switch d.Type {
	case "string":
		if label, ok := c.Labels[raw]; ok {
			return label, nil
		}
		return nil, fmt.Errorf("unknown CAN enumeration code %d", raw)
	case "boolean":
		if raw > 1 {
			return nil, fmt.Errorf("invalid CAN boolean %d", raw)
		}
		return raw == 1, nil
	default:
		if raw > 1<<53-1 {
			return nil, fmt.Errorf("CAN value %d exceeds exact integer range", raw)
		}
		v := float64(raw) + c.Shift
		if math.Abs(v) > 1<<53-1 {
			return nil, fmt.Errorf("shifted CAN value exceeds exact range")
		}
		return convert(v, d.Type)
	}
}

func canBitOffset(c *aid.CAN, i int) int {
	if c.ByteOrder == "big" {
		i = c.Length - 1 - i
	}
	return i * 8
}

func (r *Request) prepareCAN(d *aid.Property, value any) error {
	c := d.CAN
	frame, err := hex.DecodeString(c.Template)
	if err != nil || len(frame) < c.Offset+c.Length {
		return fmt.Errorf("CAN template does not cover the signal")
	}
	var raw uint64
	switch x := value.(type) {
	case bool:
		if x {
			raw = 1
		}
	case string:
		var ok bool
		for code, label := range c.Labels {
			if x == label {
				raw, ok = code, true
				break
			}
		}
		if !ok {
			return fmt.Errorf("unknown CAN enumeration label %q", x)
		}
	case float64:
		// Subtracting a fractional offset can leave a rounding error.
		// Accept only integers that reconstruct the exact requested value.
		n := math.Round(x - c.Shift)
		if n < 0 || n > 1<<53-1 || n+c.Shift != x || math.Abs(x) > 1<<53-1 {
			return fmt.Errorf("cannot encode %v with CAN value offset %v", x, c.Shift)
		}
		raw = uint64(n)
	default:
		return fmt.Errorf("invalid CAN value")
	}
	if raw>>(8*c.Length) != 0 {
		return fmt.Errorf("CAN value does not fit %d bytes", c.Length)
	}
	for i := range c.Length {
		frame[c.Offset+i] = byte(raw >> canBitOffset(c, i))
	}
	r.pdu = frame
	r.Payload = strings.ToUpper(hex.EncodeToString(frame))
	r.ContentType = "application/octet-stream"
	return nil
}

type canReader struct {
	io.Closer
	read func() error
}

func (p *Pool) subscribeCAN(parent context.Context, d *aid.Property, deliver func(any, error)) (func(), error) {
	ctx, cancel := context.WithCancel(parent)
	open := func() (canReader, error) {
		if d.CAN.Gateway == "" {
			return localCAN(d, deliver)
		}
		return p.gatewayCAN(ctx, d, deliver)
	}
	f, err := open()
	if err != nil {
		cancel()
		return nil, err
	}
	go func() {
		for {
			socket := f
			stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
			err := f.read()
			stop()
			_ = f.Close()
			for {
				if ctx.Err() != nil {
					return
				}
				deliver(nil, err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
				f, err = open()
				if err == nil {
					break
				}
			}
		}
	}()
	return cancel, nil
}
