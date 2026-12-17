// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

// SNMP is what reading or setting a property over SNMP needs (AID 1.2,
// 2.24.7).
type SNMP struct {
	Host    string // host:port of the agent, 161 by default
	OID     string // such as 1.3.6.1.2.1.1.5.0, without a leading dot
	Version string // 1 or 2c, from protocolVersion; 2c by default
	// Community names the psk scheme whose bound key is the community
	// string; "" for nosec, which sends "public".
	Community string
}

// resolveSNMP reads the agent from the base and the OID from the href, a
// relative OID or snmp://host:port/OID at the base's agent.
func (p *Property) resolveSNMP(endpoint, form []types.ISubmodelElement, write bool) error {
	s := &SNMP{}
	for _, name := range slices.Sorted(maps.Keys(p.Security)) {
		switch scheme := p.Security[name]; {
		case scheme == "psk" && s.Community != "":
			return fmt.Errorf("security schemes %s and %s: an SNMP request has one community", s.Community, name)
		case scheme == "psk":
			s.Community = name
		case scheme != "nosec":
			return fmt.Errorf("security scheme %s (%s): SNMP takes psk, whose key is the community string, or nosec", name, scheme)
		}
	}
	// The form's snmpv_version of the WoT binding (AID 1.2, E.1.3.2), else
	// the endpoint's protocolVersion.
	term, version := "snmpv_version", aasutil.PropertyValue(form, "", "snmpv_version")
	if version == "" {
		term, version = "protocolVersion", aasutil.PropertyValue(endpoint, "", "protocolVersion")
	}
	switch strings.TrimPrefix(strings.ToLower(version), "snmpv:") {
	case "", "snmpv2c":
		s.Version = "2c"
	case "snmpv1":
		s.Version = "1"
	default:
		return fmt.Errorf("%s %q: SNMP is read with SNMPv1 or SNMPv2c", term, version)
	}
	switch pdu := strings.TrimPrefix(aasutil.PropertyValue(form, "", "snmpv_pduType"), "snmpv:"); {
	case !write && pdu != "" && pdu != "GetRequestPDU":
		return fmt.Errorf("snmpv_pduType %s: a property is read with GetRequestPDU", pdu)
	case write && pdu != "" && pdu != "SetRequestPDU":
		return fmt.Errorf("snmpv_pduType %s: a property is written with SetRequestPDU", pdu)
	}
	switch {
	case len(p.Keys) > 0:
		return fmt.Errorf("SNMP has no nested properties")
	case p.Type != "" && p.Type != "integer" && p.Type != "number" && p.Type != "string":
		return fmt.Errorf("type %s: SNMP values are integers, numbers or strings", p.Type)
	}
	base, err := baseURL(p.Base, "snmp")
	if err != nil {
		return err
	}
	s.Host = base.Host
	if base.Port() == "" {
		s.Host = net.JoinHostPort(base.Hostname(), "161")
	}
	oid := p.Href
	if u, err := url.Parse(p.Href); err == nil && u.IsAbs() {
		at := u.Host
		if u.Port() == "" {
			at = net.JoinHostPort(u.Hostname(), "161")
		}
		if !strings.EqualFold(u.Scheme, "snmp") || !strings.EqualFold(at, s.Host) {
			return fmt.Errorf("href %q leaves the endpoint's base %q", p.Href, p.Base)
		}
		oid = u.Path
	}
	if s.OID, err = checkOID(strings.TrimLeft(oid, "/")); err != nil {
		return err
	}
	p.Href = "snmp://" + s.Host + "/" + s.OID
	p.SNMP = s
	return nil
}

// checkOID gives the OID without a leading dot if it is one that can be
// encoded (X.690, 8.19): at least two numbers of 32 bits, separated by
// dots, the first 0, 1 or 2, and the second below 40 if the first is 0 or 1,
// else so small that 80 more fit in 32 bits; at most 128 numbers (RFC 2578).
func checkOID(oid string) (string, error) {
	oid = strings.TrimPrefix(oid, ".")
	parts := strings.Split(oid, ".")
	arcs := make([]uint64, len(parts))
	for i, part := range parts {
		var err error
		if arcs[i], err = strconv.ParseUint(part, 10, 32); err != nil {
			return "", fmt.Errorf("href %q is not an OID, such as 1.3.6.1.2.1.1.5.0", oid)
		}
	}
	if len(arcs) < 2 || len(arcs) > 128 || arcs[0] > 2 || arcs[0] < 2 && arcs[1] >= 40 || arcs[1] > math.MaxUint32-80 {
		return "", fmt.Errorf("href %q is not an OID, such as 1.3.6.1.2.1.1.5.0", oid)
	}
	return oid, nil
}
