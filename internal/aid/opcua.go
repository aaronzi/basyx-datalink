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
	if err := CheckNodeID(id); err != nil {
		return fmt.Errorf("href %q: %w", p.Href, err)
	}
	server := target
	if href.Host == "" && strings.TrimSuffix(href.Path, "/") == "" {
		server = base // the binding's /?id= is a separator
	}
	p.OPCUA = &OPCUA{Endpoint: opcuaEndpoint(*server), Host: host, NodeID: id}
	return nil
}

// CheckNodeID refuses a node ID DataLink can not read.
func CheckNodeID(id string) error {
	if strings.HasPrefix(id, "nsu=") {
		return fmt.Errorf("namespace URIs (nsu=) are not supported yet; use ns=")
	}
	if _, err := ua.ParseNodeID(id); err != nil {
		return fmt.Errorf("node ID %q: %w", id, err)
	}
	return nil
}

// OPCUAServer gives the endpoint of an OPC UA base URL, for browsing.
func OPCUAServer(base string) (*OPCUA, error) {
	u, err := baseURL(base, "opc.tcp")
	if err != nil {
		return nil, err
	}
	return &OPCUA{Endpoint: opcuaEndpoint(*u), Host: opcuaHost(u)}, nil
}

// opcuaEndpoint is the URL gopcua connects to, and the key of the pool's
// session: with the default port, without user info, query, fragment or a
// trailing /.
func opcuaEndpoint(u url.URL) string {
	u.Host, u.User, u.RawQuery, u.Fragment = opcuaHost(&u), nil, "", ""
	u.Path, u.RawPath = strings.TrimSuffix(u.Path, "/"), strings.TrimSuffix(u.RawPath, "/")
	return u.String()
}

// opcuaHost gives host:port with the default port 4840, in lower case.
func opcuaHost(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "4840"
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}
