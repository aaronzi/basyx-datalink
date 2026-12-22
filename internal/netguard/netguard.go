// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package netguard dials connections to assets only to addresses on the
// allowlist. Device addresses come from AAS content, so every connection to
// an asset goes through Guard.DialContext.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
)

// ErrDenied is returned for an address outside the allowlist.
var ErrDenied = errors.New("not on the allowlist")

// Entry is one allowlist entry: a CIDR range (or a single IP address), or a
// host name with optional ports.
type Entry struct {
	Prefix netip.Prefix
	Host   string
	Ports  []int
}

// UnmarshalYAML reads "10.0.0.0/8", "192.168.1.5" or {host: name, ports: [80]}.
func (e *Entry) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		if p, err := netip.ParsePrefix(node.Value); err == nil {
			e.Prefix = p.Masked()
			return nil
		}
		a, err := netip.ParseAddr(node.Value)
		if err != nil {
			return fmt.Errorf("allowlist entry %q is neither a CIDR range nor an IP address", node.Value)
		}
		e.Prefix = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		return nil
	}
	var host struct {
		Host  string `yaml:"host"`
		Ports []int  `yaml:"ports"`
	}
	if err := node.Decode(&host); err != nil {
		return err
	}
	if host.Host == "" {
		return errors.New("allowlist entry without host")
	}
	e.Host, e.Ports = strings.ToLower(strings.TrimSuffix(host.Host, ".")), host.Ports
	return nil
}

// Guard dials through the allowlist.
type Guard struct {
	entries []Entry
	timeout time.Duration
}

// New creates a guard. No entries deny every connection.
func New(entries []Entry) *Guard {
	return &Guard{entries: entries, timeout: 10 * time.Second}
}

// DialContext connects like net.Dialer.DialContext if the address is on the
// allowlist. A host name entry allows the addresses the name resolves to,
// and the connection goes to exactly those; any other host may only resolve
// to addresses in an allowed range, which is checked on the address the
// socket connects to.
func (g *Guard) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("port %q: %w", portText, err)
	}
	if g.hostAllowed(host, port) {
		ctx, cancel := context.WithTimeout(ctx, g.timeout)
		defer cancel()
		deadline, _ := ctx.Deadline() // the caller's, if it is earlier
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		var last error
		for i, a := range addrs {
			// The addresses share the time left, so that a dead one leaves some for the next.
			dialer := net.Dialer{Deadline: time.Now().Add(time.Until(deadline) / time.Duration(len(addrs)-i))}
			conn, err := dialer.DialContext(ctx, network, netip.AddrPortFrom(a.Unmap(), uint16(port)).String())
			if err == nil {
				return conn, nil
			}
			last = err
		}
		return nil, last
	}
	dialer := net.Dialer{Timeout: g.timeout, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !g.addrAllowed(ap.Addr()) {
			return fmt.Errorf("%s: %w", address, ErrDenied)
		}
		return nil
	}}
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil && errors.Is(err, ErrDenied) {
		return nil, fmt.Errorf("%s: %w", address, ErrDenied)
	}
	return conn, err
}

// Dialer gives a net.Dialer for a library that takes one rather than a dial
// function, such as gopcua. It may only dial host and port, which the caller
// gives the library as its only address. It allows what DialContext allows:
// the addresses an allowed host name resolves to, else an allowed range,
// checked on the address the socket connects to.
func (g *Guard) Dialer(host string, port int) *net.Dialer {
	byName := g.hostAllowed(host, port)
	return &net.Dialer{Timeout: g.timeout, ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || int(ap.Port()) != port {
			return fmt.Errorf("%s: %w", address, ErrDenied)
		}
		if g.addrAllowed(ap.Addr()) {
			return nil
		}
		if byName {
			addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return err
			}
			for _, a := range addrs {
				if a.Unmap() == ap.Addr().Unmap() {
					return nil
				}
			}
		}
		return fmt.Errorf("%s: %w", address, ErrDenied)
	}}
}

func (g *Guard) hostAllowed(host string, port int) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, e := range g.entries {
		if e.Host == host && (len(e.Ports) == 0 || slices.Contains(e.Ports, port)) {
			return true
		}
	}
	return false
}

func (g *Guard) addrAllowed(a netip.Addr) bool {
	a = a.Unmap()
	for _, e := range g.entries {
		if e.Prefix.IsValid() && e.Prefix.Contains(a) {
			return true
		}
	}
	return false
}

// Message is err's text without the addresses a name resolved to or the DNS
// server asked, for answers to callers who may know a device only by name.
func Message(err error) string {
	text := err.Error()
	if op := (*net.OpError)(nil); errors.As(err, &op) {
		text = strings.Replace(text, op.Error(), (&net.OpError{Op: op.Op, Net: op.Net, Err: op.Err}).Error(), 1)
	}
	if dns := (*net.DNSError)(nil); errors.As(err, &dns) && dns.Server != "" {
		bare := *dns
		bare.Server = ""
		text = strings.Replace(text, dns.Error(), bare.Error(), 1)
	}
	return text
}
