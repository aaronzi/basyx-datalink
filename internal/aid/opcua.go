// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/gopcua/opcua/ua"
)

// OPCUA is what reading a property over OPC UA needs.
type OPCUA struct {
	Endpoint string // the server's endpoint URL, such as opc.tcp://pm-200.local:4840
	Host     string // host:port to dial
	NodeID   string // such as ns=2;s=Device.Temperature
}

// resolveOPCUA reads the node ID from the href's id parameter, as in the
// OPC UA binding (?id=ns=2;s=Device.Temperature). The href must stay at the
// base's server. A relative href keeps the base's path as the endpoint.
func (p *Property) resolveOPCUA() error {
	for name, scheme := range p.Security {
		if scheme != "nosec" {
			return fmt.Errorf("security scheme %s (%s): OPC UA security is not supported yet", name, scheme)
		}
	}
	if len(p.Keys) > 0 {
		return fmt.Errorf("nested properties are not supported yet for OPC UA")
	}
	base, err := baseURL(p.Base, "opc.tcp")
	if err != nil {
		return err
	}
	if p.Href == "" {
		return fmt.Errorf("the form has no href")
	}
	href, err := url.Parse(p.Href)
	if err != nil {
		return fmt.Errorf("href %q: %w", p.Href, err)
	}
	if href.Fragment != "" || strings.HasSuffix(p.Href, "#") {
		return fmt.Errorf("href %q has a fragment; encode # in the node ID as %%23", p.Href)
	}
	target := base.ResolveReference(href)
	host := opcuaHost(target)
	if host != opcuaHost(base) || !strings.EqualFold(target.Scheme, base.Scheme) {
		return fmt.Errorf("href %q leaves the endpoint's base %q", p.Href, p.Base)
	}
	p.Href = target.String()
	// Not url.Query: a node ID has semicolons, which it drops, and a + in a
	// node ID is a +, as in Studio.
	raw, ok := strings.CutPrefix(target.RawQuery, "id=")
	if !ok || raw == "" {
		return fmt.Errorf("href %q has no node ID (?id=…); uav_browsePath alone is not supported yet", p.Href)
	}
	if strings.Contains(raw, "&") {
		return fmt.Errorf("href %q has parameters other than id; encode & in the node ID as %%26", p.Href)
	}
	id, err := url.PathUnescape(raw)
	if err != nil {
		return fmt.Errorf("href %q: %w", p.Href, err)
	}
	if strings.HasPrefix(id, "nsu=") {
		return fmt.Errorf("href %q: namespace URIs (nsu=) are not supported yet; use ns=", p.Href)
	}
	if _, err := ua.ParseNodeID(id); err != nil {
		return fmt.Errorf("href %q: node ID %q: %w", p.Href, id, err)
	}
	endpoint := *target
	if href.Host == "" && strings.TrimSuffix(href.Path, "/") == "" {
		endpoint.Path, endpoint.RawPath = base.Path, base.RawPath // the binding's /?id= is a separator
	}
	endpoint.Host, endpoint.RawQuery, endpoint.Fragment = host, "", ""
	endpoint.Path, endpoint.RawPath = strings.TrimSuffix(endpoint.Path, "/"), strings.TrimSuffix(endpoint.RawPath, "/")
	p.OPCUA = &OPCUA{Endpoint: endpoint.String(), Host: host, NodeID: id}
	return nil
}

// opcuaHost gives host:port with the default port 4840, in lower case.
func opcuaHost(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "4840"
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}
