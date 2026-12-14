// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"strings"
	"testing"
)

// TestOPCUAServer: browsing and plans name a server the same way, so that
// browsing finds a plan's session.
func TestOPCUAServer(t *testing.T) {
	for _, base := range []string{"opc.tcp://PM-200.local", "opc.tcp://pm-200.local:4840/", "opc.tcp://u:p@pm-200.local/ua/?x=1#f", "opc.tcp://pm-200.local/a%2Fb"} {
		server, err := OPCUAServer(base)
		p := &Property{Base: base, Href: "?id=i=2258", Security: map[string]string{"nosec_sc": "nosec"}}
		if err != nil || p.resolveOPCUA() != nil || *server != (OPCUA{Endpoint: p.OPCUA.Endpoint, Host: p.OPCUA.Host}) || strings.Contains(server.Endpoint, "@") {
			t.Errorf("%s: %+v, %+v, %v", base, server, p.OPCUA, err)
		}
	}
}

func TestResolveOPCUA(t *testing.T) {
	cases := []struct {
		base, href string
		keys       []string
		endpoint   string // or the error
		node       string
	}{
		{"opc.tcp://h", "?id=ns=2;s=a+b", nil, "opc.tcp://h:4840", "ns=2;s=a+b"},
		{"opc.tcp://h", "?id=ns=2;s=Tank%231", nil, "opc.tcp://h:4840", "ns=2;s=Tank#1"},
		{"opc.tcp://h", "?id=ns%3D2%3Bs%3DT", nil, "opc.tcp://h:4840", "ns=2;s=T"},
		{"opc.tcp://H:4840/ua", "/?id=i=2258", nil, "opc.tcp://h:4840/ua", "i=2258"},
		{"opc.tcp://h:4840/ua/", "?id=i=2258", nil, "opc.tcp://h:4840/ua", "i=2258"},
		{"opc.tcp://h", "opc.tcp://h:4840/ua/?id=i=2258", nil, "opc.tcp://h:4840/ua", "i=2258"},
		{"opc.tcp://h", "?id=ns=2;s=Tank#1", nil, "has a fragment", ""},
		{"opc.tcp://h", "?id=ns=2;s=In&Out", nil, "parameters other than id", ""},
		{"opc.tcp://h", "?id=i=1&id=i=2", nil, "parameters other than id", ""},
		{"opc.tcp://h", "?id=nsu=urn:plant;s=T", nil, "(nsu=) are not supported yet", ""},
		{"opc.tcp://h", "?id=i=2258", []string{"state"}, "nested properties", ""},
		{"opc.tcp://h", "opc.tcp://h:4841?id=i=2258", nil, "leaves the endpoint's base", ""},
	}
	for _, c := range cases {
		p := &Property{Base: c.base, Href: c.href, Keys: c.keys, Security: map[string]string{"nosec_sc": "nosec"}}
		err := p.resolveOPCUA()
		if c.node == "" {
			if err == nil || !strings.Contains(err.Error(), c.endpoint) {
				t.Errorf("%s %s: got %v, want %q", c.base, c.href, err, c.endpoint)
			}
			continue
		}
		if err != nil || p.OPCUA.Endpoint != c.endpoint || p.OPCUA.NodeID != c.node {
			t.Errorf("%s %s: got %+v, %v", c.base, c.href, p.OPCUA, err)
		}
	}
}

func TestOPCUASecurity(t *testing.T) {
	channel := func(mode, policy string) map[string]string {
		return map[string]string{"uav_securityMode": mode, "uav_securityPolicy": policy}
	}
	login := func(token string) map[string]string { return map[string]string{"uav_userIdentityToken": token} }
	cases := []struct {
		name     string
		security map[string]string
		terms    map[string]map[string]string
		want     string // Key's suffix after the endpoint, or the error
	}{
		{"nosec", map[string]string{"nosec_sc": "nosec"}, nil, "\x00\x000"},
		{"channel", map[string]string{"channel_sc": "uav_channelsec"}, map[string]map[string]string{"channel_sc": channel("SignAndEncrypt", "Basic256Sha256")},
			"\x00http://opcfoundation.org/UA/SecurityPolicy#Basic256Sha256\x003"},
		{"channel in other spellings", map[string]string{"channel_sc": "uav_channelsec"}, map[string]map[string]string{"channel_sc": channel("uav:sign", "http://opcfoundation.org/UA/SecurityPolicy#Aes128_Sha256_RsaOaep")},
			"\x00http://opcfoundation.org/UA/SecurityPolicy#Aes128_Sha256_RsaOaep\x002"},
		{"channel None", map[string]string{"channel_sc": "uav_channelsec"}, map[string]map[string]string{"channel_sc": channel("None", "None")}, "\x00\x000"},
		{"login", map[string]string{"channel_sc": "uav_channelsec", "login_sc": "uav_authentication"},
			map[string]map[string]string{"channel_sc": channel("SignAndEncrypt", "Aes256_Sha256_RsaPss"), "login_sc": login("UserName")},
			"\x00http://opcfoundation.org/UA/SecurityPolicy#Aes256_Sha256_RsaPss\x003\x00urn:aid\x00InterfaceOPCUA\x00login_sc"},
		{"anonymous login", map[string]string{"login_sc": "uav_authentication"}, map[string]map[string]string{"login_sc": login("anonymous")}, "\x00\x000"},
		{"basic", map[string]string{"basic_sc": "basic"}, nil, "security scheme basic_sc (basic) is not supported for OPC UA"},
		{"mode None with a policy", map[string]string{"channel_sc": "uav_channelsec"}, map[string]map[string]string{"channel_sc": channel("None", "Basic256Sha256")}, "needs uav_securityPolicy None"},
		{"unknown mode", map[string]string{"channel_sc": "uav_channelsec"}, map[string]map[string]string{"channel_sc": channel("Encrypt", "Basic256Sha256")}, "uav_securityMode \"Encrypt\""},
		{"deprecated policy", map[string]string{"channel_sc": "uav_channelsec"}, map[string]map[string]string{"channel_sc": channel("Sign", "Basic128Rsa15")}, "uav_securityPolicy \"Basic128Rsa15\""},
		{"two channels", map[string]string{"a_sc": "uav_channelsec", "b_sc": "uav_channelsec"}, map[string]map[string]string{"a_sc": channel("Sign", "Basic256Sha256"), "b_sc": channel("Sign", "Basic256Sha256")},
			"security schemes a_sc and b_sc both set the channel security"},
		{"login without a channel", map[string]string{"login_sc": "uav_authentication"}, map[string]map[string]string{"login_sc": login("username")}, "needs a channel with uav_securityMode SignAndEncrypt"},
		{"certificate login", map[string]string{"login_sc": "uav_authentication"}, map[string]map[string]string{"login_sc": login("certificate")}, "the login certificate is not supported yet"},
		{"unknown login", map[string]string{"login_sc": "uav_authentication"}, map[string]map[string]string{"login_sc": login("")}, "uav_userIdentityToken \"\" is not"},
	}
	for _, c := range cases {
		p := &Property{AIDSubmodelID: "urn:aid", Interface: "InterfaceOPCUA", Base: "opc.tcp://h", Href: "?id=i=2258", Security: c.security, SecurityTerms: c.terms}
		err := p.resolveOPCUA()
		switch {
		case err != nil:
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: %v, want %q", c.name, err, c.want)
			}
		case p.OPCUA.Key() != "opc.tcp://h:4840"+c.want:
			t.Errorf("%s: key %q, want %q", c.name, strings.TrimPrefix(p.OPCUA.Key(), "opc.tcp://h:4840"), c.want)
		}
	}
}
