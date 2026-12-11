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
