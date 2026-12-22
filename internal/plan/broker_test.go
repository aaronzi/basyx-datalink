// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package plan

import (
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// A topic read with TLS and written without is one node, so that the loop
// checks see it, but permissions and credentials keep the two apart.
func TestBrokerNodeWithAndWithoutTLS(t *testing.T) {
	d := func(base, metric string) *aid.Property {
		return &aid.Property{Binding: aid.BindingMQTT, Base: base, Href: "spBv1.0/g/DCMD/n/d", SparkplugMetric: metric}
	}
	for _, metric := range []string{"", "T"} {
		plain := loopNode("", "", d("mqtt://broker.local", metric))
		for base, same := range map[string]bool{
			"mqtts://broker.local": true, "mqtts://broker.local:8883": true, "tcp://broker.local:1883": true,
			"mqtts://broker.local:8884": false, "mqtts://other.local": false, "mqtt://broker.local:8883": false,
		} {
			if got := loopNode("", "", d(base, metric)); (got == plain) != same {
				t.Errorf("%s: %s, without TLS %s", base, got, plain)
			}
		}
	}
	if a, b := DeviceOrigin(d("mqtts://broker.local", "")), DeviceOrigin(d("mqtt://broker.local", "")); a != "mqtts://broker.local" || a == b {
		t.Errorf("origins %s and %s", a, b)
	}
}
