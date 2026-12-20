// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import "testing"

func TestMTConnectAddress(t *testing.T) {
	valid := Property{Base: "https://agent.example:5000", MTConnectID: "S1", Type: "number", Method: "GET"}
	p := valid
	if err := p.resolveMTConnect(false); err != nil || p.Href != valid.Base+"/current" {
		t.Fatal(p.Href, err)
	}
	for _, base := range []string{"", "mqtt://agent", "http://agent:0", "http://agent:65536", "http://user:pw@agent", "http://agent?x", "https://agent/#probe"} {
		p = valid
		p.Base = base
		if p.resolveMTConnect(false) == nil {
			t.Errorf("accepted base %q", base)
		}
	}
	for _, edit := range []func(*Property){
		func(p *Property) { p.MTConnectID = "" },
		func(p *Property) { p.MTConnectID = " S1" },
		func(p *Property) { p.Keys = []string{"child"} },
		func(p *Property) { p.Type = "array" },
		func(p *Property) { p.Href = "/other" },
		func(p *Property) { p.Method = "POST" },
	} {
		p = valid
		edit(&p)
		if p.resolveMTConnect(false) == nil {
			t.Errorf("accepted invalid property %+v", p)
		}
	}
}
