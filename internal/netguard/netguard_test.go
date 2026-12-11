// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package netguard

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestDial(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	other := port + 1

	cases := []struct {
		name    string
		yaml    string
		address string
		allowed bool
	}{
		{"empty allowlist", `[]`, "127.0.0.1", false},
		{"range", `["127.0.0.0/8"]`, "127.0.0.1", true},
		{"single address", `["127.0.0.1"]`, "127.0.0.1", true},
		{"other range", `["10.0.0.0/8"]`, "127.0.0.1", false},
		{"name resolving into a range", `["127.0.0.0/8"]`, "localhost", true},
		{"host", `[{host: localhost}]`, "localhost", true},
		{"host and port", `[{host: localhost, ports: [` + strconv.Itoa(port) + `]}]`, "localhost", true},
		{"host and other port", `[{host: localhost, ports: [` + strconv.Itoa(other) + `]}]`, "localhost", false},
		{"host entry does not allow its address", `[{host: localhost}]`, "127.0.0.1", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var entries []Entry
			if err := yaml.Unmarshal([]byte(c.yaml), &entries); err != nil {
				t.Fatal(err)
			}
			address := net.JoinHostPort(c.address, strconv.Itoa(port))
			g := New(entries)
			for name, dial := range map[string]func(context.Context, string, string) (net.Conn, error){
				"DialContext": g.DialContext, "Dialer": g.Dialer(c.address, port).DialContext,
			} {
				conn, err := dial(context.Background(), "tcp", address)
				if conn != nil {
					conn.Close()
				}
				if c.allowed && err != nil {
					t.Fatalf("%s denied: %v", name, err)
				}
				if !c.allowed && !errors.Is(err, ErrDenied) {
					t.Fatalf("%s: got %v, want ErrDenied", name, err)
				}
			}
		})
	}

	// The dialer allows only the port it was made for.
	g := New([]Entry{{Host: "localhost"}})
	if _, err := g.Dialer("localhost", port).DialContext(context.Background(), "tcp", "localhost:"+strconv.Itoa(other)); !errors.Is(err, ErrDenied) {
		t.Errorf("got %v, want ErrDenied", err)
	}
}
