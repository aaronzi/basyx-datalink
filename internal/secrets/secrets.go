// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package secrets binds device credentials to AID security schemes. A
// credential is used only for the AID submodel, interface and scheme it is
// bound to, and only toward the origin the binding names.
package secrets

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// Binding binds a credential to an AID security scheme.
type Binding struct {
	AID       string `yaml:"aid"`
	Interface string `yaml:"interface"`
	Scheme    string `yaml:"scheme"`
	Origin    string `yaml:"origin"`
	Username  Secret `yaml:"username"`
	Password  Secret `yaml:"password"`
	// Key is the key of a psk scheme, such as SNMP's community string,
	// instead of a user name and password.
	Key Secret `yaml:"key"`
}

// Secret is a value from an environment variable, a file, such as a
// mounted Kubernetes secret, or Vault.
type Secret struct {
	Env   string   `yaml:"env"`
	File  string   `yaml:"file"`
	Vault VaultRef `yaml:"vault"`
}

// Set tells whether the secret has a source.
func (s Secret) Set() bool { return s != Secret{} }

// Check tells whether the secret has at most one source, and a whole
// reference into Vault.
func (s Secret) Check() error {
	n := 0
	for _, set := range []bool{s.Env != "", s.File != "", s.Vault != VaultRef{}} {
		if set {
			n++
		}
	}
	if n > 1 {
		return errors.New("needs one of env, file or vault")
	}
	if s.Vault != (VaultRef{}) {
		return CheckVaultRef(s.Vault)
	}
	return nil
}

// Read gives the value. A file's trailing newline is dropped.
func (s Secret) Read() (string, error) {
	switch {
	case s.Vault != VaultRef{}:
		v := vault.Load()
		if v == nil {
			return "", fmt.Errorf("vault is not configured for %s", s.Vault.Path)
		}
		return v.read(s.Vault)
	case s.Env != "":
		v, ok := os.LookupEnv(s.Env)
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", s.Env)
		}
		return v, nil
	case s.File != "":
		b, err := os.ReadFile(s.File)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return "", nil
}

// Store holds the bindings.
type Store []Binding

// Basic gives the user name and password bound to the scheme. base is the
// URL the credential will be sent to; it must have the binding's origin, so
// that whoever edits the AID can not redirect the credential.
func (s Store) Basic(aid, itf, scheme, base string) (username, password string, err error) {
	b, err := s.find(aid, itf, scheme, base)
	if err != nil {
		return "", "", err
	}
	if b.Key.Set() {
		return "", "", fmt.Errorf("the credential for %s %s has a key, not a user name and password", itf, scheme)
	}
	if username, err = b.Username.Read(); err != nil {
		return "", "", err
	}
	if password, err = b.Password.Read(); err != nil {
		return "", "", err
	}
	return username, password, nil
}

// Key gives the key bound to a psk scheme, checked against base as Basic
// does.
func (s Store) Key(aid, itf, scheme, base string) (string, error) {
	b, err := s.find(aid, itf, scheme, base)
	if err != nil {
		return "", err
	}
	if !b.Key.Set() {
		return "", fmt.Errorf("the credential for %s %s has no key", itf, scheme)
	}
	return b.Key.Read()
}

func (s Store) find(aid, itf, scheme, base string) (Binding, error) {
	for _, b := range s {
		if b.AID != aid || b.Interface != itf || b.Scheme != scheme {
			continue
		}
		if Origin(b.Origin) == "" || Origin(b.Origin) != Origin(base) {
			return Binding{}, fmt.Errorf("the credential for %s %s is bound to %s, not to %s", itf, scheme, b.Origin, Origin(base))
		}
		return b, nil
	}
	return Binding{}, fmt.Errorf("no credential is bound to %s of interface %s in %s", scheme, itf, aid)
}

// defaultPorts are left out of origins, so http://h and http://h:80 match.
var defaultPorts = map[string]string{"http": "80", "https": "443", "mqtt": "1883", "mqtts": "8883", "tcp": "1883", "opc.tcp": "4840",
	"enip": "44818", "s7": "102", "modbus+tcp": "502", "modbus": "502", "snmp": "161", "bacnet": "47808"}

// Origin gives scheme://host[:port] in lower case without a default port,
// or "".
func Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if port := u.Port(); port != "" && port == defaultPorts[scheme] {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return scheme + "://" + host
}

// CheckOrigin tells whether the origin of a binding is scheme://host[:port]
// with a scheme DataLink sends credentials over.
func CheckOrigin(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || Origin(raw) == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("origin %q must be scheme://host[:port]", raw)
	}
	if _, ok := defaultPorts[strings.ToLower(u.Scheme)]; !ok {
		return fmt.Errorf("origin %q: the scheme %s is not supported", raw, u.Scheme)
	}
	return nil
}
