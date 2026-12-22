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
		"mqtts://broker.local":     "broker.local:8883",
		"MQTTS://[::1]:1883":       "[::1]:1883",
		"wss://broker.local/mqtt":  "",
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

func TestMQTTTopicKeepsItsBroker(t *testing.T) {
	for _, c := range []struct {
		base, href string
		ok         bool
	}{
		{"mqtts://broker.local", "mqtts://broker.local:8883/a/b", true},
		{"tcp://broker.local", "mqtt://broker.local:1883/a/b", true},
		{"mqtts://broker.local", "mqtt://broker.local:8883/a/b", false},
		{"mqtt://broker.local:8883", "mqtts://broker.local/a/b", false},
		{"mqtts://broker.local", "mqtts://other.local/a/b", false},
	} {
		if topic, err := MQTTTopic(c.base, c.href); (err == nil) != c.ok || c.ok && topic != "a/b" {
			t.Errorf("%s under %s: %q, %v", c.href, c.base, topic, err)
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

func TestSparkplugForm(t *testing.T) {
	const data = "spBv1.0/plant/DDATA/edge/boiler"
	const cmd = "spBv1.0/plant/DCMD/edge/boiler"
	for _, tc := range []struct {
		topic, metric string
		write, retain bool
		qos           byte
		ok            bool
	}{
		{data, "Room/Temp", false, false, 0, true},
		{cmd, "Setpoint", true, false, 0, true},
		{data, " ", false, false, 0, false},
		{cmd, "T", false, false, 0, false},
		{data, "T", true, false, 0, false},
		{cmd, "T", true, true, 0, false},
		{cmd, "T", true, false, 1, false},
		{"spBv1.0/plant/DDATA/edge", "T", false, false, 0, false},
		{"spBv1.0//DDATA/edge/boiler", "T", false, false, 0, false},
		{"spBv1.0/plant/DDATA/+/boiler", "T", false, false, 0, false},
	} {
		p := Property{Base: "mqtt://broker", Href: tc.topic, ContentType: "application/vnd.sparkplug.b", Type: "number", SparkplugMetric: tc.metric, Retain: tc.retain, QoS: tc.qos}
		packet := "subscribe"
		if tc.write {
			packet = "publish"
		}
		if err := p.resolveMQTT(packet, tc.write); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
