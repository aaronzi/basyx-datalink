// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

// Modbus function codes for reading.
const (
	ReadCoils            = 1
	ReadDiscreteInputs   = 2
	ReadHoldingRegisters = 3
	ReadInputRegisters   = 4
)

// Modbus function codes for writing.
const (
	WriteSingleCoil        = 5
	WriteSingleRegister    = 6
	WriteMultipleCoils     = 15
	WriteMultipleRegisters = 16
)

// writeFunctions maps the write functions of modv_function to their code.
var writeFunctions = map[string]byte{
	"writeSingleCoil": WriteSingleCoil, "writeMultipleCoils": WriteMultipleCoils,
	"writeSingleHoldingRegister": WriteSingleRegister, "writeMultipleHoldingRegisters": WriteMultipleRegisters,
}

// Bits tells whether the function reads or writes coils or discrete inputs
// rather than registers.
func (m *Modbus) Bits() bool {
	switch m.Function {
	case ReadCoils, ReadDiscreteInputs, WriteSingleCoil, WriteMultipleCoils:
		return true
	}
	return false
}

// Modbus is what a Modbus TCP read of a property needs, from the W3C WoT
// Modbus binding.
type Modbus struct {
	Host     string // host:port
	Unit     byte
	Function byte // one of the Read constants, or of the Write constants for a sink
	Address  uint16
	Quantity uint16 // coils or registers
	// Type is modv_type without its prefix, such as float; "" for raw
	// registers or coils.
	Type      string
	SwapBytes bool // modv_mostSignificantByte false
	SwapWords bool // modv_mostSignificantWord false
	Timeout   time.Duration
}

// modbusFunctions maps modv_function, and modv_entity which takes
// precedence, to a function code.
var modbusFunctions = map[string]byte{
	"readCoil": ReadCoils, "readDiscreteInput": ReadDiscreteInputs,
	"readHoldingRegisters": ReadHoldingRegisters, "readInputRegisters": ReadInputRegisters,
	"Coil": ReadCoils, "DiscreteInput": ReadDiscreteInputs,
	"HoldingRegister": ReadHoldingRegisters, "InputRegister": ReadInputRegisters,
}

// registersOf gives how many registers a modv_type takes, 0 for any number
// (string), and false for a type that is not supported.
func registersOf(typ string, quantity uint16) (uint16, bool) {
	switch typ {
	case "", "boolean", "short", "unsignedShort":
		return 1, true
	case "int", "unsignedInt", "float":
		return 2, true
	case "long", "unsignedLong", "double":
		return 4, true
	case "integer", "decimal": // sized by the quantity
		if quantity == 0 {
			quantity = map[string]uint16{"integer": 1, "decimal": 2}[typ]
		}
		ok := quantity == 1 && typ == "integer" || quantity == 2 || quantity == 4
		return quantity, ok
	case "string":
		return 0, true
	}
	return 0, false
}

// resolveModbus reads the Modbus terms of the form, and of the endpoint for
// the byte and word order. The href must stay at the base's host.
func (p *Property) resolveModbus(endpoint, form []types.ISubmodelElement, write bool) error {
	for name, scheme := range p.Security {
		if scheme != "nosec" {
			return fmt.Errorf("security scheme %s (%s): Modbus has no security", name, scheme)
		}
	}
	base, err := baseURL(p.Base, "modbus+tcp", "modbus")
	if err != nil {
		return err
	}
	href, err := url.Parse(p.Href)
	if err != nil {
		return fmt.Errorf("href %q: %w", p.Href, err)
	}
	if p.Href == "" {
		return fmt.Errorf("the form has no href")
	}
	target := base.ResolveReference(href)
	if !strings.EqualFold(target.Host, base.Host) || !strings.EqualFold(target.Scheme, base.Scheme) {
		return fmt.Errorf("href %q leaves the endpoint's base %q", p.Href, p.Base)
	}
	p.Href = target.String()
	m := &Modbus{Host: target.Host, Timeout: 5 * time.Second}
	if target.Port() == "" {
		m.Host = net.JoinHostPort(target.Hostname(), "502")
	}
	if err := m.parseTarget(target); err != nil {
		return err
	}
	if write {
		m.Function, err = modbusWriteFunction(form)
	} else {
		m.Function, err = modbusFunction(form)
	}
	if err != nil {
		return err
	}
	if err := m.parseQuantity(target, aasutil.PropertyValue(form, "", "modv_type")); err != nil {
		return err
	}
	if write {
		if err := m.checkWrite(aasutil.PropertyValue(form, "", "modv_function") != ""); err != nil {
			return err
		}
	}
	// The byte and word order of the form, else of the endpoint.
	order := func(term string) (bool, error) {
		v := aasutil.PropertyValue(form, "", term)
		if v == "" {
			v = aasutil.PropertyValue(endpoint, "", term)
		}
		msb, err := xsBoolean(v, true)
		if err != nil {
			return false, fmt.Errorf("%s: %w", term, err)
		}
		return !msb, nil
	}
	if m.SwapBytes, err = order("modv_mostSignificantByte"); err != nil {
		return err
	}
	if m.SwapWords, err = order("modv_mostSignificantWord"); err != nil {
		return err
	}
	if t := aasutil.PropertyValue(form, "", "modv_timeout"); t != "" {
		ms, err := strconv.ParseUint(t, 10, 32)
		if err != nil || ms == 0 {
			return fmt.Errorf("modv_timeout %q is not a number of milliseconds", t)
		}
		m.Timeout = min(time.Duration(ms)*time.Millisecond, time.Minute)
	}
	p.Modbus = m
	return nil
}

// parseTarget reads the unit and the address of
// modbus+tcp://host:port/unit/address. The deprecated
// modv_zeroBasedAddressing is ignored: as the binding says, and as Studio
// does, the address is sent as written.
func (m *Modbus) parseTarget(target *url.URL) error {
	parts := strings.Split(strings.Trim(target.Path, "/"), "/")
	if len(parts) != 2 {
		return fmt.Errorf("href %q: the target must be /unit/address", target.String())
	}
	unit, err := strconv.ParseUint(parts[0], 10, 8)
	if err != nil {
		return fmt.Errorf("href %q: unit %q is not a number from 0 to 255", target.String(), parts[0])
	}
	address, err := strconv.ParseUint(parts[1], 10, 16)
	if err != nil {
		return fmt.Errorf("href %q: address %q is not a number from 0 to 65535", target.String(), parts[1])
	}
	m.Unit, m.Address = byte(unit), uint16(address)
	return nil
}

// modbusFunction gives the read function of modv_entity, else of
// modv_function.
func modbusFunction(form []types.ISubmodelElement) (byte, error) {
	name := aasutil.PropertyValue(form, "", "modv_entity")
	if name == "" {
		name = aasutil.PropertyValue(form, "", "modv_function")
	}
	if f := modbusFunctions[name]; f != 0 {
		return f, nil
	}
	if name == "" {
		return 0, fmt.Errorf("the form has no modv_function or modv_entity")
	}
	return 0, fmt.Errorf("modv %s: a property is read with readCoil, readDiscreteInput, readHoldingRegisters or readInputRegisters", name)
}

// modbusWriteFunction gives the write function of modv_function, which
// decides if it is set, else the multiple write of modv_entity; checkWrite
// takes the single write for one coil or register.
func modbusWriteFunction(form []types.ISubmodelElement) (byte, error) {
	if name := aasutil.PropertyValue(form, "", "modv_function"); name != "" {
		if f := writeFunctions[name]; f != 0 {
			return f, nil
		}
		return 0, fmt.Errorf("modv_function %s does not write", name)
	}
	switch name := aasutil.PropertyValue(form, "", "modv_entity"); name {
	case "Coil":
		return WriteMultipleCoils, nil
	case "HoldingRegister":
		return WriteMultipleRegisters, nil
	case "":
		return 0, fmt.Errorf("the form has no modv_function or modv_entity")
	default:
		return 0, fmt.Errorf("modv_entity %s can not be written", name)
	}
}

// checkWrite checks the quantity of a write function, and for a function
// from modv_entity takes the single write for one coil or register. A
// value of several registers goes in one request, so that the device never
// holds half of it. A value is one boolean or one typed number or string,
// so DataLink writes one coil, and one raw register without modv_type.
func (m *Modbus) checkWrite(fromFunction bool) error {
	switch {
	case !fromFunction && m.Quantity == 1 && m.Function == WriteMultipleCoils:
		m.Function = WriteSingleCoil
	case !fromFunction && m.Quantity == 1 && m.Function == WriteMultipleRegisters:
		m.Function = WriteSingleRegister
	case m.Quantity > 1 && m.Bits():
		return fmt.Errorf("DataLink writes one coil, not %d", m.Quantity)
	case m.Quantity > 1 && m.Type == "":
		return fmt.Errorf("DataLink writes one register without modv_type, not %d", m.Quantity)
	case m.Quantity > 1 && m.Function == WriteSingleRegister:
		return fmt.Errorf("writeSingleHoldingRegister writes one register, not the %d of modv_type %s", m.Quantity, m.Type)
	case m.Function == WriteMultipleRegisters && m.Quantity > 123:
		return fmt.Errorf("one Modbus write takes at most 123 registers, not %d", m.Quantity)
	}
	return nil
}

// parseQuantity sets the type and the number of coils or registers from
// modv_type and the href's quantity, within the limits of one Modbus read.
func (m *Modbus) parseQuantity(target *url.URL, typ string) error {
	bits := m.Bits()
	limit := uint64(125)
	if bits {
		limit = 2000
	}
	var quantity uint16
	if q := target.Query().Get("quantity"); q != "" {
		n, err := strconv.ParseUint(q, 10, 16)
		if err != nil || n == 0 || n > limit {
			return fmt.Errorf("href %q: quantity %q is not a number from 1 to %d", target.String(), q, limit)
		}
		quantity = uint16(n)
	}
	m.Type = strings.TrimPrefix(strings.TrimPrefix(typ, "xsd:"), "xs:")
	if bits {
		if m.Type != "" && m.Type != "boolean" {
			return fmt.Errorf("modv_type %s: coils and discrete inputs are booleans", m.Type)
		}
		m.Quantity = max(quantity, 1)
		return nil
	}
	n, ok := registersOf(m.Type, quantity)
	switch {
	case !ok:
		return fmt.Errorf("modv_type %s with quantity %d is not supported", m.Type, quantity)
	case n == 0 && quantity == 0:
		return fmt.Errorf("modv_type string needs a quantity")
	case n == 0:
		n = quantity
	case m.Type == "" && quantity > 1: // raw registers
		n = quantity
	case quantity != 0 && quantity != n:
		return fmt.Errorf("modv_type %s takes %d registers, not quantity %d", m.Type, n, quantity)
	}
	m.Quantity = n
	return nil
}

// xsTrue tells whether an xs:boolean is true; anything else is false.
func xsTrue(v string) bool {
	b, err := xsBoolean(v, false)
	return err == nil && b
}

// xsBoolean parses an xs:boolean, which is true, false, 1 or 0; "" gives
// the default.
func xsBoolean(v string, def bool) (bool, error) {
	switch v {
	case "":
		return def, nil
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	}
	return false, fmt.Errorf("%q is not an xs:boolean", v)
}
