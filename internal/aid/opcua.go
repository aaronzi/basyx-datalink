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
	// Policy is the security policy URI and Mode the message security mode
	// of the channel; both empty for policy None.
	Policy string
	Mode   ua.MessageSecurityMode
	// Login names the credential binding of a user name login; nil for an
	// anonymous session.
	Login *Login
}

// Login names a credential binding.
type Login struct {
	AID, Interface, Scheme string
}

// Key tells sessions apart: the same server with other security or another
// login gets a session of its own.
func (o *OPCUA) Key() string {
	k := fmt.Sprintf("%s\x00%s\x00%d", o.Endpoint, o.Policy, o.Mode)
	if o.Login != nil {
		k += "\x00" + o.Login.AID + "\x00" + o.Login.Interface + "\x00" + o.Login.Scheme
	}
	return k
}

// opcuaPolicies are the security policies DataLink connects with, by their
// lower-case name. Basic128Rsa15 and Basic256 are deprecated.
var opcuaPolicies = map[string]string{
	"basic256sha256":        ua.SecurityPolicyURIBasic256Sha256,
	"aes128_sha256_rsaoaep": ua.SecurityPolicyURIAes128Sha256RsaOaep,
	"aes256_sha256_rsapss":  ua.SecurityPolicyURIAes256Sha256RsaPss,
}

// uavValue gives a term's value in lower case without the uav: prefix.
func uavValue(v string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "uav:")
}

// opcuaSecurity reads the channel security and the login from the
// uav_channelsec and uav_authentication schemes of the OPC UA binding.
func (p *Property) opcuaSecurity(o *OPCUA) error {
	channel, login := "", ""
	for name, scheme := range p.Security {
		switch scheme {
		case "nosec":
		case "uav_channelsec":
			if channel != "" {
				return fmt.Errorf("security schemes %s and %s both set the channel security", min(name, channel), max(name, channel))
			}
			channel = name
		case "uav_authentication":
			if login != "" {
				return fmt.Errorf("security schemes %s and %s both set the login", min(name, login), max(name, login))
			}
			login = name
		default:
			return fmt.Errorf("security scheme %s (%s) is not supported for OPC UA", name, scheme)
		}
	}
	if channel != "" {
		terms := p.SecurityTerms[channel]
		mode := uavValue(terms["uav_securityMode"])
		policy := uavValue(strings.TrimPrefix(terms["uav_securityPolicy"], ua.SecurityPolicyURIPrefix))
		switch {
		case mode == "none" && (policy == "none" || policy == ""):
		case mode == "none":
			return fmt.Errorf("security scheme %s: uav_securityMode None needs uav_securityPolicy None", channel)
		case mode != "sign" && mode != "signandencrypt":
			return fmt.Errorf("security scheme %s: uav_securityMode %q is not None, Sign or SignAndEncrypt", channel, terms["uav_securityMode"])
		case opcuaPolicies[policy] == "":
			return fmt.Errorf("security scheme %s: uav_securityPolicy %q is not Basic256Sha256, Aes128_Sha256_RsaOaep or Aes256_Sha256_RsaPss", channel, terms["uav_securityPolicy"])
		case mode == "sign":
			o.Policy, o.Mode = opcuaPolicies[policy], ua.MessageSecurityModeSign
		default:
			o.Policy, o.Mode = opcuaPolicies[policy], ua.MessageSecurityModeSignAndEncrypt
		}
	}
	if login != "" {
		switch token := p.SecurityTerms[login]["uav_userIdentityToken"]; uavValue(token) {
		case "anonymous":
		case "username":
			// shortcut: a server may encrypt the password itself on a
			// channel that does not; such logins are refused until someone
			// needs them.
			if o.Mode != ua.MessageSecurityModeSignAndEncrypt {
				return fmt.Errorf("security scheme %s: a user name login needs a channel with uav_securityMode SignAndEncrypt, so that the password is not sent in clear", login)
			}
			o.Login = &Login{AID: p.AIDSubmodelID, Interface: p.Interface, Scheme: login}
		case "certificate", "x509", "issuedtoken", "issued":
			return fmt.Errorf("security scheme %s: the login %s is not supported yet", login, token)
		default:
			return fmt.Errorf("security scheme %s: uav_userIdentityToken %q is not anonymous, username, certificate or issuedtoken", login, token)
		}
	}
	return nil
}

// resolveOPCUA reads the node ID from the href's id parameter, as in the
// OPC UA binding (?id=ns=2;s=Device.Temperature). The href must stay at the
// base's server. A relative href keeps the base's path as the endpoint.
func (p *Property) resolveOPCUA() error {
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
	o := &OPCUA{Endpoint: opcuaEndpoint(*server), Host: host, NodeID: id}
	if err := p.opcuaSecurity(o); err != nil {
		return err
	}
	p.OPCUA = o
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
