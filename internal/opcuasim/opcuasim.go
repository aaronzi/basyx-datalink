// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package opcuasim is a minimal OPC UA server for the tests and the demo's
// simulator: string node IDs in namespace 2 whose values can be set, with
// change notifications for subscriptions. It accepts only anonymous
// sessions without security.
package opcuasim

import (
	"context"
	"io"
	"log/slog"
	"net"
	"strconv"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/server"
	"github.com/gopcua/opcua/ua"
)

// Server serves the variables set on it.
type Server struct {
	srv *server.Server
	ns  *server.NodeNameSpace
}

// New starts a server at host and port, such as "localhost" and 4840.
func New(ctx context.Context, host string, port int) (*Server, error) {
	srv := server.New(
		server.EndPoint(host, port),
		server.EnableSecurity("None", ua.MessageSecurityModeNone),
		server.EnableAuthMode(ua.UserTokenTypeAnonymous),
		server.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	)
	s := &Server{srv: srv}
	// Namespace 1 is the server's own, so the variables are in namespace 2,
	// as in the demo's AID.
	server.NewNodeNameSpace(srv, "urn:datalink:opcuasim:server")
	s.ns = server.NewNodeNameSpace(srv, "urn:datalink:opcuasim")
	root, err := srv.Namespace(0)
	if err != nil {
		return nil, err
	}
	root.Objects().AddRef(s.ns.Objects(), id.HasComponent, true)
	if err := srv.Start(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Set sets the value of the variable with the string node ID name, such as
// Device.Temperature for ns=2;s=Device.Temperature, and notifies its
// subscribers.
func (s *Server) Set(name string, value any) {
	nodeID := ua.NewStringNodeID(s.ns.ID(), name)
	dv := server.DataValueFromValue(value)
	if n := s.ns.Node(nodeID); n != nil {
		_ = n.SetAttribute(ua.AttributeIDValue, dv)
	} else {
		n := s.ns.AddNewVariableStringNode(name, value)
		s.ns.Objects().AddRef(n, id.HasComponent, true)
	}
	s.srv.ChangeNotification(nodeID)
}

// Close stops the server.
func (s *Server) Close() error {
	return s.srv.Close()
}

// NewLocal serves on a free port of 127.0.0.1, for tests, and gives the
// server's host:port. gopcua does not tell the port it listens on, so it
// picks one and tries again if another test took it meanwhile.
func NewLocal(ctx context.Context) (*Server, string, error) {
	var err error
	for range 5 {
		var l net.Listener
		if l, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, "", err
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		var s *Server
		if s, err = New(ctx, "127.0.0.1", port); err == nil {
			return s, "127.0.0.1:" + strconv.Itoa(port), nil
		}
	}
	return nil, "", err
}
