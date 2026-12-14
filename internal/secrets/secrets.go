// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package secrets binds device credentials to AID security schemes. A
// credential is used only for the AID submodel, interface and scheme it is
// bound to, and only toward the origin the binding names.
package secrets

import (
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
}

// Secret is a value from an environment variable or a file.
type Secret struct {
	Env  string `yaml:"env"`
	File string `yaml:"file"`
}

// Read gives the value. A file's trailing newline is dropped.
func (s Secret) Read() (string, error) {
	switch {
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
	for _, b := range s {
		if b.AID != aid || b.Interface != itf || b.Scheme != scheme {
			continue
		}
		if Origin(b.Origin) == "" || Origin(b.Origin) != Origin(base) {
			return "", "", fmt.Errorf("the credential for %s %s is bound to %s, not to %s", itf, scheme, b.Origin, Origin(base))
		}
		if username, err = b.Username.Read(); err != nil {
			return "", "", err
		}
		if password, err = b.Password.Read(); err != nil {
			return "", "", err
		}
		return username, password, nil
	}
	return "", "", fmt.Errorf("no credential is bound to %s of interface %s in %s", scheme, itf, aid)
}

// defaultPorts are left out of origins, so http://h and http://h:80 match.
var defaultPorts = map[string]string{"http": "80", "https": "443", "mqtt": "1883", "tcp": "1883", "opc.tcp": "4840"}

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
