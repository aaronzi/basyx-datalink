// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package aid reads the property definitions of an Asset Interfaces
// Description (IDTA 02017) 1.2: the binding, the endpoint, the form and the
// security of a property that a mapping uses as a source or, as a BaSyx
// extension, as a sink.
package aid

import (
	"fmt"
	"mime"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

const (
	semanticPrefix  = "https://admin-shell.io/idta/AssetInterfacesDescription/"
	semanticID12    = semanticPrefix + "1/2/Submodel"
	interfaceID     = semanticPrefix + "1/0/Interface"
	endpointID      = semanticPrefix + "1/0/EndpointMetadata"
	interactionID   = semanticPrefix + "1/0/InteractionMetadata"
	propertyDefID   = semanticPrefix + "1/0/PropertyDefinition"
	bindingHTTPID   = "http://www.w3.org/2011/http"
	bindingMQTTID   = "http://www.w3.org/2011/mqtt"
	bindingModbusID = "http://www.w3.org/2011/modbus"
	bindingOPCUAID  = "http://opcfoundation.org/UA/WoT-Binding/"
	bindingSNMPID   = semanticPrefix + "1/2/SNMP"
	bindingIOLinkID = semanticPrefix + "1/1/IO-Link" // still 1/1 in AID 1.2
)

// The bindings DataLink knows.
const (
	BindingMTConnect = "mtconnect"
	BindingHTTP      = "http"
	BindingMQTT      = "mqtt"
	BindingCAN       = "can"
	BindingENIP      = "ethernetip"
	BindingS7        = "s7"
	BindingModbus    = "modbus"
	BindingOPCUA     = "opcua"
	BindingBACnet    = "bacnet"
	BindingSNMP      = "snmp"
	BindingIOLink    = "iolink"
)

// IsAID tells whether the submodel is an AID of any version.
func IsAID(submodel types.ISubmodel) bool {
	return strings.HasPrefix(aasutil.SemanticID(submodel), semanticPrefix)
}

// Property is a property definition of an AID with everything needed to
// read it from the asset.
type Property struct {
	AIDSubmodelID string
	Interface     string // idShort of the interface
	Binding       string // one of the Binding constants, or the semantic ID of another binding

	// Base is the endpoint's base URL, such as http://pm-200.local:8080/api/
	// or mqtt://broker.local:1883.
	Base string
	// Href is the form's target. For HTTP, Modbus and OPC UA it is resolved
	// against Base and has Base's origin; for MQTT it is the topic, without
	// wildcards; for SNMP it is snmp://host:port/OID; for IO-Link it is the
	// URL of the resource in the master's REST API.
	Href            string
	Method          string // htv_methodName, for HTTP
	ContentType     string // of the form, else of the endpoint
	MTConnectID     string // mtconnect_dataItemId in an MTConnect form
	SparkplugMetric string // sparkplug_metric on a Sparkplug B MQTT form
	QoS             byte   // mqv_qos, for MQTT
	Retain          bool   // mqv_retain, for MQTT writes
	CAN             *CAN
	ENIP            *ENIP
	S7              *S7
	Modbus          *Modbus
	OPCUA           *OPCUA
	BACnet          *BACnet
	SNMP            *SNMP
	IOLink          *IOLink

	Type       string   // the JSON schema type: number, integer, boolean, string, object, array
	Observable bool     // the top-level property's observable, which OPC UA subscribes to
	Keys       []string // keys of a nested property inside the value of its top-level property

	// Const, Min, Max and Enum restrict the values of a property that is
	// written: const, min_max and enum, as lexical values; "" if not set.
	Const    string
	Min, Max string
	Enum     []string

	// Security gives the names of the security schemes that apply, the
	// form's if it names any, else the endpoint's, with their scheme (nosec,
	// basic, bearer, …).
	Security map[string]string
	// SecurityTerms gives the binding's terms of each of those schemes by
	// idShort, such as uav_securityMode.
	SecurityTerms map[string]map[string]string

	// Endpoint and Definition are the parts of the AID the property was read
	// from, for fingerprints.
	Endpoint   types.ISubmodelElement
	Definition types.ISubmodelElement
}

// PropertyAt reads the property definition the target points to, to be
// read. It gives ok false if the target is not an AID property definition,
// and an error if it is one but can not be read.
func PropertyAt(submodel types.ISubmodel, target aasutil.Target) (p *Property, ok bool, err error) {
	return propertyAt(submodel, target, false)
}

// SinkAt reads the property definition the target points to, to be
// written: its form must write. It gives ok false if the target is not an
// AID property definition, and an error if it is one but can not be
// written.
func SinkAt(submodel types.ISubmodel, target aasutil.Target) (p *Property, ok bool, err error) {
	return propertyAt(submodel, target, true)
}

// InActions tells whether the target is inside the actions of an AID
// interface, which AID 1.2 does not define.
func InActions(submodel types.ISubmodel, target aasutil.Target) bool {
	if !IsAID(submodel) {
		return false
	}
	_, ancestors, err := target.Resolve(submodel)
	return err == nil && len(ancestors) >= 3 && aasutil.SemanticID(ancestors[0]) == interfaceID &&
		isNamed(ancestors[1], interactionID, "InteractionMetadata") && aasutil.IDShort(ancestors[2]) == "actions"
}

func propertyAt(submodel types.ISubmodel, target aasutil.Target, write bool) (p *Property, ok bool, err error) {
	if !IsAID(submodel) {
		return nil, false, nil
	}
	element, ancestors, err := target.Resolve(submodel)
	if err != nil {
		return nil, false, err
	}
	// Interface / InteractionMetadata / properties / property (/ properties / nested)*
	if len(ancestors) < 3 || len(ancestors)%2 == 0 || aasutil.SemanticID(ancestors[0]) != interfaceID ||
		!isNamed(ancestors[1], interactionID, "InteractionMetadata") || aasutil.IDShort(ancestors[2]) != "properties" {
		return nil, false, nil
	}
	for i := 4; i < len(ancestors); i += 2 {
		if aasutil.IDShort(ancestors[i]) != "properties" {
			return nil, false, nil
		}
	}
	if aasutil.SemanticID(submodel) != semanticID12 {
		return nil, true, fmt.Errorf("AID %s is not of version 1.2", submodel.ID())
	}

	top := element
	var keys []string
	if len(ancestors) > 3 {
		top = ancestors[3]
		for i := 5; i <= len(ancestors); i += 2 {
			nested := element
			if i < len(ancestors) {
				nested = ancestors[i]
			}
			keys = append(keys, keyOf(nested))
		}
	}
	if aasutil.SemanticID(top) != propertyDefID {
		return nil, false, nil
	}

	itf := ancestors[0]
	endpoint := aasutil.Child(aasutil.Children(itf), endpointID, "EndpointMetadata")
	if endpoint == nil {
		return nil, true, fmt.Errorf("interface %s has no EndpointMetadata", aasutil.IDShort(itf))
	}
	em := aasutil.Children(endpoint)
	topChildren := aasutil.Children(top)
	form := aasutil.Children(aasutil.Child(topChildren, "", "forms"))
	if form == nil {
		return nil, true, fmt.Errorf("property %s has no forms", aasutil.IDShort(top))
	}

	p = &Property{
		AIDSubmodelID: submodel.ID(),
		Interface:     aasutil.IDShort(itf),
		Binding:       bindingOf(itf),
		Base:          aasutil.PropertyValue(em, "", "base"),
		Href:          aasutil.PropertyValue(form, "", "href"),
		Method:        aasutil.PropertyValue(form, "", "htv_methodName"),
		ContentType:   aasutil.PropertyValue(form, "", "contentType"),
		Type:          aasutil.PropertyValue(aasutil.Children(element), "", "type"),
		Observable:    xsTrue(aasutil.PropertyValue(topChildren, "", "observable")),
		Keys:          keys,
		Retain:        xsTrue(aasutil.PropertyValue(form, "", "mqv_retain")),
		Const:         aasutil.PropertyValue(aasutil.Children(element), "", "const"),
		Enum:          enumOf(aasutil.Child(aasutil.Children(element), "", "enum")),
		Endpoint:      endpoint,
		Definition:    top,
	}
	if p.Security, p.SecurityTerms, err = securityOf(em, form); err != nil {
		return nil, true, err
	}
	if p.ContentType == "" {
		p.ContentType = aasutil.PropertyValue(em, "", "contentType")
	}
	if r, ok := aasutil.Child(aasutil.Children(element), "", "min_max").(types.IRange); ok {
		p.Min, p.Max = deref(r.Min()), deref(r.Max())
	}
	if p.Method == "" {
		p.Method = "GET"
	}
	switch aasutil.PropertyValue(form, "", "mqv_qos") {
	case "1":
		p.QoS = 1
	case "2":
		p.QoS = 2
	}
	// base is optional in AID 1.2; then the href is absolute.
	if href, err := url.Parse(p.Href); p.Base == "" && err == nil && href.IsAbs() && href.Host != "" {
		p.Base = href.Scheme + "://" + href.Host + "/"
	}
	if (p.Binding == BindingHTTP || p.Binding == BindingMTConnect) && len(aasutil.Children(aasutil.Child(form, "", "htv_headers"))) > 0 {
		return nil, true, fmt.Errorf("htv_headers is not supported yet")
	}
	switch p.Binding {
	case BindingMTConnect:
		p.MTConnectID = aasutil.PropertyValue(form, "", "mtconnect_dataItemId")
		err = p.resolveMTConnect(write)
	case BindingHTTP:
		err = p.resolveHTTP(write)
	case BindingMQTT:
		p.SparkplugMetric = aasutil.PropertyValue(form, "", "sparkplug_metric")
		err = p.resolveMQTT(aasutil.PropertyValue(form, "", "mqv_controlPacket"), write)
	case BindingCAN:
		err = p.resolveCAN(form, submodel, element)
	case BindingENIP:
		err = p.resolveENIP(em, form)
	case BindingS7:
		err = p.resolveS7(em, form)
	case BindingModbus:
		err = p.resolveModbus(em, form, write)
	case BindingOPCUA:
		err = p.resolveOPCUA()
	case BindingBACnet:
		err = p.resolveBACnet(form, write)
	case BindingSNMP:
		err = p.resolveSNMP(em, form, write)
	case BindingIOLink:
		err = p.resolveIOLink(form, ancestors, element, write)
	}
	if err != nil {
		return nil, true, err
	}
	return p, true, nil
}

// resolveMTConnect fixes the request target. The data item ID selects an
// observation in the response and is never part of the URL.
func (p *Property) resolveMTConnect(write bool) error {
	switch {
	case write:
		return fmt.Errorf("MTConnect is read-only")
	case len(p.Keys) > 0 || p.Type != "number" && p.Type != "integer" && p.Type != "boolean" && p.Type != "string":
		return fmt.Errorf("MTConnect requires a top-level scalar property")
	case strings.TrimSpace(p.MTConnectID) == "" || strings.TrimSpace(p.MTConnectID) != p.MTConnectID:
		return fmt.Errorf("MTConnect requires mtconnect_dataItemId without surrounding whitespace")
	case p.Href != "" || p.Method != "GET":
		return fmt.Errorf("MTConnect reads current with GET and no form href")
	}
	u, err := baseURL(p.Base, "http", "https")
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(p.Base, "?#") || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("MTConnect requires an HTTP or HTTPS agent base without credentials, query or fragment")
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return fmt.Errorf("invalid MTConnect agent port")
		}
	}
	p.Href = u.JoinPath("current").String()
	p.ContentType = "application/xml"
	return nil
}

// resolveHTTP resolves the href against the base. The href must stay at the
// base's origin, since the endpoint's credential is bound to that origin.
// Reading a property is a GET, writing it a PUT, POST or PATCH.
func (p *Property) resolveHTTP(write bool) error {
	switch {
	case !write && p.Method != "GET":
		return fmt.Errorf("htv_methodName %s: a property is read with GET", p.Method)
	case write && p.Method != "PUT" && p.Method != "POST" && p.Method != "PATCH":
		return fmt.Errorf("htv_methodName %s: a property is written with PUT, POST or PATCH", p.Method)
	}
	if p.Href == "" { // it would resolve to the base itself
		return fmt.Errorf("the form has no href")
	}
	base, err := baseURL(p.Base, "http", "https")
	if err != nil {
		return err
	}
	href, err := url.Parse(p.Href)
	if err != nil {
		return fmt.Errorf("href %q: %w", p.Href, err)
	}
	resolved := base.ResolveReference(href)
	if secrets.Origin(resolved.String()) != secrets.Origin(base.String()) {
		return fmt.Errorf("href %q leaves the endpoint's base %q", p.Href, p.Base)
	}
	p.Href = resolved.String()
	return nil
}

// resolveMQTT reads the topic from the href. An absolute href must name the
// base's broker. Wildcards are refused: values are delivered by exact topic.
func (p *Property) resolveMQTT(controlPacket string, write bool) error {
	switch {
	case !write && controlPacket != "" && controlPacket != "subscribe":
		return fmt.Errorf("mqv_controlPacket %s: a property is read with subscribe", controlPacket)
	case write && controlPacket != "publish":
		return fmt.Errorf("mqv_controlPacket %q: a property is written with publish", controlPacket)
	}
	topic, err := MQTTTopic(p.Base, p.Href)
	if err != nil {
		return err
	}
	p.Href = topic
	media, _, err := mime.ParseMediaType(p.ContentType)
	if err != nil || media != "application/vnd.sparkplug.b" {
		if p.SparkplugMetric != "" {
			return fmt.Errorf("sparkplug_metric requires contentType application/vnd.sparkplug.b")
		}
		return nil
	}
	verb := "DDATA"
	if write {
		verb = "DCMD"
	}
	parts := strings.Split(topic, "/")
	switch {
	case len(parts) != 5 || parts[0] != "spBv1.0" || parts[2] != verb || parts[1] == "" || parts[3] == "" || parts[4] == "":
		return fmt.Errorf("a Sparkplug B form requires spBv1.0/<group>/%s/<node>/<device>", verb)
	case strings.TrimSpace(p.SparkplugMetric) == "":
		return fmt.Errorf("a Sparkplug B form requires sparkplug_metric")
	case len(p.Keys) > 0 || (p.Type != "boolean" && p.Type != "integer" && p.Type != "number" && p.Type != "string"):
		return fmt.Errorf("a Sparkplug B form requires a top-level boolean, integer, number or string")
	case write && (p.QoS != 0 || p.Retain):
		return fmt.Errorf("a Sparkplug B DCMD requires QoS 0 and retain false")
	}
	return nil
}

// MQTTTopic is the topic an MQTT form's href names under the base.
func MQTTTopic(base, href string) (string, error) {
	u, err := baseURL(base, "mqtt", "tcp", "mqtts")
	if err != nil {
		return "", err
	}
	if t, err := url.Parse(href); err == nil && t.IsAbs() {
		// mqtt and tcp both mean MQTT on port 1883 by default.
		broker := func(u url.URL) string {
			if u.Scheme == "tcp" {
				u.Scheme = "mqtt"
			}
			return secrets.Origin(u.String())
		}
		if broker(*t) != broker(*u) {
			return "", fmt.Errorf("href %q leaves the endpoint's base %q", href, base)
		}
		href = t.Path
	}
	// The href is a path under the base, which for MQTT is the topic: a
	// relative "/a/b" and an absolute "mqtt://broker/a/b" both mean "a/b".
	topic := strings.TrimPrefix(href, "/")
	if topic == "" || strings.ContainsAny(topic, "+#\x00") {
		return "", fmt.Errorf("topic %q must be a topic name without wildcards", topic)
	}
	return topic, nil
}

// MQTTBroker parses the base of an MQTT interface: mqtt:// or tcp://, both
// plain MQTT, with port 1883 if it has none, or mqtts:// with 8883.
func MQTTBroker(base string) (*url.URL, error) {
	u, err := baseURL(base, "mqtt", "tcp", "mqtts")
	if err != nil {
		return nil, err
	}
	if u.Port() == "" {
		port := "1883"
		if u.Scheme == "mqtts" {
			port = "8883"
		}
		u.Host = net.JoinHostPort(u.Hostname(), port)
	}
	return u, nil
}

// CheckTopicFilter checks an MQTT topic filter (MQTT 5.0, 4.7): # only as
// the whole last level, + only as a whole level. Shared ($share, MQTT 5.0
// 4.8.2), queued and exclusive subscriptions (EMQX's $queue and $exclusive)
// are refused: they would take messages from other subscribers.
func CheckTopicFilter(filter string) error {
	if filter == "" || len(filter) > 65535 || !utf8.ValidString(filter) || strings.ContainsRune(filter, 0) {
		return fmt.Errorf("topic filter %q is not a valid filter", filter)
	}
	levels := strings.Split(filter, "/")
	if first := strings.ToLower(levels[0]); first == "$share" || first == "$queue" || first == "$exclusive" {
		return fmt.Errorf("topic filter %q: %s subscriptions would take messages from other subscribers", filter, levels[0])
	}
	for i, level := range levels {
		if strings.Contains(level, "#") && (level != "#" || i != len(levels)-1) ||
			strings.Contains(level, "+") && level != "+" {
			return fmt.Errorf("topic filter %q: # may only be the last level and + only a whole level", filter)
		}
	}
	return nil
}

// baseURL parses the endpoint's base, which must have one of the schemes
// and a host.
func baseURL(base string, schemes ...string) (*url.URL, error) {
	if base == "" {
		return nil, fmt.Errorf("the interface has no base, and the href is not an absolute URL")
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("base %q: %w", base, err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("base %q has no host", base)
	}
	for _, s := range schemes {
		if strings.EqualFold(u.Scheme, s) {
			return u, nil
		}
	}
	return nil, fmt.Errorf("base %q: the scheme %s is not supported yet for this binding", base, u.Scheme)
}

// InterfaceAt reads the interface the target points to, for browsing: its
// binding, base and the security of its EndpointMetadata. For OPC UA, OPCUA
// names the server with that security. It gives ok false if the target is not an AID interface, and an error if it
// is one but can not be browsed.
func InterfaceAt(submodel types.ISubmodel, target aasutil.Target) (p *Property, ok bool, err error) {
	if !IsAID(submodel) {
		return nil, false, nil
	}
	itf, ancestors, err := target.Resolve(submodel)
	if err != nil {
		return nil, false, err
	}
	if len(ancestors) != 0 || aasutil.SemanticID(itf) != interfaceID {
		return nil, false, nil
	}
	if aasutil.SemanticID(submodel) != semanticID12 {
		return nil, true, fmt.Errorf("AID %s is not of version 1.2", submodel.ID())
	}
	endpoint := aasutil.Child(aasutil.Children(itf), endpointID, "EndpointMetadata")
	if endpoint == nil {
		return nil, true, fmt.Errorf("interface %s has no EndpointMetadata", aasutil.IDShort(itf))
	}
	em := aasutil.Children(endpoint)
	p = &Property{
		AIDSubmodelID: submodel.ID(),
		Interface:     aasutil.IDShort(itf),
		Binding:       bindingOf(itf),
		Base:          aasutil.PropertyValue(em, "", "base"),
		Endpoint:      endpoint,
	}
	if p.Base == "" {
		// Unlike for a property, there is no form whose href could name it.
		return nil, true, fmt.Errorf("interface %s has no base in its EndpointMetadata", p.Interface)
	}
	if p.Security, p.SecurityTerms, err = securityOf(em, nil); err != nil {
		return nil, true, err
	}
	switch p.Binding {
	case BindingOPCUA:
		server, err := OPCUAServer(p.Base)
		if err != nil {
			return nil, true, err
		}
		if err := p.opcuaSecurity(server); err != nil {
			return nil, true, err
		}
		p.OPCUA = server
	case BindingMQTT:
		if _, err := MQTTBroker(p.Base); err != nil {
			return nil, true, err
		}
	default:
		return nil, true, fmt.Errorf("interfaces with the %s binding can not be browsed", p.Binding)
	}
	return p, true, nil
}

// enumOf gives the values of an enum, a list or collection of Properties.
func enumOf(e types.ISubmodelElement) []string {
	var values []string
	for _, c := range aasutil.Children(e) {
		if p, ok := c.(types.IProperty); ok && p.Value() != nil {
			values = append(values, *p.Value())
		}
	}
	return values
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func isNamed(e types.ISubmodelElement, semanticID, idShort string) bool {
	return aasutil.SemanticID(e) == semanticID || aasutil.IDShort(e) == idShort
}

// keyOf gives the key of a nested property: its "key", else its idShort.
func keyOf(nested types.ISubmodelElement) string {
	if k := aasutil.PropertyValue(aasutil.Children(nested), "", "key"); k != "" {
		return k
	}
	return aasutil.IDShort(nested)
}

func bindingOf(itf types.ISubmodelElement) string {
	for _, ref := range itf.SupplementalSemanticIDs() {
		if len(ref.Keys()) == 0 {
			continue
		}
		switch v := ref.Keys()[0].Value(); v {
		case "https://eclipse.dev/basyx/datalink/mtconnect":
			return BindingMTConnect
		case bindingHTTPID:
			return BindingHTTP
		case semanticPrefix + "1/2/CAN":
			return BindingCAN
		case bindingMQTTID:
			return BindingMQTT
		case "https://eclipse.dev/basyx/datalink/ethernetip":
			return BindingENIP
		case s7ID:
			return BindingS7
		case bindingModbusID:
			return BindingModbus
		case bindingOPCUAID:
			return BindingOPCUA
		case bacnetID:
			return BindingBACnet
		case bindingSNMPID:
			return BindingSNMP
		case bindingIOLinkID:
			return BindingIOLink
		case "https://www.w3.org/2019/wot/td":
		default:
			return v
		}
	}
	return ""
}

// securityOf gives the schemes that the form's security refers to, or if
// it refers to none EndpointMetadata/security, by name, with their scheme
// from the endpoint's securityDefinitions. In WoT, a form's security
// replaces the endpoint's, and security is required.
func securityOf(endpoint, form []types.ISubmodelElement) (map[string]string, map[string]map[string]string, error) {
	defs := aasutil.Children(aasutil.Child(endpoint, "", "securityDefinitions"))
	names := func(list []types.ISubmodelElement) (names []string) {
		for _, e := range list {
			if ref, ok := e.(types.IReferenceElement); ok && ref.Value() != nil && len(ref.Value().Keys()) > 0 {
				keys := ref.Value().Keys()
				names = append(names, keys[len(keys)-1].Value())
			}
		}
		return names
	}
	// The AID template has a security entry without a reference in each form.
	refs := names(aasutil.Children(aasutil.Child(form, "", "security")))
	if len(refs) == 0 {
		refs = names(aasutil.Children(aasutil.Child(endpoint, "", "security")))
	}
	if len(refs) == 0 {
		return nil, nil, fmt.Errorf("security refers to no security scheme")
	}
	result, terms := map[string]string{}, map[string]map[string]string{}
	for _, name := range refs {
		def := aasutil.Child(defs, "", name)
		if def == nil {
			return nil, nil, fmt.Errorf("security scheme %s is not in securityDefinitions", name)
		}
		result[name] = aasutil.PropertyValue(aasutil.Children(def), "", "scheme")
		terms[name] = map[string]string{}
		for _, e := range aasutil.Children(def) {
			if p, ok := e.(types.IProperty); ok && p.Value() != nil && strings.HasPrefix(aasutil.IDShort(e), "uav_") {
				terms[name][aasutil.IDShort(e)] = *p.Value()
			}
		}
	}
	return result, terms, nil
}
