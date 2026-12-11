// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	err := os.WriteFile(path, []byte(`
aas:
  submodelRepository: http://localhost:8081
polling:
  default: 5s
allowlist:
  - 10.20.0.0/16
  - host: broker.local
    ports: [1883]
credentials:
  - aid: urn:aid
    interface: InterfaceHTTP
    scheme: basic_sc
    origin: http://pm-200.local:8080
    username: { env: PM200_USER }
    password: { file: /run/secrets/pm200 }
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATALINK_POLLING_DEFAULT", "7s")
	t.Setenv("DATALINK_LUA_CALLSTACKSIZE", "64")

	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Polling.Default != 7*time.Second || c.Polling.Minimum != 100*time.Millisecond || c.Lua.CallStackSize != 64 {
		t.Fatalf("got %+v", c)
	}
	if len(c.Allowlist) != 2 || c.Allowlist[1].Host != "broker.local" || c.Credentials[0].Password.File != "/run/secrets/pm200" {
		t.Fatalf("got %+v %+v", c.Allowlist, c.Credentials)
	}
}

func TestFeedDefaults(t *testing.T) {
	t.Setenv("DATALINK_AAS_SUBMODELREPOSITORY", "http://basyx:5004")
	t.Setenv("DATALINK_EVENTS_SOURCE", "feed")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Events.Feed.URL != "http://basyx:5004" || c.Events.Feed.Interval != 2*time.Second {
		t.Fatalf("got %+v", c.Events)
	}
}

func TestUnknownSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	if err := os.WriteFile(path, []byte("aas:\n  submodelRepositroy: http://x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("a misspelled setting was accepted")
	}
}

// TestAdminTokenFromEnvironment: the admin token's file can be set from the
// environment, as other scalar settings.
func TestAdminTokenFromEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	if err := os.WriteFile(path, []byte("aas:\n  submodelRepository: http://x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATALINK_ADMIN_TOKEN_FILE", "/run/secrets/admin-token")
	c, err := Load(path)
	if err != nil || c.Admin.Token.File != "/run/secrets/admin-token" || c.Admin.Listen != ":8081" {
		t.Fatalf("%+v, %v", c.Admin, err)
	}
}

func TestInvalidValues(t *testing.T) {
	cases := map[string]string{
		"NaN writes":               "aas:\n  submodelRepository: http://x\n  writes:\n    maxPerSecond: .nan\n",
		"too many writes":          "aas:\n  submodelRepository: http://x\n  writes:\n    maxPerSecond: 2e9\n",
		"origin without a scheme":  "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: \"pm-200.local:8080\", username: { env: U }, password: { env: P } }\n",
		"origin with a path":       "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: \"http://h/api\", username: { env: U }, password: { env: P } }\n",
		"binding without origin":   "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, username: { env: U }, password: { env: P } }\n",
		"unknown event source":     "aas:\n  submodelRepository: http://x\nevents:\n  source: kafka\n",
		"no feed interval":         "aas:\n  submodelRepository: http://x\nevents:\n  source: feed\n  feed:\n    interval: 0s\n",
		"admin token env and file": "aas:\n  submodelRepository: http://x\nadmin:\n  token: { env: T, file: /f }\n",
		"secret from env and file": "aas:\n  submodelRepository: http://x\ncredentials:\n  - { aid: a, interface: i, scheme: s, origin: http://h, username: { env: U, file: /f }, password: { env: P } }\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "datalink.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
