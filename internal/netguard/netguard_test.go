// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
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

// TestMessage: answers name what failed, but not the address a name resolved
// to or the DNS server asked.
func TestMessage(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	_, refused := net.Dial("tcp", addr)
	if refused == nil {
		t.Skip("something listens on the closed port again")
	}
	notFound := &net.DNSError{Err: "no such host", Name: "pm-200.local", Server: "10.0.0.53:53", IsNotFound: true}
	for _, c := range []struct {
		err       error
		want      string
		addresses []string
	}{
		{fmt.Errorf("opcua: %w", refused), "opcua: dial tcp: connect: connection refused", []string{"127.0.0.1"}},
		{fmt.Errorf("read: %w", &net.OpError{Op: "dial", Net: "tcp", Err: notFound}), "read: dial tcp: lookup pm-200.local: no such host", []string{"10.0.0.53"}},
		{notFound, "lookup pm-200.local: no such host", []string{"10.0.0.53"}},
		{errors.New("bad status"), "bad status", nil},
	} {
		got := Message(c.err)
		if got != c.want {
			t.Errorf("%v: got %q, want %q", c.err, got, c.want)
		}
		for _, a := range c.addresses {
			if strings.Contains(got, a) {
				t.Errorf("%q has %s", got, a)
			}
		}
	}
}
