// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// iolinkAnswer is process data or a parameter value of the master's REST
// API with format=byteArray: {"value":[…]} for a parameter, and
// {"iolink":{"valid":…,"value":[…]}} for process data, which may come under
// getData. encoding/json matches keys without case, so this also reads
// ioLink, the key of version 1.0.0 of the API's schema.
type iolinkAnswer struct {
	Value   *byteArray    `json:"value"`
	IOLink  *iolinkPD     `json:"iolink"`
	GetData *iolinkAnswer `json:"getData"`
}

type iolinkPD struct {
	Valid *bool      `json:"valid"`
	Value *byteArray `json:"value"`
}

// byteArray is a JSON array of byte values, not base64 as encoding/json
// reads a []byte.
type byteArray []byte

func (b *byteArray) UnmarshalJSON(data []byte) error {
	var values []int // not []uint8, which takes base64 too
	if err := json.Unmarshal(data, &values); err != nil {
		return errors.New("value is not an array of bytes")
	}
	*b = make(byteArray, len(values))
	for i, v := range values {
		if v < 0 || v > 255 {
			return errors.New("value is not an array of bytes")
		}
		(*b)[i] = byte(v)
	}
	return nil
}

// iolinkPayload takes the bytes out of the master's answer.
func iolinkPayload(l *aid.IOLink, body []byte) ([]byte, error) {
	var a iolinkAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		return nil, fmt.Errorf("answer is not JSON of the IO-Link master: %w", err)
	}
	if l.Parameter {
		if a.Value == nil {
			return nil, errors.New("answer has no value")
		}
		return *a.Value, nil
	}
	if a.GetData != nil {
		a = *a.GetData
	}
	switch {
	case a.IOLink == nil || a.IOLink.Value == nil:
		return nil, errors.New("answer has no process data")
	case a.IOLink.Valid != nil && !*a.IOLink.Valid:
		return nil, errors.New("the device marks its process data as not valid")
	}
	return *a.IOLink.Value, nil
}

// decodeIOLink gives the datapoint's value in the master's answer.
func decodeIOLink(d *aid.Property, body []byte) (any, error) {
	payload, err := iolinkPayload(d.IOLink, body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.Href, err)
	}
	v, err := decodeIOLinkField(d.IOLink.IOLinkField, payload)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.Href, err)
	}
	return convert(v, d.Type)
}

// decodeIOLinkField cuts the field out of the payload and decodes it.
func decodeIOLinkField(f aid.IOLinkField, payload []byte) (any, error) {
	end := len(payload)
	switch {
	case f.ByteLength != 0:
		end = f.ByteOffset + f.ByteLength
	case f.Size != 0:
		end = f.ByteOffset + f.Size
	}
	if f.ByteOffset > len(payload) || end > len(payload) || end <= f.ByteOffset && f.Kind != "string" {
		return nil, fmt.Errorf("the payload of %d bytes has no bytes %d to %d", len(payload), f.ByteOffset, end-1)
	}
	b := payload[f.ByteOffset:end]

	var n uint64 // the field as an unsigned number, for all but float32 and string
	bits := 8 * len(b)
	switch {
	case f.Kind == "float32" || f.Kind == "string":
	case f.BitLength != 0:
		if f.BitOffset+f.BitLength > 8*len(b) {
			return nil, fmt.Errorf("bits %d to %d are not in %d bytes", f.BitOffset, f.BitOffset+f.BitLength-1, len(b))
		}
		// Bit i, counted from the least significant bit of the last byte.
		for i := f.BitOffset + f.BitLength - 1; i >= f.BitOffset; i-- {
			n = n<<1 | uint64(b[len(b)-1-i/8]>>(i%8)&1)
		}
		bits = f.BitLength
	case len(b) > 8:
		return nil, fmt.Errorf("%d bytes are too many for a number", len(b))
	default:
		for _, c := range b {
			n = n<<8 | uint64(c)
		}
	}

	var v any
	switch f.Kind {
	case "boolean":
		return n != 0, nil
	case "float32":
		// The shortest decimal of the float32, as for Modbus.
		v, _ = strconv.ParseFloat(strconv.FormatFloat(float64(math.Float32frombits(binary.BigEndian.Uint32(b))), 'g', -1, 32), 64)
		return v, nil
	case "string":
		s := strings.TrimRight(string(b), "\x00")
		if !utf8.ValidString(s) {
			return nil, errors.New("the string is not UTF-8")
		}
		return s, nil
	case "int":
		if bits < 64 && n&(1<<(bits-1)) != 0 {
			n |= ^uint64(0) << bits // sign-extend
		}
		if i := int64(n); i < -(1<<53-1) || i > 1<<53-1 {
			return nil, fmt.Errorf("%d is outside the integers DataLink reads exactly", i)
		}
		v = float64(int64(n))
	default: // uint
		if n > 1<<53-1 {
			return nil, fmt.Errorf("%d is outside the integers DataLink reads exactly", n)
		}
		v = float64(n)
	}
	if f.Enum != nil {
		text, ok := f.Enum[int64(v.(float64))]
		if !ok {
			return nil, fmt.Errorf("%v is not one of iolv_enumeratedValues", v)
		}
		return text, nil
	}
	return v, nil
}

// encodeIOLink gives the body that writes the value: the field's bytes as
// process data or a parameter value.
func encodeIOLink(l *aid.IOLink, v any) ([]byte, error) {
	b, err := encodeIOLinkField(l.IOLinkField, v)
	if err != nil {
		return nil, err
	}
	values := make([]int, len(b)) // a JSON array of numbers, not base64
	for i, c := range b {
		values[i] = int(c)
	}
	if l.Parameter {
		return json.Marshal(map[string]any{"value": values})
	}
	return json.Marshal(map[string]any{"iolink": map[string]any{"valid": true, "value": values}})
}

// encodeIOLinkField encodes a value of a form without offsets or bits.
func encodeIOLinkField(f aid.IOLinkField, v any) ([]byte, error) {
	size := f.ByteLength
	if size == 0 {
		size = f.Size
	}
	if f.Enum != nil {
		text, ok := v.(string)
		found := false
		for n, t := range f.Enum {
			if ok && t == text {
				v, found = float64(n), true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%s is not one of iolv_enumeratedValues", describe(v))
		}
	}
	switch f.Kind {
	case "string":
		s, ok := v.(string)
		if !ok || size != 0 && len(s) > size {
			return nil, fmt.Errorf("%s does not fit %d bytes", describe(v), size)
		}
		b := []byte(s)
		if size != 0 {
			b = append(b, make([]byte, size-len(s))...)
		}
		return b, nil
	case "float32":
		x, ok := v.(float64)
		if !ok || math.Abs(x) > math.MaxFloat32 {
			return nil, fmt.Errorf("%s does not fit a float32", describe(v))
		}
		return binary.BigEndian.AppendUint32(nil, math.Float32bits(float32(x))), nil
	}

	if size == 0 {
		size = 1 // a boolean or number of a payload of unknown length
	}
	bits := 8 * size
	var n uint64
	switch x := v.(type) {
	case bool:
		if f.Kind != "boolean" {
			return nil, fmt.Errorf("%v is not a number", x)
		}
		if x {
			n = 1<<bits - 1 // all bits set, as IO-Link's BooleanT in an octet
		}
	case float64:
		lo, hi := 0.0, math.Ldexp(1, bits)-1
		if f.Kind == "int" {
			lo, hi = -math.Ldexp(1, bits-1), math.Ldexp(1, bits-1)-1
		}
		if f.Kind == "boolean" || x != math.Trunc(x) || x < lo || x > hi || math.Abs(x) > 1<<53-1 {
			return nil, fmt.Errorf("%s does not fit iolv_type %s of %d bits", describe(v), f.Kind, bits)
		}
		n = uint64(int64(x))
		if bits < 64 {
			n &= 1<<bits - 1
		}
	default:
		return nil, fmt.Errorf("%s is not a %s", describe(v), f.Kind)
	}
	b := make([]byte, size)
	for i := size - 1; i >= 0; i-- {
		b[i], n = byte(n), n>>8
	}
	return b, nil
}
