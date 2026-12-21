// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/eclipse/paho.golang/paho"
	"github.com/gopcua/opcua/ua"
	"github.com/gosnmp/gosnmp"
	"github.com/otfabric/go-bacnet"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// The results of a write.
const (
	Written = "written" // the device took the value
	Sent    = "sent"    // sent without an acknowledgement: CAN or MQTT with QoS 0
	Refused = "refused" // the device answered that it does not take the value
	Failed  = "failed"  // no clear answer
)

// publishIdle is how long an MQTT connection for writes stays open without
// a write.
const publishIdle = time.Minute

// Request is what writing a value to a device sends. Its exported fields,
// which have no credentials, are for the status, dry runs and the log.
type Request struct {
	Binding     string   `json:"binding"`
	Target      string   `json:"target"` // the URL, Modbus target, OPC UA endpoint, MQTT broker or SNMP agent and OID
	Method      string   `json:"method,omitempty"`
	ContentType string   `json:"contentType,omitempty"`
	Function    byte     `json:"function,omitempty"` // Modbus
	Registers   []uint16 `json:"registers,omitempty"`
	Coils       []bool   `json:"coils,omitempty"`
	Node        string   `json:"node,omitempty"`     // OPC UA
	DataType    string   `json:"dataType,omitempty"` // OPC UA, or the SNMP type
	Topic       string   `json:"topic,omitempty"`    // MQTT
	QoS         byte     `json:"qos,omitempty"`
	Retain      bool     `json:"retain,omitempty"`
	// Payload is the HTTP body or MQTT payload, or the value of an OPC UA
	// write or SNMP SET.
	Payload string `json:"payload,omitempty"`

	body    []byte
	pdu     []byte      // Modbus PDU, EtherNet/IP or S7 value
	variant *ua.Variant // OPC UA
	bacnet  *bacnet.ApplicationValue
	snmp    *gosnmp.SnmpPDU // SNMP
}

// Outcome is the result of a write.
type Outcome struct {
	Result string
	Answer string // the device's answer to a refused write, cut to 1 KiB
	Err    error  // why the write failed or was refused
	// Reached tells whether the request may have reached the device. A
	// failure before it, such as a refused connection, did not.
	Reached bool
}

// Prepare checks the value against the property definition and gives the
// request that writes it, without sending it. For OPC UA it reads the
// node's data type, for SNMP the object's type, once per pool.
func (p *Pool) Prepare(ctx context.Context, d *aid.Property, value any) (*Request, error) {
	v, err := checkValue(d, value)
	if err != nil {
		return nil, err
	}
	r := TargetOf(d)
	switch {
	case d.Modbus != nil:
		err = r.modbus(d.Modbus, v)
	case d.S7 != nil:
		err = r.prepareS7(d, v)
	case d.CAN != nil:
		err = r.prepareCAN(d, v)
	case d.ENIP != nil:
		err = r.prepareENIP(d, v)
	case d.OPCUA != nil:
		err = p.opcuaRequest(ctx, d, r, v)
	case d.BACnet != nil:
		err = r.prepareBACnet(d.BACnet, v)
		if err == nil && r.bacnet.Kind == bacnet.ValueReal {
			// Rounding to the wire type can move a setpoint outside min_max or enum.
			_, err = checkValue(d, r.Payload)
		}
	case d.SNMP != nil:
		err = p.prepareSNMP(ctx, d, r, v)
	case d.IOLink != nil:
		r.Method, r.ContentType = d.Method, "application/json"
		r.body, err = encodeIOLink(d.IOLink, v)
	case d.SparkplugMetric != "":
		if text, ok := v.(string); !utf8.ValidString(d.SparkplugMetric) || (ok && !utf8.ValidString(text)) {
			return nil, errors.New("invalid UTF-8 in Sparkplug B command")
		}
		r.ContentType = d.ContentType
		r.body, r.DataType = sparkplugCommand(d.SparkplugMetric, d.Type, v)
		r.Payload = d.SparkplugMetric + " = " + lexical(v)
	case d.Binding == aid.BindingMQTT:
		r.QoS, r.Retain = d.QoS, d.Retain
		r.ContentType, r.body, err = payload(d.ContentType, v)
	default:
		r.Method = d.Method
		r.ContentType, r.body, err = payload(d.ContentType, v)
	}
	if err != nil {
		return nil, err
	}
	if r.body != nil && d.SparkplugMetric == "" {
		r.Payload = string(r.body)
	}
	return r, nil
}

// TargetOf gives the request's target without a value: the binding, and
// the URL, Modbus target, OPC UA endpoint and node, or MQTT broker and
// topic.
func TargetOf(d *aid.Property) *Request {
	r := &Request{Binding: d.Binding, Target: redact(d.Href)}
	switch {
	case d.CAN != nil:
		r.Target = d.CAN.FrameKey()
	case d.OPCUA != nil:
		r.Target, r.Node = d.OPCUA.Endpoint, d.OPCUA.NodeID
	case d.Binding == aid.BindingMQTT:
		r.Target, r.Topic = redact(d.Base), d.Href
	}
	return r
}

// NotSent tells whether an error of Prepare means that the device could
// not be reached, rather than that the value can not be written.
func NotSent(err error) bool {
	var n notSent
	return errors.As(err, &n)
}

// Send sends a prepared request. It does not retry.
func (p *Pool) Send(ctx context.Context, d *aid.Property, r *Request) Outcome {
	switch {
	case d.Modbus != nil:
		return p.sendModbus(ctx, d, r)
	case d.S7 != nil:
		return p.sendS7(ctx, d.S7, r)
	case d.CAN != nil:
		if d.CAN.Gateway != "" {
			return p.sendGatewayCAN(ctx, d.CAN, r.pdu)
		}
		return sendCAN(ctx, d.CAN, r.pdu)
	case d.ENIP != nil:
		return p.sendENIP(ctx, d.ENIP, r)
	case d.OPCUA != nil:
		return p.sendOPCUA(ctx, d, r)
	case d.BACnet != nil:
		return p.sendBACnet(ctx, d.BACnet, r)
	case d.SNMP != nil:
		return p.sendSNMP(ctx, d, r)
	case d.Binding == aid.BindingMQTT:
		return p.publish(ctx, d, r)
	default:
		return p.sendHTTP(ctx, d, r)
	}
}

func failed(err error, reached bool) Outcome {
	return Outcome{Result: Failed, Err: err, Reached: reached}
}

func refused(answer string, err error) Outcome {
	if len(answer) > 1<<10 {
		answer = answer[:1<<10]
	}
	return Outcome{Result: Refused, Answer: answer, Err: err, Reached: true}
}

// redact drops the user info of a URL.
func redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}

// checkValue converts the value to the property's type and checks const,
// min_max and enum, so that a value out of range is refused before
// anything is sent.
func checkValue(d *aid.Property, value any) (any, error) {
	v, err := convert(value, d.Type)
	if err != nil {
		return nil, err
	}
	f, number := v.(float64)
	if number {
		if d.Min != "" {
			if m, err := strconv.ParseFloat(d.Min, 64); err == nil && f < m {
				return nil, fmt.Errorf("%v is below the minimum %s", f, d.Min)
			}
		}
		if d.Max != "" {
			if m, err := strconv.ParseFloat(d.Max, 64); err == nil && f > m {
				return nil, fmt.Errorf("%v is above the maximum %s", f, d.Max)
			}
		}
	}
	if len(d.Enum) > 0 && !slices.ContainsFunc(d.Enum, func(e string) bool {
		c, err := convert(e, d.Type)
		return err == nil && c == v
	}) {
		return nil, fmt.Errorf("%s is not one of the values of enum", describe(v))
	}
	return v, nil
}

// lexical gives the value's lexical form: 1000000 rather than 1e+06.
func lexical(v any) string {
	switch x := v.(type) {
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e21 {
			return strconv.FormatFloat(x, 'f', -1, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case string:
		return x
	}
	return fmt.Sprint(v)
}

// payload encodes the value as JSON or text/plain, by the content type of
// the form or endpoint, JSON if there is none.
func payload(contentType string, v any) (string, []byte, error) {
	if contentType == "" {
		contentType = "application/json"
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	switch {
	case err != nil:
		return "", nil, fmt.Errorf("content type %q: %w", contentType, err)
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		b, err := json.Marshal(v)
		return contentType, b, err
	case mediaType == "text/plain":
		return contentType, []byte(lexical(v)), nil
	}
	return "", nil, fmt.Errorf("content type %s is not supported yet", mediaType)
}

func (p *Pool) sendHTTP(ctx context.Context, d *aid.Property, r *Request) Outcome {
	var wrote atomic.Bool
	tctx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { wrote.Store(true) }})
	req, err := http.NewRequestWithContext(tctx, d.Method, d.Href, bytes.NewReader(r.body))
	if err != nil {
		return failed(err, false)
	}
	req.Header.Set("Content-Type", r.ContentType)
	user, password, basic, err := p.credential(d, d.Href)
	if err != nil {
		return failed(err, false)
	}
	if basic {
		req.SetBasicAuth(user, password)
	}
	got, err := p.guarded(ctx, "http "+req.URL.Scheme+"://"+req.URL.Host, d.Method+" "+r.Target, func() (any, error) {
		resp, err := p.http.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return httpResponse{resp, body}, nil
	})
	if err != nil {
		return failed(err, wrote.Load())
	}
	resp, body := got.(httpResponse).resp, got.(httpResponse).body
	answer := resp.Status
	if len(body) > 0 {
		answer += ": " + string(body)
	}
	switch code := resp.StatusCode; {
	case code >= 200 && code <= 299:
		return Outcome{Result: Written, Reached: true}
	case code == 408 || code == 429 || code >= 500:
		// 408 and 429 say the device did not take the request, so even a
		// POST may be sent again.
		return Outcome{Result: Failed, Answer: answer, Err: fmt.Errorf("%s %s: %s", d.Method, r.Target, resp.Status), Reached: code >= 500}
	default: // also redirects, which are not followed
		return refused(answer, fmt.Errorf("%s %s: %s", d.Method, r.Target, resp.Status))
	}
}

// modbus encodes the value into the request of the write function.
func (r *Request) modbus(m *aid.Modbus, v any) error {
	r.Function = m.Function
	pdu := binary.BigEndian.AppendUint16([]byte{m.Function}, m.Address)
	if m.Bits() {
		on, ok := v.(bool)
		if !ok {
			return fmt.Errorf("a coil takes a boolean, not %s", describe(v))
		}
		r.Coils = []bool{on}
		if m.Function == aid.WriteSingleCoil {
			word := uint16(0)
			if on {
				word = 0xFF00
			}
			r.pdu = binary.BigEndian.AppendUint16(pdu, word)
			return nil
		}
		bit := byte(0)
		if on {
			bit = 1
		}
		r.pdu = append(binary.BigEndian.AppendUint16(pdu, 1), 1, bit)
		return nil
	}
	registers, err := encodeModbus(m, v)
	if err != nil {
		return err
	}
	r.Registers = registers
	if m.Function == aid.WriteSingleRegister {
		r.pdu = binary.BigEndian.AppendUint16(pdu, registers[0])
		return nil
	}
	pdu = append(binary.BigEndian.AppendUint16(pdu, uint16(len(registers))), byte(2*len(registers)))
	for _, reg := range registers {
		pdu = binary.BigEndian.AppendUint16(pdu, reg)
	}
	r.pdu = pdu
	return nil
}

// encodeModbus turns a value into registers by modv_type and the byte and
// word order, the inverse of decodeModbus.
func encodeModbus(m *aid.Modbus, v any) ([]uint16, error) {
	size := 2 * int(m.Quantity)
	typ := m.Type
	switch {
	case typ == "integer" && size == 2:
		typ = "short"
	case typ == "integer" && size == 4:
		typ = "int"
	case typ == "integer":
		typ = "long"
	case typ == "decimal" && size == 4:
		typ = "float"
	case typ == "decimal":
		typ = "double"
	}
	integral := func(lo, hi float64) (float64, error) {
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) || f < lo || f > hi {
			return 0, fmt.Errorf("%s does not fit modv_type %s", describe(v), m.Type)
		}
		return f, nil
	}
	be := binary.BigEndian
	b := make([]byte, 0, size)
	switch typ {
	case "":
		f, err := integral(0, math.MaxUint16)
		if err != nil {
			return nil, err
		}
		b = be.AppendUint16(b, uint16(f))
	case "boolean":
		on, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("%s is not a boolean", describe(v))
		}
		w := uint16(0)
		if on {
			w = 1
		}
		b = be.AppendUint16(b, w)
	case "short", "unsignedShort", "int", "unsignedInt", "long", "unsignedLong":
		limits := map[string][2]float64{
			"short": {math.MinInt16, math.MaxInt16}, "unsignedShort": {0, math.MaxUint16},
			"int": {math.MinInt32, math.MaxInt32}, "unsignedInt": {0, math.MaxUint32},
			"long": {-(1<<53 - 1), 1<<53 - 1}, "unsignedLong": {0, 1<<53 - 1},
		}[typ]
		f, err := integral(limits[0], limits[1])
		if err != nil {
			return nil, err
		}
		switch typ {
		case "short", "unsignedShort":
			b = be.AppendUint16(b, uint16(int64(f)))
		case "int", "unsignedInt":
			b = be.AppendUint32(b, uint32(int64(f)))
		default:
			b = be.AppendUint64(b, uint64(int64(f)))
		}
	case "float", "double":
		f, ok := v.(float64)
		if !ok || typ == "float" && math.Abs(f) > math.MaxFloat32 {
			return nil, fmt.Errorf("%s does not fit modv_type %s", describe(v), m.Type)
		}
		if typ == "float" {
			b = be.AppendUint32(b, math.Float32bits(float32(f)))
		} else {
			b = be.AppendUint64(b, math.Float64bits(f))
		}
	case "string":
		s, ok := v.(string)
		if !ok || len(s) > size {
			return nil, fmt.Errorf("%s does not fit %d registers", describe(v), m.Quantity)
		}
		b = append(b, s...)
		b = append(b, make([]byte, size-len(s))...)
	default:
		return nil, fmt.Errorf("modv_type %s is not supported", m.Type)
	}
	words := make([][]byte, len(b)/2)
	for i := range words {
		words[i] = b[2*i : 2*i+2]
	}
	if m.SwapWords && typ != "string" && typ != "" {
		slices.Reverse(words)
	}
	registers := make([]uint16, len(words))
	for i, w := range words {
		if m.SwapBytes {
			w = []byte{w[1], w[0]}
		}
		registers[i] = be.Uint16(w)
	}
	return registers, nil
}

func (p *Pool) sendModbus(ctx context.Context, d *aid.Property, r *Request) Outcome {
	m := d.Modbus
	c := p.modbusConn(m)
	_, err := c.do(ctx, p.guard, m, func(conn net.Conn, id uint16) ([]byte, error) {
		pdu, err := transact(conn, id, m, r.pdu)
		if err != nil {
			return nil, err
		}
		// 05 and 06 echo the request, 15 and 16 its address and quantity.
		n := len(r.pdu)
		if m.Function == aid.WriteMultipleCoils || m.Function == aid.WriteMultipleRegisters {
			n = 5
		}
		if len(pdu) != 5 || !bytes.Equal(pdu, r.pdu[:n]) {
			return nil, fmt.Errorf("response % x does not echo the request", pdu)
		}
		return nil, nil
	})
	var exception ModbusException
	var n notSent
	switch {
	case err == nil:
		return Outcome{Result: Written, Reached: true}
	case errors.As(err, &n):
		return failed(fmt.Errorf("%s: %w", r.Target, n.error), false)
	case errors.As(err, &exception) && exception >= 1 && exception <= 3:
		return refused(exception.Error(), fmt.Errorf("%s: %w", r.Target, err))
	default:
		return failed(fmt.Errorf("%s: %w", r.Target, err), true)
	}
}

// modbusConn gives the connection to the device's host and unit.
func (p *Pool) modbusConn(m *aid.Modbus) *modbusConn {
	key := fmt.Sprintf("%s/%d", m.Host, m.Unit)
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.modbus[key]
	if c == nil {
		c = &modbusConn{lock: make(chan struct{}, 1)}
		p.modbus[key] = c
	}
	return c
}

// opcuaDataTypes are the data types of nodes DataLink writes, by their ID
// in namespace 0.
var opcuaDataTypes = map[uint32]string{1: "Boolean", 2: "SByte", 3: "Byte", 4: "Int16", 5: "UInt16",
	6: "Int32", 7: "UInt32", 8: "Int64", 9: "UInt64", 10: "Float", 11: "Double", 12: "String"}

// opcuaRequest converts the value to the node's data type.
func (p *Pool) opcuaRequest(ctx context.Context, d *aid.Property, r *Request, v any) error {
	key := d.OPCUA.Key() + "\x00" + d.OPCUA.NodeID
	name, ok := p.dataTypes.Load(key)
	if !ok {
		nodeID, err := ua.ParseNodeID(d.OPCUA.NodeID)
		if err != nil {
			return err
		}
		got, err := p.guarded(ctx, "opcua "+d.OPCUA.Key(), d.Href, func() (any, error) {
			c, err := p.opcuaClient(ctx, d.OPCUA)
			if err != nil {
				return nil, err
			}
			resp, err := c.Read(ctx, &ua.ReadRequest{
				NodesToRead:        []*ua.ReadValueID{{NodeID: nodeID, AttributeID: ua.AttributeIDDataType}},
				TimestampsToReturn: ua.TimestampsToReturnNeither,
			})
			if err != nil {
				if !unreachable(err) {
					err = answer{err}
				}
				return nil, err
			}
			if len(resp.Results) != 1 || resp.Results[0] == nil {
				return nil, answer{fmt.Errorf("%d results for one node", len(resp.Results))}
			}
			return resp.Results[0], nil
		})
		// Only codes that will not change refuse the write; others, such
		// as Bad_TooManySessions, leave it to be tried again.
		var code ua.StatusCode
		if err == nil {
			code = got.(*ua.DataValue).Status
		}
		switch {
		case err == nil && goodStatus(code):
		case (err == nil || errors.As(err, &code)) && (refusal(code) || code == ua.StatusBadNodeIDUnknown):
			return fmt.Errorf("%s: reading the data type: %w", d.Href, code)
		case err != nil:
			return notSent{fmt.Errorf("%s: reading the data type: %w", d.Href, err)}
		default:
			return notSent{fmt.Errorf("%s: reading the data type: %w", d.Href, code)}
		}
		// A server may answer Good without a value.
		var dataType any
		if dv := got.(*ua.DataValue); dv.Value != nil {
			dataType = dv.Value.Value()
		}
		id, _ := dataType.(*ua.NodeID)
		if id == nil || id.Namespace() != 0 || opcuaDataTypes[id.IntID()] == "" {
			return fmt.Errorf("%s: a node of data type %v can not be written", d.Href, dataType)
		}
		name = opcuaDataTypes[id.IntID()]
		// shortcut: a node's data type is read once per process; a server
		// that changes it needs a restart of DataLink.
		p.dataTypes.Store(key, name)
	}
	r.DataType = name.(string)
	x, err := opcuaConvert(r.DataType, v)
	if err != nil {
		return fmt.Errorf("%s: %w", d.Href, err)
	}
	if r.variant, err = ua.NewVariant(x); err != nil {
		return err
	}
	r.Payload = lexical(v)
	return nil
}

// opcuaConvert converts a value to an OPC UA data type, with a range check.
func opcuaConvert(dataType string, v any) (any, error) {
	misfit := fmt.Errorf("%s does not fit the data type %s", describe(v), dataType)
	switch dataType {
	case "Boolean":
		if b, ok := v.(bool); ok {
			return b, nil
		}
	case "String":
		if s, ok := v.(string); ok {
			return s, nil
		}
	case "Float", "Double":
		f, ok := v.(float64)
		if !ok || dataType == "Float" && math.Abs(f) > math.MaxFloat32 {
			break
		}
		if dataType == "Float" {
			return float32(f), nil
		}
		return f, nil
	default:
		f, ok := v.(float64)
		limits := map[string][2]float64{"SByte": {math.MinInt8, math.MaxInt8}, "Byte": {0, math.MaxUint8},
			"Int16": {math.MinInt16, math.MaxInt16}, "UInt16": {0, math.MaxUint16},
			"Int32": {math.MinInt32, math.MaxInt32}, "UInt32": {0, math.MaxUint32},
			"Int64": {-(1<<53 - 1), 1<<53 - 1}, "UInt64": {0, 1<<53 - 1}}[dataType]
		if !ok || f != math.Trunc(f) || f < limits[0] || f > limits[1] {
			break
		}
		switch dataType {
		case "SByte":
			return int8(f), nil
		case "Byte":
			return uint8(f), nil
		case "Int16":
			return int16(f), nil
		case "UInt16":
			return uint16(f), nil
		case "Int32":
			return int32(f), nil
		case "UInt32":
			return uint32(f), nil
		case "Int64":
			return int64(f), nil
		default:
			return uint64(f), nil
		}
	}
	return nil, misfit
}

func (p *Pool) sendOPCUA(ctx context.Context, d *aid.Property, r *Request) Outcome {
	nodeID, err := ua.ParseNodeID(d.OPCUA.NodeID)
	if err != nil {
		return refused("", err)
	}
	reached := false
	got, err := p.guarded(ctx, "opcua "+d.OPCUA.Key(), d.Href, func() (any, error) {
		c, err := p.opcuaClient(ctx, d.OPCUA)
		if err != nil {
			return nil, err
		}
		reached = true
		resp, err := c.Write(ctx, &ua.WriteRequest{NodesToWrite: []*ua.WriteValue{{
			NodeID: nodeID, AttributeID: ua.AttributeIDValue,
			Value: &ua.DataValue{EncodingMask: ua.DataValueValue, Value: r.variant},
		}}})
		if err != nil {
			if !unreachable(err) {
				err = answer{err}
			}
			return nil, err
		}
		if len(resp.Results) != 1 {
			return nil, answer{fmt.Errorf("%d results for one node", len(resp.Results))}
		}
		return resp.Results[0], nil
	})
	var code ua.StatusCode
	switch {
	case err != nil && errors.As(err, &code) && refusal(code):
		return refused(code.Error(), fmt.Errorf("%s: %w", d.Href, err))
	case err != nil:
		return failed(fmt.Errorf("%s: %w", d.Href, err), reached)
	}
	switch status := got.(ua.StatusCode); {
	case goodStatus(status):
		return Outcome{Result: Written, Reached: true}
	case refusal(status):
		return refused(status.Error(), fmt.Errorf("%s: %w", d.Href, status))
	default:
		// Such as Bad_NoCommunication from a gateway: tried again.
		return failed(fmt.Errorf("%s: %w", d.Href, status), true)
	}
}

// goodStatus tells an OPC UA status code of severity Good, such as Good_Clamped.
func goodStatus(code ua.StatusCode) bool { return code&0xC0000000 == 0 }

// refusal tells the OPC UA status codes that refuse the write for good.
func refusal(code ua.StatusCode) bool {
	switch code {
	case ua.StatusBadNotWritable, ua.StatusBadUserAccessDenied, ua.StatusBadTypeMismatch,
		ua.StatusBadOutOfRange, ua.StatusBadWriteNotSupported:
		return true
	}
	return false
}

// publisher is an MQTT connection for writes, closed after publishIdle
// without one.
type publisher struct {
	*broker
	idle *time.Timer
}

func (p *Pool) publish(ctx context.Context, d *aid.Property, r *Request) Outcome {
	u, err := aid.MQTTBroker(d.Base)
	if err != nil {
		return failed(err, false)
	}
	if _, _, _, err := p.credential(d, d.Base); err != nil {
		return failed(err, false)
	}
	key := u.Host + "\x00"
	if name := basicScheme(d); name != "" {
		key += strings.Join([]string{d.AIDSubmodelID, d.Interface, name}, "\x00")
	}
	p.mu.Lock()
	pub := p.publishers[key]
	if pub == nil {
		b, err := p.connect(u.Host, func() (string, string, error) {
			user, password, _, err := p.credential(d, d.Base)
			return user, password, err
		})
		if err != nil {
			p.mu.Unlock()
			return failed(err, false)
		}
		pub = &publisher{broker: b}
		p.publishers[key] = pub
		connections.Add(context.Background(), 1, mqttConnection)
	}
	if pub.idle != nil {
		pub.idle.Stop()
	}
	pub.idle = time.AfterFunc(publishIdle, func() {
		p.mu.Lock()
		if p.publishers[key] != pub {
			p.mu.Unlock()
			return
		}
		delete(p.publishers, key)
		connections.Add(context.Background(), -1, mqttConnection)
		p.mu.Unlock()
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pub.cm.Disconnect(dctx)
	})
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pub.cm.AwaitConnection(ctx); err != nil {
		return failed(fmt.Errorf("connecting to %s: %w", r.Target, err), false)
	}
	body := r.body
	if d.SparkplugMetric != "" {
		body = timestampCommand(body, time.Now())
	}
	msg := &paho.Publish{Topic: d.Href, QoS: d.QoS, Retain: d.Retain, Payload: body,
		Properties: &paho.PublishProperties{ContentType: r.ContentType}}
	resp, err := pub.cm.Publish(ctx, msg)
	switch {
	case resp != nil && resp.ReasonCode >= 0x80 && err != nil:
		answer := fmt.Sprintf("reason code 0x%02X", resp.ReasonCode)
		if resp.Properties != nil && resp.Properties.ReasonString != "" {
			answer += ": " + resp.Properties.ReasonString
		}
		return refused(answer, fmt.Errorf("publishing to %s: %w", d.Href, err))
	case errors.Is(err, paho.ErrInvalidArguments):
		return refused(err.Error(), fmt.Errorf("publishing to %s: %w", d.Href, err))
	case err != nil:
		return failed(fmt.Errorf("publishing to %s: %w", d.Href, err), true)
	case d.QoS == 0:
		return Outcome{Result: Sent, Reached: true}
	}
	return Outcome{Result: Written, Reached: true}
}
