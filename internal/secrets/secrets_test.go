// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package secrets

import "testing"

func TestBasic(t *testing.T) {
	t.Setenv("TEST_USER", "meter")
	t.Setenv("TEST_PASSWORD", "secret")
	store := Store{{
		AID: "urn:aid", Interface: "InterfaceHTTP", Scheme: "basic_sc", Origin: "http://PM-200.local:8080",
		Username: Secret{Env: "TEST_USER"}, Password: Secret{Env: "TEST_PASSWORD"},
	}}

	user, password, err := store.Basic("urn:aid", "InterfaceHTTP", "basic_sc", "http://pm-200.local:8080/api/")
	if err != nil || user != "meter" || password != "secret" {
		t.Fatalf("got %q %q %v", user, password, err)
	}
	for _, base := range []string{"http://attacker.example:8080/api/", "https://pm-200.local:8080/api/", "http://pm-200.local/api/"} {
		if _, _, err := store.Basic("urn:aid", "InterfaceHTTP", "basic_sc", base); err == nil {
			t.Errorf("%s: the credential was given to another origin", base)
		}
	}
	if _, _, err := store.Basic("urn:other", "InterfaceHTTP", "basic_sc", "http://pm-200.local:8080/"); err == nil {
		t.Error("the credential was given to another AID")
	}
}

func TestKey(t *testing.T) {
	t.Setenv("TEST_COMMUNITY", "plant-ro")
	store := Store{
		{AID: "urn:aid", Interface: "InterfaceSNMP", Scheme: "psk_sc", Origin: "snmp://switch.local", Key: Secret{Env: "TEST_COMMUNITY"}},
		{AID: "urn:aid", Interface: "InterfaceSNMP", Scheme: "basic_sc", Origin: "snmp://switch.local", Username: Secret{Env: "TEST_COMMUNITY"}},
	}
	if key, err := store.Key("urn:aid", "InterfaceSNMP", "psk_sc", "snmp://switch.local:161/1.3.6.1.2.1.1.5.0"); err != nil || key != "plant-ro" {
		t.Fatalf("got %q %v", key, err)
	}
	if _, err := store.Key("urn:aid", "InterfaceSNMP", "psk_sc", "snmp://other.local/1.3.6.1.2.1.1.5.0"); err == nil {
		t.Error("the key was given to another origin")
	}
	if _, err := store.Key("urn:aid", "InterfaceSNMP", "basic_sc", "snmp://switch.local/1.3"); err == nil {
		t.Error("a binding without a key gave one")
	}
	if _, _, err := store.Basic("urn:aid", "InterfaceSNMP", "psk_sc", "snmp://switch.local/1.3"); err == nil {
		t.Error("a binding with a key gave an empty user name and password")
	}
}

func TestDefaultPorts(t *testing.T) {
	for a, b := range map[string]string{
		"http://h":         "http://h:80/api",
		"https://H:443":    "https://h/",
		"mqtt://broker":    "mqtt://broker:1883",
		"opc.tcp://pm-200": "opc.tcp://PM-200:4840/ua",
		"http://[::1]:80/": "http://[::1]",
		"snmp://switch":    "snmp://switch:161/1.3.6.1.2.1.1.5.0",
	} {
		if Origin(a) != Origin(b) {
			t.Errorf("%s and %s differ: %s, %s", a, b, Origin(a), Origin(b))
		}
	}
	if CheckOrigin("opc.tcp://pm-200:4841") != nil {
		t.Error("an OPC UA origin is refused")
	}
	if Origin("http://h:8080") == Origin("http://h") {
		t.Error("another port matches")
	}
	for _, bad := range []string{"pm-200.local:8080", "http://h/api", "ftp://h", "http://u:p@h"} {
		if CheckOrigin(bad) == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
