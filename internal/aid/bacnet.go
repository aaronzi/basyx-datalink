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

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/otfabric/go-bacnet"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

const bacnetID = "http://www.w3.org/2022/bacnet"

// BACnet describes a single object property (AID 1.2, section 2.24.5).
type BACnet struct {
	Host     string
	Object   bacnet.ObjectIdentifier
	Property bacnet.PropertyReference
	COV      bool
	DataType string
	Values   map[uint32]any
}

func (p *Property) resolveBACnet(form []types.ISubmodelElement, write bool) error {
	for _, scheme := range p.Security {
		if scheme != "nosec" {
			return fmt.Errorf("BACnet/IP only supports nosec")
		}
	}
	if len(p.Keys) > 0 {
		return fmt.Errorf("BACnet has no nested properties")
	}
	service := strings.TrimPrefix(aasutil.PropertyValue(form, bacnetID+"#usesService", "bacv_useService"), "bacv:")
	if write && service != "WriteProperty" {
		return fmt.Errorf("a BACnet sink needs bacv_useService WriteProperty")
	}
	if !write && service != "" && service != "ReadProperty" && service != "SubscribeCOV" {
		return fmt.Errorf("bacv_useService %q cannot read a BACnet property", service)
	}
	base, err := baseURL(p.Base, "bacnet")
	if err != nil {
		return err
	}
	if base.User != nil || strings.ContainsAny(p.Base, "?#") || (base.Path != "" && base.Path != "/") {
		return fmt.Errorf("invalid BACnet base %q", p.Base)
	}
	u, err := url.Parse(p.Href)
	if err != nil || strings.ContainsAny(p.Href, "?#%") || u.User != nil || u.Opaque != "" || (u.IsAbs() || u.Host != "") && secrets.Origin(u.String()) != secrets.Origin(p.Base) {
		return fmt.Errorf("invalid BACnet href %q for base %q", p.Href, p.Base)
	}
	b := &BACnet{Host: strings.ToLower(base.Host), COV: service == "SubscribeCOV"}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 || len(parts) > 3 {
		return fmt.Errorf("BACnet href must name /type,instance/property[/index]")
	}
	typ, instance, _ := strings.Cut(parts[0], ",")
	t, ok := bacnet.ParseObjectType(typ)
	if !ok {
		n, err := strconv.ParseUint(typ, 10, 10)
		if err != nil {
			return fmt.Errorf("invalid BACnet object type %q", typ)
		}
		t = bacnet.ObjectType(n)
	}
	i, err := strconv.ParseUint(instance, 10, 22)
	if err != nil || i == 4194303 {
		return fmt.Errorf("invalid BACnet object instance %q", instance)
	}
	b.Object = bacnet.ObjectIdentifier{Type: t, Instance: uint32(i)}
	prop, ok := bacnet.ParsePropertyIdentifier(parts[1])
	if !ok {
		n, err := strconv.ParseUint(parts[1], 10, 22)
		if err != nil {
			return fmt.Errorf("invalid BACnet property %q", parts[1])
		}
		prop = bacnet.PropertyIdentifier(n)
	}
	if b.COV && (prop != bacnet.PropertyPresentValue || len(parts) != 2) {
		return fmt.Errorf("SubscribeCOV needs present-value without an array index")
	}
	b.Property.Identifier = prop
	p.Href = fmt.Sprintf("/%d,%d/%d", t, i, prop)
	if len(parts) == 3 {
		n, err := strconv.ParseUint(parts[2], 10, 32)
		if err != nil || n == 4294967295 {
			return fmt.Errorf("invalid BACnet array index %q", parts[2])
		}
		index := uint32(n)
		b.Property.ArrayIndex = &index
		p.Href += "/" + strconv.FormatUint(n, 10)
	}
	p.BACnet = b
	return b.dataType(aasutil.Child(form, bacnetID+"#hasDataType", "bacv_hasDataType"), p.Type, write)
}

// BindBACnet resolves a logical device before checking write permissions
// and comparing targets. An instance number is never dialled as a host.
func (p *Property) BindBACnet(peers map[string]string) error {
	b := p.BACnet
	host := b.Host
	if host == ".this" || strings.Trim(host, "0123456789") == "" {
		if host != ".this" {
			n, err := strconv.ParseUint(host, 10, 22)
			if err != nil || n == 4194303 {
				return fmt.Errorf("invalid BACnet device instance %q", host)
			}
		}
		host = peers[host]
		if host == "" {
			return fmt.Errorf("devices.bacnet has no address for %s", b.Host)
		}
	}
	u, err := url.Parse("bacnet://" + strings.ToLower(host))
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(host, "/?#[]%") || strings.HasSuffix(host, ":") || strings.Trim(u.Hostname(), "0123456789") == "" || u.Hostname() == ".this" {
		return fmt.Errorf("invalid BACnet/IP address %q", host)
	}
	port := u.Port()
	if port == "" {
		port = "47808"
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return fmt.Errorf("invalid BACnet port %q", port)
	}
	b.Host = net.JoinHostPort(strings.TrimSuffix(u.Hostname(), "."), strconv.Itoa(int(n)))
	p.Base = "bacnet://" + b.Host
	p.Href = p.Base + p.Href
	return nil
}

func (b *BACnet) dataType(dt types.ISubmodelElement, typ string, write bool) error {
	if typ != "number" && typ != "integer" && typ != "string" && typ != "boolean" {
		return fmt.Errorf("BACnet needs a scalar property type")
	}
	if dt == nil && !write {
		return nil
	}
	if dt == nil || dt.ModelType() != types.ModelTypeSubmodelElementCollection {
		return fmt.Errorf("BACnet needs a bacv_hasDataType collection")
	}
	for _, ref := range dt.SupplementalSemanticIDs() {
		if len(ref.Keys()) != 1 {
			continue
		}
		if name, ok := strings.CutPrefix(ref.Keys()[0].Value(), bacnetID+"#"); ok {
			if b.DataType != "" {
				return fmt.Errorf("multiple BACnet data types")
			}
			b.DataType = name
		}
	}
	fields := aasutil.Children(dt)
	values := aasutil.Child(fields, bacnetID+"#hasValueMap", "bacv_hasValueMap")
	if values != nil {
		if b.DataType != "Enumerated" || len(aasutil.Children(values)) == 0 {
			return fmt.Errorf("bacv_hasValueMap needs an Enumerated type and entries")
		}
		return b.valueMap(aasutil.Children(values), typ)
	}
	var fits bool
	switch b.DataType {
	case "String":
		fits = typ == "string"
	case "Boolean":
		fits = typ == "boolean"
	case "Real", "Double":
		fits = typ == "number"
	case "Signed", "Unsigned", "Enumerated":
		fits = typ == "integer" || typ == "number"
	default:
		return fmt.Errorf("missing or unsupported bacv_hasDataType supplemental semantic ID %q", b.DataType)
	}
	if !fits {
		return fmt.Errorf("BACnet %s does not fit %s", b.DataType, typ)
	}
	return nil
}

func (b *BACnet) valueMap(entries []types.ISubmodelElement, typ string) error {
	b.Values = map[uint32]any{}
	seen := map[any]bool{}
	for _, entry := range entries {
		fields := aasutil.Children(entry)
		n, err := strconv.ParseUint(aasutil.PropertyValue(fields, bacnetID+"#hasProtocolVal", "bacv_hasProtocolVal"), 10, 32)
		logical, ok := aasutil.Child(fields, bacnetID+"#hasLogicalVal", "bacv_hasLogicalVal").(types.IProperty)
		if err != nil || !ok || logical.Value() == nil {
			return fmt.Errorf("invalid BACnet value map entry")
		}
		s := *logical.Value()
		var value any = s
		switch typ {
		case "integer", "number":
			i, err := strconv.ParseInt(s, 10, 64)
			if err != nil || i < -(1<<53-1) || i > 1<<53-1 {
				return fmt.Errorf("invalid BACnet logical integer %q", s)
			}
			value = float64(i)
		case "boolean":
			if s != "true" && s != "false" && s != "0" && s != "1" {
				return fmt.Errorf("invalid BACnet logical boolean %q", s)
			}
			value = xsTrue(s)
		}
		if seen[value] || b.Values[uint32(n)] != nil {
			return fmt.Errorf("duplicate BACnet value map entry")
		}
		b.Values[uint32(n)] = value
		seen[value] = true
	}
	return nil
}
