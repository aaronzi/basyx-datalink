// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// maxBrowse is the most nodes one browse lists, and browsePage how many it
// asks the server for at a time. Variables for tests.
var maxBrowse, browsePage = 1000, 1000

// readChunk is the most attributes one read asks for: servers limit the
// operations per request (MaxNodesPerRead), and refuse a larger read whole.
// A variable for tests.
var readChunk = 100

// ErrUnknownNode is the error for a node the server does not have.
var ErrUnknownNode = errors.New("the server has no such node")

// Node is a node of an OPC UA server, as browsing lists it.
type Node struct {
	NodeID      string `json:"nodeId"`
	Href        string `json:"href"`                 // for the AID form, such as ?id=ns=2;s=Device.Temperature
	BrowseName  string `json:"browseName"`           // such as 2:Temperature
	BrowsePath  string `json:"browsePath,omitempty"` // for uav_browsePath, if the parent's is known
	DisplayName string `json:"displayName"`          //
	NodeClass   string `json:"nodeClass"`            // Object or Variable
	DataType    string `json:"dataType,omitempty"`   // of a variable, such as Double
	Type        string `json:"type,omitempty"`       // the AID type of a readable variable whose values DataLink reads
	Readable    *bool  `json:"readable,omitempty"`   // a variable's current value can be read
	Writable    *bool  `json:"writable,omitempty"`   // and written, for the browse's session
}

// BrowseOPCUA lists the objects and variables below the node, one level
// deep, at most 1000; truncated says there are more. path is the node's
// browse path, from which the nodes get theirs; empty if not known. It uses
// a plan's session with the server's security and login if there is one, else a
// session of its own that it closes, so that browsing adds no sessions to
// the pool.
func (p *Pool) BrowseOPCUA(ctx context.Context, server *aid.OPCUA, node, path string) (nodes []Node, truncated bool, err error) {
	parent, err := ua.ParseNodeID(node)
	if err != nil {
		return nil, false, fmt.Errorf("node ID %q: %w", node, err)
	}
	p.mu.Lock()
	s := p.opcua[server.Key()]
	p.mu.Unlock()
	var c *opcua.Client
	if s != nil {
		s.mu.Lock()
		c = s.client
		s.mu.Unlock()
	}
	if c == nil {
		once, err := p.newOPCUASession(server)
		if err != nil {
			return nil, false, err
		}
		if c, err = once.connect(ctx); err != nil {
			return nil, false, err
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = c.Close(ctx)
		}()
	}

	refs, truncated, err := browseAll(ctx, c, parent)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %s: %w", server.Endpoint, node, err)
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		// A node on another server, or named by its namespace URI, which
		// DataLink can not read yet.
		if ref.NodeID == nil || ref.NodeID.ServerIndex != 0 || ref.NodeID.NamespaceURI != "" {
			continue
		}
		n := Node{NodeID: ref.NodeID.NodeID.String(), NodeClass: strings.TrimPrefix(ref.NodeClass.String(), "NodeClass")}
		if seen[n.NodeID] {
			continue // reached through two references
		}
		if len(nodes) == maxBrowse {
			truncated = true
			break
		}
		seen[n.NodeID] = true
		n.Href = "?id=" + hrefEscape(n.NodeID)
		if ref.BrowseName != nil {
			n.BrowseName = fmt.Sprintf("%d:%s", ref.BrowseName.NamespaceIndex, ref.BrowseName.Name)
			if path != "" {
				n.BrowsePath = strings.TrimSuffix(path, "/") + "/" + pathElement(ref.BrowseName)
			}
		}
		if ref.DisplayName != nil {
			n.DisplayName = ref.DisplayName.Text
		}
		nodes = append(nodes, n)
	}
	describeVariables(ctx, c, nodes)
	return nodes, truncated, nil
}

// browseAll gives the references below the node, following continuation
// points up to maxBrowse.
func browseAll(ctx context.Context, c *opcua.Client, node *ua.NodeID) ([]*ua.ReferenceDescription, bool, error) {
	resp, err := c.Browse(ctx, &ua.BrowseRequest{
		RequestedMaxReferencesPerNode: uint32(browsePage),
		NodesToBrowse: []*ua.BrowseDescription{{
			NodeID:          node,
			BrowseDirection: ua.BrowseDirectionForward,
			ReferenceTypeID: ua.NewNumericNodeID(0, id.HierarchicalReferences),
			IncludeSubtypes: true,
			NodeClassMask:   uint32(ua.NodeClassObject | ua.NodeClassVariable),
			ResultMask:      uint32(ua.BrowseResultMaskAll),
		}},
	})
	if err != nil {
		return nil, false, err
	}
	var refs []*ua.ReferenceDescription
	results := resp.Results
	for {
		if len(results) != 1 {
			return nil, false, fmt.Errorf("%d results for one node", len(results))
		}
		r := results[0]
		switch {
		case r.StatusCode == ua.StatusBadNodeIDUnknown:
			return nil, false, ErrUnknownNode
		case r.StatusCode != ua.StatusOK:
			return nil, false, r.StatusCode
		}
		refs = append(refs, r.References...)
		if len(r.ContinuationPoint) == 0 {
			return refs, false, nil
		}
		// A server may page a list it could give whole, so the rest is
		// asked for until there is enough.
		enough := len(refs) >= maxBrowse
		next, err := c.BrowseNext(ctx, &ua.BrowseNextRequest{ReleaseContinuationPoints: enough, ContinuationPoints: [][]byte{r.ContinuationPoint}})
		if enough {
			return refs, true, nil
		}
		if err != nil {
			return nil, false, err
		}
		results = next.Results
	}
}

// describeVariables adds the data type, AID type and access of each variable. What
// it can not read stays empty: the list is useful without it.
func describeVariables(ctx context.Context, c *opcua.Client, nodes []Node) {
	var vars []int
	var ops []*ua.ReadValueID
	for i, n := range nodes {
		if n.NodeClass != "Variable" {
			continue
		}
		v := ua.MustParseNodeID(n.NodeID)
		vars = append(vars, i)
		ops = append(ops,
			&ua.ReadValueID{NodeID: v, AttributeID: ua.AttributeIDDataType},
			&ua.ReadValueID{NodeID: v, AttributeID: ua.AttributeIDValueRank},
			&ua.ReadValueID{NodeID: v, AttributeID: ua.AttributeIDUserAccessLevel})
	}
	attrs := readAll(ctx, c, ops)
	if attrs == nil {
		return
	}
	dataTypes := map[string]*ua.NodeID{}
	for k, i := range vars {
		if t, ok := good(attrs[3*k]).(*ua.NodeID); ok {
			dataTypes[t.String()] = t
			nodes[i].DataType = t.String()
		}
	}
	types := dataTypeInfo(ctx, c, dataTypes)
	for k, i := range vars {
		n := &nodes[i]
		info, known := types[n.DataType]
		if known {
			n.DataType = info.name
		}
		access, ok := good(attrs[3*k+2]).(uint8)
		if ok {
			readable, writable := access&1 != 0, access&2 != 0 // CurrentRead, CurrentWrite
			n.Readable, n.Writable = &readable, &writable
		}
		if !known || info.typ == "" || (ok && !*n.Readable) {
			continue
		}
		n.Type = info.typ
		if rank, ok := good(attrs[3*k+1]).(int32); ok && rank >= 0 {
			n.Type = "array" // one or more dimensions
		}
	}
}

// readAll reads the attributes in chunks; nil if a chunk fails.
func readAll(ctx context.Context, c *opcua.Client, ops []*ua.ReadValueID) []*ua.DataValue {
	var out []*ua.DataValue
	for start := 0; start < len(ops); start += readChunk {
		chunk := ops[start:min(start+readChunk, len(ops))]
		resp, err := c.Read(ctx, &ua.ReadRequest{NodesToRead: chunk, TimestampsToReturn: ua.TimestampsToReturnNeither})
		if err != nil || len(resp.Results) != len(chunk) {
			return nil
		}
		out = append(out, resp.Results...)
	}
	return out
}

// good gives the value of a data value with a good status, else nil.
func good(dv *ua.DataValue) any {
	if dv == nil || dv.Status != ua.StatusOK || dv.Value == nil {
		return nil
	}
	return dv.Value.Value()
}

type typeInfo struct {
	name string // as OPC UA names the data type, such as NodeId
	typ  string // the AID type DataLink reads its values as; empty if none
}

// baseTypes are the data types of namespace 0 that decide the AID type of
// themselves and their subtypes. A type that is not here is followed to its
// supertype.
var baseTypes = map[uint32]string{
	id.Boolean: "boolean",
	id.SByte:   "integer", id.Byte: "integer", id.Int16: "integer", id.UInt16: "integer",
	id.Int32: "integer", id.UInt32: "integer", id.Int64: "integer", id.UInt64: "integer",
	id.Integer: "integer", id.UInteger: "integer", id.Enumeration: "integer",
	id.Float: "number", id.Double: "number", id.Number: "number",
	id.String: "string", id.DateTime: "string", id.ByteString: "string",
	id.LocalizedText: "string", id.QualifiedName: "string", id.NodeID: "string",
	// Types whose values DataLink does not read.
	id.Decimal: "", id.GUID: "", id.XMLElement: "", id.ExpandedNodeID: "", id.StatusCode: "",
	id.DataValue: "", id.DiagnosticInfo: "", id.Structure: "", id.BaseDataType: "",
}

// dataTypeInfo names the data types and follows each one's supertypes to a
// base type, one level per browse for all of them.
func dataTypeInfo(ctx context.Context, c *opcua.Client, types map[string]*ua.NodeID) map[string]typeInfo {
	out := map[string]typeInfo{}
	if len(types) == 0 {
		return out
	}
	var keys []string
	var ops []*ua.ReadValueID
	for k, t := range types {
		keys = append(keys, k)
		ops = append(ops, &ua.ReadValueID{NodeID: t, AttributeID: ua.AttributeIDBrowseName})
	}
	names := readAll(ctx, c, ops)
	current := map[string]*ua.NodeID{} // the supertype reached so far
	for i, k := range keys {
		name := k
		if names != nil {
			if q, ok := good(names[i]).(*ua.QualifiedName); ok {
				name = q.Name
			}
		}
		out[k] = typeInfo{name: name}
		current[k] = types[k]
	}
	for depth := 0; depth < 10 && len(current) > 0; depth++ {
		var pending []string
		var req []*ua.BrowseDescription
		for k, t := range current {
			if t.Namespace() == 0 {
				if typ, ok := baseTypes[t.IntID()]; ok {
					out[k] = typeInfo{name: out[k].name, typ: typ}
					delete(current, k)
					continue
				}
			}
			pending = append(pending, k)
			req = append(req, &ua.BrowseDescription{
				NodeID:          t,
				BrowseDirection: ua.BrowseDirectionInverse,
				ReferenceTypeID: ua.NewNumericNodeID(0, id.HasSubtype),
				NodeClassMask:   uint32(ua.NodeClassDataType),
			})
		}
		if len(req) == 0 {
			break
		}
		resp, err := c.Browse(ctx, &ua.BrowseRequest{NodesToBrowse: req})
		if err != nil || len(resp.Results) != len(req) {
			break
		}
		for i, k := range pending {
			r := resp.Results[i]
			if r.StatusCode != ua.StatusOK || len(r.References) == 0 || r.References[0].NodeID == nil {
				delete(current, k) // no supertype: not a type DataLink reads
				continue
			}
			current[k] = r.References[0].NodeID.NodeID
		}
	}
	return out
}

// hrefEscape encodes what the href of an AID form can not carry as it is:
// %, #, &, +, spaces and control characters.
func hrefEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c == 0x7f || strings.IndexByte("%#&+", c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// pathElement writes a browse name for a browse path (OPC 10000-4 A.2):
// with its namespace index unless 0, and the reserved characters escaped.
func pathElement(q *ua.QualifiedName) string {
	var b strings.Builder
	if q.NamespaceIndex != 0 {
		fmt.Fprintf(&b, "%d:", q.NamespaceIndex)
	}
	for _, r := range q.Name {
		if strings.ContainsRune("/.<>:#!&", r) {
			b.WriteByte('&')
		}
		b.WriteRune(r)
	}
	return b.String()
}
