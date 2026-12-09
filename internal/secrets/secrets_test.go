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
