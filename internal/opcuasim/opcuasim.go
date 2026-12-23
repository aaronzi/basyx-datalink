// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package opcuasim is a minimal OPC UA server for the tests and the demo's
// simulator: string node IDs in namespace 2 whose values can be set, with
// change notifications for subscriptions. It accepts anonymous sessions
// without security, and what the options add; gopcua's server takes any
// user name and password.
package opcuasim

import (
	"context"
	"io"
	"log/slog"
	"net"
	"reflect"
	"strconv"
	"time"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/server"
	"github.com/gopcua/opcua/ua"
)

// Server serves the variables set on it.
type Server struct {
	srv *server.Server
	ns  *server.NodeNameSpace
}

// New starts a server at host and port, such as "localhost" and 4840, with
// gopcua's options, such as further security policies.
func New(ctx context.Context, host string, port int, opts ...server.Option) (*Server, error) {
	return start(ctx, host, port, nil, opts...)
}

func start(ctx context.Context, host string, port int, modify server.Handler, opts ...server.Option) (*Server, error) {
	srv := server.New(append([]server.Option{
		server.EndPoint(host, port),
		server.EnableSecurity("None", ua.MessageSecurityModeNone),
		server.EnableAuthMode(ua.UserTokenTypeAnonymous),
		server.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	}, opts...)...)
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
	if modify != nil {
		srv.RegisterHandler(id.ModifyMonitoredItemsRequest_Encoding_DefaultBinary, modify)
	}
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
		// gopcua's server gives every variable the wrong data type and no
		// value rank; real servers give both.
		dataType, rank := dataTypeOf(value)
		_ = n.SetAttribute(ua.AttributeIDDataType, server.DataValueFromValue(ua.NewNumericNodeID(0, dataType)))
		_ = n.SetAttribute(ua.AttributeIDValueRank, server.DataValueFromValue(rank))
		for _, a := range []ua.AttributeID{ua.AttributeIDAccessLevel, ua.AttributeIDUserAccessLevel} {
			_ = n.SetAttribute(a, server.DataValueFromValue(uint8(ua.AccessLevelTypeCurrentRead)))
		}
		s.ns.Objects().AddRef(n, id.HasComponent, true)
	}
	s.srv.ChangeNotification(nodeID)
}

// Value gives the value of a variable that Set added, such as one a client
// wrote.
func (s *Server) Value(name string) any {
	n := s.ns.Node(ua.NewStringNodeID(s.ns.ID(), name))
	if n == nil {
		return nil
	}
	return n.Value().Value.Value()
}

// MonitoringParameters reports what the client requested for a variable.
// The simulator itself always revises the queue size to one.
func (s *Server) MonitoringParameters(name string) []ua.MonitoringParameters {
	id := ua.NewStringNodeID(s.ns.ID(), name)
	service := s.srv.MonitoredItemService
	service.Mu.Lock()
	defer service.Mu.Unlock()
	var params []ua.MonitoringParameters
	for _, item := range service.Nodes[id.String()] {
		params = append(params, *item.Req.RequestedParameters)
	}
	return params
}

// SetAttribute sets an attribute of a variable that Set added, such as a
// data type other than the one Set gave it, or another access level.
func (s *Server) SetAttribute(name string, attr ua.AttributeID, value any) {
	if n := s.ns.Node(ua.NewStringNodeID(s.ns.ID(), name)); n != nil {
		_ = n.SetAttribute(attr, server.DataValueFromValue(value))
	}
}

// dataTypeOf gives the OPC UA data type and value rank of a Go value.
func dataTypeOf(v any) (uint32, int32) {
	t := reflect.TypeOf(v)
	rank := int32(-1) // scalar
	if t != nil && t.Kind() == reflect.Slice && t.Elem().Kind() != reflect.Uint8 {
		t, rank = t.Elem(), 1
	}
	if t == nil {
		return id.BaseDataType, rank
	}
	switch t {
	case reflect.TypeFor[time.Time]():
		return id.DateTime, rank
	case reflect.TypeFor[[]byte]():
		return id.ByteString, rank
	}
	switch t.Kind() {
	case reflect.Bool:
		return id.Boolean, rank
	case reflect.Int8:
		return id.SByte, rank
	case reflect.Uint8:
		return id.Byte, rank
	case reflect.Int16:
		return id.Int16, rank
	case reflect.Uint16:
		return id.UInt16, rank
	case reflect.Int32:
		return id.Int32, rank
	case reflect.Uint32:
		return id.UInt32, rank
	case reflect.Int64:
		return id.Int64, rank
	case reflect.Uint64:
		return id.UInt64, rank
	case reflect.Float32:
		return id.Float, rank
	case reflect.Float64:
		return id.Double, rank
	case reflect.String:
		return id.String, rank
	}
	return id.BaseDataType, rank
}

// Close stops the server.
func (s *Server) Close() error {
	return s.srv.Close()
}

// NewLocal serves on a free port of 127.0.0.1, for tests, and gives the
// server's host:port. gopcua does not tell the port it listens on, so it
// picks one and tries again if another test took it meanwhile.
func NewLocal(ctx context.Context, opts ...server.Option) (*Server, string, error) {
	return NewLocalWithModify(ctx, nil, opts...)
}

// NewLocalWithModify lets a test handle ModifyMonitoredItems, which
// gopcua's server rejects by default.
func NewLocalWithModify(ctx context.Context, modify server.Handler, opts ...server.Option) (*Server, string, error) {
	var err error
	for range 5 {
		var l net.Listener
		if l, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, "", err
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		var s *Server
		if s, err = start(ctx, "127.0.0.1", port, modify, opts...); err == nil {
			return s, "127.0.0.1:" + strconv.Itoa(port), nil
		}
	}
	return nil, "", err
}
