// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

// IOLink is what reading or writing a property of an IO-Link device needs
// (AID 1.2, 2.24.6), through the REST API of the device's IO-Link master
// (JSON Integration for IO-Link, 10.222). Href is the resource's URL.
type IOLink struct {
	// Parameter tells that the resource is a parameter, whose body is
	// {"value":[…]}, rather than process data, whose body is
	// {"iolink":{"valid":…,"value":[…]}}.
	Parameter bool
	// Command tells that the parameter can only be written, as a
	// command such as SystemCommand, which runs again if sent again.
	Command bool
	IOLinkField
}

// IOLinkField is where a datapoint is in the payload's bytes and how it is
// encoded: the terms of a form or of an entry of its iolv_payloadMapping.
type IOLinkField struct {
	Kind string // boolean, uint, int, float32 or string
	// Size is the size of the type in bytes, such as 2 for uint16; 0 for a
	// size from ByteLength, BitLength or the payload.
	Size int
	// ByteOffset and ByteLength select bytes, counted from the first byte of
	// the payload; ByteLength 0 takes Size bytes, else the rest.
	ByteOffset, ByteLength int
	// BitOffset and BitLength select bits of those bytes, read as one
	// big-endian number, with bit 0 its least significant bit, as in an
	// IODD; BitLength 0 takes all bytes.
	BitOffset, BitLength int
	// Enum maps the encoded numbers of iolv_enumeratedValues to their
	// decoded text.
	Enum map[int64]string
}

// iolinkResource is a device's process data or parameter in the master's
// API: …/devices/{alias}, optionally …/processdata[/getdata]/value, or
// …/devices/{alias}/parameters/{index or name}[/subindices/{subindex}],
// optionally …/value.
var iolinkResource = regexp.MustCompile(`^(.*/devices/[^/]+)(?:/processdata(?:/getdata)?(?:/value)?|(/parameters/[^/]+(?:/subindices/[^/]+)?)(?:/value)?)?$`)

// iolinkTypes maps the iolv_type values DataLink takes, without case, to
// a kind and size: the IODD types and the spellings of the AID's examples.
var iolinkTypes = map[string]IOLinkField{
	"boolean": {Kind: "boolean"}, "booleant": {Kind: "boolean"},
	"uint8": {Kind: "uint", Size: 1}, "uint16": {Kind: "uint", Size: 2}, "uint32": {Kind: "uint", Size: 4}, "uint64": {Kind: "uint", Size: 8},
	"uinteger8": {Kind: "uint", Size: 1}, "uinteger16": {Kind: "uint", Size: 2}, "uinteger32": {Kind: "uint", Size: 4}, "uinteger64": {Kind: "uint", Size: 8},
	"uintegert": {Kind: "uint"},
	"int8":      {Kind: "int", Size: 1}, "int16": {Kind: "int", Size: 2}, "int32": {Kind: "int", Size: 4}, "int64": {Kind: "int", Size: 8},
	"integer8": {Kind: "int", Size: 1}, "integer16": {Kind: "int", Size: 2}, "integer32": {Kind: "int", Size: 4}, "integer64": {Kind: "int", Size: 8},
	"integert": {Kind: "int"},
	"float32":  {Kind: "float32", Size: 4}, "float32t": {Kind: "float32", Size: 4},
	"string": {Kind: "string"}, "stringt": {Kind: "string"},
}

// resolveIOLink maps the href to the master's resource, and reads the
// datapoint's place in the payload from the form, or for a nested property
// from the form's iolv_payloadMapping entry that refers to it.
func (p *Property) resolveIOLink(form []types.ISubmodelElement, ancestors []types.ISubmodelElement, element types.ISubmodelElement, write bool) error {
	// AID's R, W and RW, or an IODD's ro, wo and rw, without case.
	method, access := aasutil.PropertyValue(form, "", "iolv_method"), strings.ToUpper(aasutil.PropertyValue(form, "", "iolv_accessRights"))
	if access == "" {
		access = "R" // AID 1.2, Table 35
	}
	switch {
	case !write && method != "" && method != "GET":
		return fmt.Errorf("iolv_method %s: a property is read with GET", method)
	case write && method != "" && method != "POST":
		return fmt.Errorf("iolv_method %s: a property is written with POST", method)
	case !write && access != "R" && access != "RO" && access != "RW":
		return fmt.Errorf("iolv_accessRights %s: the property can not be read; it needs R, RO or RW", access)
	case write && access != "W" && access != "WO" && access != "RW":
		return fmt.Errorf("iolv_accessRights %s: the property can not be written; it needs W, WO or RW", access)
	case hasReference(aasutil.Child(form, "", "iolv_referenceToCondition")):
		return fmt.Errorf("iolv_referenceToCondition is not supported yet")
	}
	base, err := baseURL(p.Base, "iolink.http", "iolink.https")
	if err != nil {
		if u, _ := url.Parse(p.Base); u != nil && strings.EqualFold(u.Scheme, "iolink.profinet") {
			return fmt.Errorf("base %q: IO-Link over PROFINET is not supported; use the master's REST API", p.Base)
		}
		return err
	}
	href, err := url.Parse(p.Href)
	if err != nil {
		return fmt.Errorf("href %q: %w", p.Href, err)
	}
	if href.IsAbs() { // at the base's master: only its path counts
		if !strings.EqualFold(href.Scheme, base.Scheme) || !strings.EqualFold(href.Host, base.Host) {
			return fmt.Errorf("href %q leaves the endpoint's base %q", p.Href, p.Base)
		}
		href = &url.URL{Path: href.Path, RawQuery: href.RawQuery, Fragment: href.Fragment}
	}
	base.Scheme = strings.TrimPrefix(strings.ToLower(base.Scheme), "iolink.")
	switch {
	case href.RawQuery != "" || href.Fragment != "":
		return fmt.Errorf("href %q: DataLink sets the query itself", p.Href)
	}
	resolved := base.ResolveReference(href)
	if resolved.Host != base.Host {
		return fmt.Errorf("href %q leaves the endpoint's base %q", p.Href, p.Base)
	}
	m := iolinkResource.FindStringSubmatch(resolved.Path)
	if m == nil {
		return fmt.Errorf("href %q names no device, such as /iolink/v1/devices/master1port2, or no parameter of one", p.Href)
	}
	l := &IOLink{Parameter: m[2] != ""}
	l.Command = l.Parameter && (access == "W" || access == "WO")
	switch {
	case l.Parameter:
		resolved.Path = m[1] + m[2] + "/value"
	case write:
		resolved.Path = m[1] + "/processdata/value"
	default:
		resolved.Path = m[1] + "/processdata/getdata/value"
	}
	if !write {
		resolved.RawQuery = "format=byteArray"
	}
	p.Href, p.ContentType = resolved.String(), "application/json"
	p.Method = map[bool]string{false: "GET", true: "POST"}[write]

	field := form
	if len(p.Keys) > 0 {
		if field, err = payloadMapping(form, ancestors, element); err != nil {
			return err
		}
	} else if strings.EqualFold(aasutil.PropertyValue(form, "", "iolv_type"), "complex") {
		return fmt.Errorf("iolv_type complex: read the nested properties that iolv_payloadMapping maps")
	}
	if l.IOLinkField, err = iolinkField(field); err != nil {
		return err
	}
	// A bit field would clear the other bits of its bytes, or count from
	// another end of the payload than the write.
	if write && (l.ByteOffset != 0 || l.BitLength != 0) {
		return fmt.Errorf("a datapoint inside a larger payload can not be written; the form must cover the whole payload")
	}
	// What the datapoint decodes to must be a value of the property's type.
	gives, types := "a number", []string{"", "number", "integer"}
	switch {
	case l.Kind == "string" || l.Enum != nil:
		gives, types = "text", []string{"", "string"}
	case l.Kind == "boolean":
		gives, types = "a boolean", []string{"", "boolean"}
	}
	if !slices.Contains(types, p.Type) {
		return fmt.Errorf("the payload decodes to %s, not to a value of type %s", gives, p.Type)
	}
	p.IOLink = l
	return nil
}

// payloadMapping gives the entry of the form's iolv_payloadMapping whose
// iolv_referenceToProperty refers to the nested property. References are
// compared from the top-level property on, since the AID's own example
// names the wrong interface in them.
func payloadMapping(form, ancestors []types.ISubmodelElement, element types.ISubmodelElement) ([]types.ISubmodelElement, error) {
	var path []string // top / properties / nested …
	for _, a := range ancestors[3:] {
		path = append(path, aasutil.IDShort(a))
	}
	path = append(path, aasutil.IDShort(element))
	for _, entry := range aasutil.Children(aasutil.Child(form, "", "iolv_payloadMapping")) {
		children := aasutil.Children(entry)
		ref, ok := aasutil.Child(children, "", "iolv_referenceToProperty").(types.IReferenceElement)
		if !ok || ref.Value() == nil || len(ref.Value().Keys()) < len(path) {
			continue
		}
		keys := ref.Value().Keys()
		matches := true
		for i, k := range keys[len(keys)-len(path):] {
			matches = matches && k.Value() == path[i]
		}
		if matches {
			return children, nil
		}
	}
	return nil, fmt.Errorf("no entry of iolv_payloadMapping refers to the nested property %s", strings.Join(path, "/"))
}

// iolinkField reads iolv_type, the offsets and lengths, and
// iolv_enumeratedValues.
func iolinkField(terms []types.ISubmodelElement) (IOLinkField, error) {
	typ := aasutil.PropertyValue(terms, "", "iolv_type")
	f, ok := iolinkTypes[strings.ToLower(typ)]
	if !ok {
		if typ == "" {
			return f, fmt.Errorf("iolv_type is needed to decode the payload")
		}
		return f, fmt.Errorf("iolv_type %s is not supported", typ)
	}
	bits := false // a bit term is set, also to 0
	for _, t := range []struct {
		term string
		to   *int
	}{{"iolv_byteOffset", &f.ByteOffset}, {"iolv_byteLength", &f.ByteLength}, {"iolv_bitOffset", &f.BitOffset}, {"iolv_bitLength", &f.BitLength}} {
		v := aasutil.PropertyValue(terms, "", t.term)
		if v == "" {
			continue
		}
		bits = bits || strings.HasPrefix(t.term, "iolv_bit")
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 1<<16 {
			return f, fmt.Errorf("%s %q is not a byte or bit count", t.term, v)
		}
		*t.to = n
	}
	if f.Kind == "boolean" && bits && f.BitLength == 0 {
		f.BitLength = 1
	}
	width := f.ByteLength // of the selected bytes, 0 if open
	if width == 0 {
		width = f.Size
	}
	switch {
	case f.ByteLength != 0 && f.Size != 0 && f.ByteLength != f.Size:
		return f, fmt.Errorf("iolv_byteLength %d does not fit iolv_type %s", f.ByteLength, typ)
	case bits && f.Kind != "boolean" && f.Kind != "uint" && f.Kind != "int":
		return f, fmt.Errorf("iolv_type %s can not be read from bits", typ)
	case f.ByteOffset != 0 && f.ByteLength == 0 && f.Size == 0 && f.Kind != "string":
		// Else the field would run to the end of the payload, and bits
		// would count from its last byte.
		return f, fmt.Errorf("iolv_byteOffset needs iolv_byteLength for iolv_type %s", typ)
	case bits && f.BitLength == 0 && f.Kind != "boolean":
		return f, fmt.Errorf("iolv_bitOffset needs iolv_bitLength")
	case f.Kind == "boolean" && bits && f.BitLength > 1:
		return f, fmt.Errorf("iolv_bitLength %d: a boolean is one bit", f.BitLength)
	case f.BitLength > 64:
		return f, fmt.Errorf("iolv_bitLength %d: DataLink reads at most 64 bits", f.BitLength)
	case width != 0 && f.BitOffset+f.BitLength > 8*width:
		return f, fmt.Errorf("bits %d to %d do not fit iolv_type %s of %d bytes", f.BitOffset, f.BitOffset+f.BitLength-1, typ, width)
	case (f.Kind == "uint" || f.Kind == "int") && f.Size == 0 && f.BitLength == 0 && (f.ByteLength == 0 || f.ByteLength > 8):
		return f, fmt.Errorf("iolv_type %s needs iolv_bitLength, or iolv_byteLength of at most 8", typ)
	case f.Kind == "boolean" && f.BitLength == 0 && f.ByteLength > 8:
		return f, fmt.Errorf("iolv_byteLength %d: a boolean takes at most 8 bytes", f.ByteLength)
	}
	for _, e := range aasutil.Children(aasutil.Child(terms, "", "iolv_enumeratedValues")) {
		// AID 1.2, Table 39: the encoded payload is a number, the decoded one
		// its meaning; the template has their value types the other way round.
		c := aasutil.Children(e)
		encoded, decoded := aasutil.PropertyValue(c, "", "iolv_encodedPayload"), aasutil.PropertyValue(c, "", "iolv_decodedPayload")
		encoded = strings.TrimSpace(encoded)
		n, err := strconv.ParseInt(encoded, 10, 64) // so 010 is ten, not octal
		if err != nil {
			n, err = strconv.ParseInt(encoded, 0, 64) // 0x1
		}
		if err != nil || decoded == "" {
			return f, fmt.Errorf("iolv_enumeratedValues: %q is not a number with its meaning", encoded)
		}
		if f.Enum == nil {
			f.Enum = map[int64]string{}
		}
		for m, text := range f.Enum { // one text per number, and one number per text for writes
			switch {
			case m == n && text != decoded:
				return f, fmt.Errorf("iolv_enumeratedValues: %d means both %q and %q", n, text, decoded)
			case m != n && text == decoded:
				return f, fmt.Errorf("iolv_enumeratedValues: %d and %d both mean %q", m, n, decoded)
			}
		}
		f.Enum[n] = decoded
	}
	if f.Enum != nil && f.Kind != "uint" && f.Kind != "int" {
		return f, fmt.Errorf("iolv_enumeratedValues need an integer iolv_type")
	}
	return f, nil
}

func hasReference(e types.ISubmodelElement) bool {
	ref, ok := e.(types.IReferenceElement)
	return ok && ref.Value() != nil && len(ref.Value().Keys()) > 0
}
