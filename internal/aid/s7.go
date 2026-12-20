// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/otfabric/go-s7comm/model"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

const s7ID = "https://eclipse.dev/basyx/datalink/s7"

// S7Station identifies a single ISO-on-TCP connection.
type S7Station struct {
	Host             string
	Port, Rack, Slot int
}

// S7 is a scalar at an absolute byte or bit address.
type S7 struct {
	S7Station
	Address model.Address
	Bit     int
	Type    string
}

func s7Int(elements []types.ISubmodelElement, name string, low, high int) (int, error) {
	raw := aasutil.PropertyValue(elements, "", name)
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n < uint64(low) || n > uint64(high) {
		return 0, fmt.Errorf("%s must be an integer from %d to %d", name, low, high)
	}
	return int(n), nil
}

func (p *Property) resolveS7(endpoint, form []types.ISubmodelElement) error {
	for _, scheme := range p.Security {
		if scheme != "nosec" {
			return fmt.Errorf("S7 requires nosec")
		}
	}
	if p.Href != "" || len(p.Keys) > 0 {
		return fmt.Errorf("S7 uses a top-level property with an address in forms and no href")
	}
	u, err := baseURL(p.Base, "s7")
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || strings.ContainsAny(p.Base, "?#%") || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("S7 base must be s7://host[:port]")
	}
	s := &S7{Type: aasutil.PropertyValue(form, "", "s7_type")}
	s.Host = strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(s.Host); err == nil {
		s.Host = ip.Unmap().String()
	} else if strings.ContainsAny(u.Hostname(), "[]:") || strings.HasPrefix(u.Host, "[") {
		return fmt.Errorf("invalid S7 host")
	}
	s.Port = 102
	if u.Port() != "" {
		port, e := strconv.ParseUint(u.Port(), 10, 16)
		if e != nil || port == 0 {
			return fmt.Errorf("invalid S7 port")
		}
		s.Port = int(port)
	}
	if s.Rack, err = s7Int(endpoint, "s7_rack", 0, 7); err != nil {
		return err
	}
	if s.Slot, err = s7Int(endpoint, "s7_slot", 0, 31); err != nil {
		return err
	}
	a := &s.Address
	area := aasutil.PropertyValue(form, "", "s7_area")
	a.Area = map[string]model.Area{"DB": model.AreaDB, "I": model.AreaInputs, "Q": model.AreaOutputs, "M": model.AreaMerkers}[area]
	if a.Area == 0 {
		return fmt.Errorf("s7_area must be DB, I, Q or M")
	}
	if area == "DB" {
		if a.DBNumber, err = s7Int(form, "s7_db", 1, 65535); err != nil {
			return err
		}
		area += strconv.Itoa(a.DBNumber)
	} else if aasutil.PropertyValue(form, "", "s7_db") != "" {
		return fmt.Errorf("s7_db only applies to DB")
	}
	if s.Type != "BOOL" && aasutil.PropertyValue(form, "", "s7_bit") != "" {
		return fmt.Errorf("s7_bit only applies to BOOL")
	}
	if s.Type != "STRING" && aasutil.PropertyValue(form, "", "s7_length") != "" {
		return fmt.Errorf("s7_length only applies to STRING")
	}
	typ := "integer"
	switch s.Type {
	case "BOOL":
		typ, a.Size = "boolean", 1
		if s.Bit, err = s7Int(form, "s7_bit", 0, 7); err != nil {
			return err
		}
	case "BYTE", "USINT", "SINT":
		a.Size = 1
	case "WORD", "UINT", "INT":
		a.Size = 2
	case "DWORD", "UDINT", "DINT":
		a.Size = 4
	case "REAL":
		typ, a.Size = "number", 4
	case "LREAL":
		typ, a.Size = "number", 8
	case "STRING":
		typ = "string"
		length, err := s7Int(form, "s7_length", 1, 254)
		if err != nil {
			return err
		}
		a.Size = length + 2
	default:
		return fmt.Errorf("unsupported s7_type %q", s.Type)
	}
	if p.Type != typ && !(typ == "integer" && p.Type == "number") {
		return fmt.Errorf("s7_type %s requires a %s property", s.Type, typ)
	}
	// S7ANY has a 24-bit bit address. The last byte must fit too.
	if a.Start, err = s7Int(form, "s7_offset", 0, 1<<21-a.Size); err != nil {
		return err
	}
	p.S7 = s
	p.Href = fmt.Sprintf("s7://%s/%d/%d/%s/%d", net.JoinHostPort(s.Host, strconv.Itoa(s.Port)), s.Rack, s.Slot, area, a.Start)
	if s.Type == "BOOL" {
		p.Href += "." + strconv.Itoa(s.Bit)
	}
	return nil
}
