// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import "testing"

func TestMQTTBroker(t *testing.T) {
	for base, want := range map[string]string{
		"mqtt://broker.local":      "broker.local:1883",
		"tcp://broker.local:1884/": "broker.local:1884",
		"MQTT://[::1]":             "[::1]:1883",
		"mqtts://broker.local":     "", // TLS toward devices is not supported yet
		"mqtt:///":                 "",
	} {
		u, err := MQTTBroker(base)
		if want == "" {
			if err == nil {
				t.Errorf("%s: no error", base)
			}
			continue
		}
		if err != nil || u.Host != want {
			t.Errorf("%s: %v %v", base, u, err)
		}
	}
}

func TestCheckTopicFilter(t *testing.T) {
	for filter, ok := range map[string]bool{
		"#": true, "pm200/#": true, "+/power": true, "pm200/+/power": true, "/": true, "pm200/power": true,
		"$SYS/#": true, "$share/historian/#": false, "$queue/pm200/#": false, "$exclusive/pm200/power": false,
		"": false, "pm200#": false, "#/power": false, "pm200/+x": false, "pm+": false, "a\x00b": false, "\xff": false,
	} {
		if err := CheckTopicFilter(filter); (err == nil) != ok {
			t.Errorf("%q: %v", filter, err)
		}
	}
}
