// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// The messages between DataLink and its workers. JSON would lose NaN, the
// infinities and strings that are not UTF-8, which devices deliver.

// The kinds of a reply. Only an execution deadline carries worker timings.
const (
	replyResults = iota
	replyError
	replyScriptError
	replyDeadline
)

func encodeRequest(source string, limits Limits, sources map[string]any) ([]byte, error) {
	b := appendString(nil, source)
	for _, n := range []int64{int64(limits.Timeout), int64(limits.CallStackSize), int64(limits.RegistryMaxSize)} {
		b = binary.AppendUvarint(b, uint64(n))
	}
	return appendValue(b, sources)
}

func decodeRequest(b []byte) (source string, limits Limits, sources map[string]any, err error) {
	d := decoder{b: b}
	source = d.string()
	limits = Limits{Timeout: time.Duration(d.uint()), CallStackSize: int(d.uint()), RegistryMaxSize: int(d.uint())}
	sources, _ = d.value().(map[string]any)
	return source, limits, sources, d.err
}

func encodeReply(results map[string]any, err error) []byte {
	var b []byte
	if err == nil {
		b, err = appendValue([]byte{replyResults}, results)
	}
	if err == nil && len(b) > maxReply {
		err = fmt.Errorf("aimc_main returned more than %d bytes", maxReply)
	}
	if err == nil {
		return b
	}
	kind := byte(replyError)
	if scriptErr, ok := errors.AsType[*ScriptError](err); ok {
		kind, err = replyScriptError, scriptErr.Err
	}
	text := err.Error()
	if len(text) > maxError {
		text = strings.ToValidUTF8(text[:maxError], "") + "…"
	}
	return appendString([]byte{kind}, text)
}

func encodeDeadline(elapsed, cpu time.Duration) []byte {
	b := binary.AppendUvarint([]byte{replyDeadline}, uint64(elapsed))
	return binary.AppendUvarint(b, uint64(cpu))
}

// A complete deadline reply can arrive just as the watchdog fires.
func decodeDeadline(b []byte) (elapsed, cpu string, ok bool) {
	const missing = "unavailable"
	if len(b) == 0 || b[0] != replyDeadline {
		return missing, missing, false
	}
	d := decoder{b: b[1:]}
	wall, used := time.Duration(d.uint()), time.Duration(d.uint())
	if d.err != nil || len(d.b) != 0 || wall < 0 {
		return missing, missing, false
	}
	if used < 0 {
		return wall.String(), missing, true
	}
	return wall.String(), used.String(), true
}

func decodeReply(b []byte, limits Limits, roundTrip time.Duration) (map[string]any, error) {
	if len(b) == 0 {
		return nil, errMessage
	}
	d := decoder{b: b[1:]}
	switch b[0] {
	case replyResults:
		results, _ := d.value().(map[string]any)
		return results, d.err
	case replyDeadline:
		elapsed, cpu, ok := decodeDeadline(b)
		if !ok {
			return nil, errMessage
		}
		return nil, fmt.Errorf("lua: execution deadline exceeded (lua.timeout %s, watchdog %s) "+
			"roundTrip=%s workerElapsed=%s workerCPU=%s workerTerminated=false",
			limits.Timeout, limits.watchdog(), roundTrip, elapsed, cpu)
	case replyScriptError:
		return nil, &ScriptError{errors.New(d.string())}
	}
	return nil, errors.New(d.string())
}

func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

func appendValue(b []byte, v any) ([]byte, error) {
	var err error
	switch v := v.(type) {
	case nil:
		return append(b, '0'), nil
	case bool:
		if v {
			return append(b, 't'), nil
		}
		return append(b, 'f'), nil
	case float64:
		return binary.BigEndian.AppendUint64(append(b, 'n'), math.Float64bits(v)), nil
	case string:
		return appendString(append(b, 's'), v), nil
	case []any:
		b = binary.AppendUvarint(append(b, 'l'), uint64(len(v)))
		for _, e := range v {
			if b, err = appendValue(b, e); err != nil {
				return nil, err
			}
		}
		return b, nil
	case map[string]any:
		b = binary.AppendUvarint(append(b, 'm'), uint64(len(v)))
		for k, e := range v {
			if b, err = appendValue(appendString(b, k), e); err != nil {
				return nil, err
			}
		}
		return b, nil
	}
	return nil, fmt.Errorf("value of type %T can not be passed to Lua", v)
}

var errMessage = errors.New("lua: broken message of a worker process")

// decoder reads values until one is broken, which err then tells.
type decoder struct {
	b   []byte
	err error
}

func (d *decoder) take(n uint64) []byte {
	if d.err != nil || n > uint64(len(d.b)) {
		d.b, d.err = nil, errMessage
		return nil
	}
	b := d.b[:n]
	d.b = d.b[n:]
	return b
}

func (d *decoder) uint() uint64 {
	n, size := binary.Uvarint(d.b)
	if size <= 0 {
		d.b, d.err = nil, errMessage
		return 0
	}
	d.b = d.b[size:]
	return n
}

func (d *decoder) string() string { return string(d.take(d.uint())) }

func (d *decoder) value() any {
	kind := d.take(1)
	if d.err != nil {
		return nil
	}
	switch kind[0] {
	case '0':
		return nil
	case 't', 'f':
		return kind[0] == 't'
	case 'n':
		if b := d.take(8); b != nil {
			return math.Float64frombits(binary.BigEndian.Uint64(b))
		}
	case 's':
		return d.string()
	case 'l':
		list := []any{}
		for n := d.uint(); n > 0 && d.err == nil; n-- {
			list = append(list, d.value())
		}
		return list
	case 'm':
		m := map[string]any{}
		for n := d.uint(); n > 0 && d.err == nil; n-- {
			k := d.string()
			m[k] = d.value()
		}
		return m
	}
	d.err = errMessage
	return nil
}
