// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/otfabric/go-ethernetip/cip"
	"github.com/otfabric/go-ethernetip/logix"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

// ENIPStation is a direct connection or a route through backplane port 1.
type ENIPStation struct {
	Address string
	Route   string
}

// ENIP selects one scalar by symbolic tag or logical CIP path.
type ENIP struct {
	ENIPStation
	Tag       string
	Class     cip.Class
	Instance  uint32
	Attribute uint16
	Type      cip.DataType
}

// Keep index spelling canonical so [01] cannot evade a duplicate or loop check.
const (
	enipSymbol = `[A-Za-z_][A-Za-z0-9_]{0,39}`
	enipIndex  = `(0|[1-9][0-9]{0,9})`
	enipMember = enipSymbol + `(\[` + enipIndex + `(,` + enipIndex + `){0,2}\])?`
)

var enipTag = regexp.MustCompile(`^((?i:Program:)` + enipSymbol + `\.)?` + enipMember + `(\.` + enipMember + `)*$`)

func (p *Property) resolveENIP(endpoint, form []types.ISubmodelElement) error {
	for _, scheme := range p.Security {
		if scheme != "nosec" {
			return fmt.Errorf("EtherNet/IP requires nosec")
		}
	}
	if p.Href != "" || len(p.Keys) > 0 {
		return fmt.Errorf("EtherNet/IP requires a top-level property without href")
	}
	u, err := baseURL(p.Base, "enip")
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || strings.ContainsAny(p.Base, "?#%") || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("EtherNet/IP base must be enip://host[:port]")
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	} else if strings.ContainsAny(u.Host, "[]") || strings.Contains(host, ":") {
		return fmt.Errorf("invalid EtherNet/IP host")
	}
	port := "44818"
	if u.Port() != "" {
		n, e := strconv.ParseUint(u.Port(), 10, 16)
		if e != nil || n == 0 {
			return fmt.Errorf("invalid EtherNet/IP port")
		}
		port = strconv.Itoa(int(n))
	}
	e := &ENIP{}
	e.Address = net.JoinHostPort(host, port)
	if raw := aasutil.PropertyValue(endpoint, "", "enip_slot"); raw != "" {
		slot, err := strconv.ParseUint(raw, 10, 8)
		if err != nil {
			return fmt.Errorf("enip_slot must be 0 to 255")
		}
		e.Route = fmt.Sprintf("1/%d", slot)
	}
	value := func(name string) string { return aasutil.PropertyValue(form, "", "enip_"+name) }
	typ := value("type")
	e.Type, _ = cip.ParseDataType(typ)
	want := "integer"
	switch typ {
	case "BOOL":
		want = "boolean"
	case "SINT", "INT", "DINT", "LINT", "USINT", "UINT", "UDINT", "ULINT":
	case "REAL", "LREAL":
		want = "number"
	default:
		return fmt.Errorf("unsupported enip_type %q", typ)
	}
	if p.Type != want && !(want == "integer" && p.Type == "number") {
		return fmt.Errorf("enip_type %s requires a %s property", typ, want)
	}
	route := e.Route
	if route == "" {
		route = "direct"
	}
	target := "enip://" + e.Address + "/" + route + "/"
	e.Tag = value("tag")
	if e.Tag != "" {
		if value("class") != "" || value("instance") != "" || value("attribute") != "" {
			return fmt.Errorf("use either enip_tag or a CIP attribute")
		}
		if len(e.Tag) > 120 || !enipTag.MatchString(e.Tag) {
			return fmt.Errorf("invalid enip_tag")
		}
		if _, err := logix.ParseTag(e.Tag); err != nil {
			return err
		}
		target += "tag/" + strings.ToLower(e.Tag)
	} else {
		class, cerr := strconv.ParseUint(value("class"), 10, 16)
		instance, ierr := strconv.ParseUint(value("instance"), 10, 32)
		attr, aerr := strconv.ParseUint(value("attribute"), 10, 16)
		if cerr != nil || class == 0 || ierr != nil || aerr != nil || attr == 0 {
			return fmt.Errorf("EtherNet/IP requires enip_tag or decimal enip_class (1–65535), enip_instance (0–4294967295) and enip_attribute (1–65535)")
		}
		e.Class, e.Instance, e.Attribute = cip.Class(class), uint32(instance), uint16(attr)
		target += fmt.Sprintf("attribute/%d/%d/%d", class, instance, attr)
	}
	p.ENIP, p.Href = e, target
	return nil
}
