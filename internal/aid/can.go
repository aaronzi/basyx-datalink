// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package aid

import (
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
)

// CANRoute binds one identifier to a local or remote bus. Only the operator can choose it.
type CANRoute struct {
	AID       string `yaml:"aid"`
	Interface string `yaml:"interface"`
	Href      string `yaml:"href"`
	Gateway   string `yaml:"gateway"`
	Bus       string `yaml:"bus"`
	Extended  bool   `yaml:"extended"`
	FD        bool   `yaml:"fd"`
	ByteOrder string `yaml:"byteOrder"`
	Template  string `yaml:"template"`
}

// CAN describes a scalar in a Classical CAN or CAN FD frame.
type CAN struct {
	CANRoute
	ID             uint32
	Offset, Length int
	Shift          float64
	Labels         map[uint64]string
}

var canHref = regexp.MustCompile(`^can://0[xX]([0-9a-fA-F]{1,8})$`)
var canBus = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,14}$`)

func canID(href string) (uint32, error) {
	m := canHref.FindStringSubmatch(href)
	if m != nil {
		if id, err := strconv.ParseUint(m[1], 16, 29); err == nil {
			return uint32(id), nil
		}
	}
	return 0, fmt.Errorf("CAN href must be can://0x0 through can://0x1fffffff")
}

// ValidCANBus checks a Linux interface name usable as a write origin.
func ValidCANBus(name string) bool { return canBus.MatchString(name) }

// Origin pins both the gateway and the selected bus for remote writes.
func (r CANRoute) Origin() string {
	if r.Gateway != "" {
		return "socketcand://" + r.Gateway + "/" + r.Bus
	}
	return "can://" + r.Bus
}

func validGateway(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	n, e := strconv.ParseUint(port, 10, 16)
	u, parseErr := url.Parse("socketcand://" + addr)
	return err == nil && host != "" && e == nil && n != 0 && parseErr == nil && u.Host == addr && !strings.Contains(addr, "%") && strings.ToLower(addr) == addr
}

// CheckCANRoutes rejects ambiguous routes and templates with a non-wire length.
func CheckCANRoutes(routes []CANRoute) error {
	seen := map[[3]string]bool{}
	for i, r := range routes {
		id, err := canID(r.Href)
		if err != nil {
			return fmt.Errorf("devices.can[%d]: %w", i, err)
		}
		if r.AID == "" || r.Interface == "" || !ValidCANBus(r.Bus) || !slices.Contains([]string{"", "little", "big"}, r.ByteOrder) {
			return fmt.Errorf("devices.can[%d] needs aid, interface, a lowercase bus name and byteOrder little or big", i)
		}
		if r.Gateway != "" && !validGateway(r.Gateway) {
			return fmt.Errorf("devices.can[%d].gateway needs a lowercase host:port", i)
		}
		key := [3]string{r.AID, r.Interface, fmt.Sprint(id)}
		if seen[key] {
			return fmt.Errorf("devices.can[%d] repeats the same AID, interface and identifier", i)
		}
		seen[key] = true
		data, err := hex.DecodeString(r.Template)
		if err != nil || len(data) > 8 && (!r.FD || !slices.Contains([]int{12, 16, 20, 24, 32, 48, 64}, len(data))) {
			return fmt.Errorf("devices.can[%d].template must be a hex payload of a valid CAN frame length", i)
		}
	}
	return nil
}

// BindCAN resolves a model address only through the configured routes.
func (p *Property) BindCAN(routes []CANRoute, write bool) error {
	c := p.CAN
	for _, r := range routes {
		if r.AID != p.AIDSubmodelID || r.Interface != p.Interface {
			continue
		}
		id, err := canID(r.Href)
		if err != nil || id != c.ID {
			continue
		}
		if !r.FD && c.Offset+c.Length > 8 {
			return fmt.Errorf("CAN signal exceeds 8 bytes on a Classical CAN route")
		}
		if write && len(r.Template)/2 < c.Offset+c.Length {
			return fmt.Errorf("devices.can needs a frame template covering the written signal")
		}
		c.CANRoute = r
		c.Extended = r.Extended || id > 0x7ff
		return nil
	}
	return fmt.Errorf("devices.can has no route for %s %s %s", p.AIDSubmodelID, p.Interface, p.Href)
}

// FrameKey includes the actual bus and identifier format, independent of signal.
func (c *CAN) FrameKey() string {
	format := "standard"
	if c.Extended {
		format = "extended"
	}
	return fmt.Sprintf("%s/%s/0x%x", c.Origin(), format, c.ID)
}

func (p *Property) resolveCAN(form []types.ISubmodelElement, submodel types.ISubmodel, element types.ISubmodelElement) error {
	for _, scheme := range p.Security {
		if scheme != "nosec" {
			return fmt.Errorf("CAN requires nosec")
		}
	}
	id, err := canID(p.Href)
	if err != nil {
		return err
	}
	p.Base = ""
	p.Href = fmt.Sprintf("can://0x%x", id)
	fields, err := p.canFields(form, submodel, element)
	if err != nil {
		return err
	}
	term := func(name string) string { return aasutil.PropertyValue(fields, "", "canv_"+name) }
	off, e1 := strconv.ParseUint(term("offset"), 10, 8)
	size, e2 := strconv.ParseUint(term("length"), 10, 8)
	if e1 != nil || e2 != nil || size < 1 || size > 8 || off+size > 64 {
		return fmt.Errorf("CAN requires a byte offset and 1–8 bytes within the payload")
	}
	c := &CAN{ID: id, Offset: int(off), Length: int(size)}
	if raw := term("valueOffset"); raw != "" {
		c.Shift, err = strconv.ParseFloat(raw, 64)
		if err != nil || math.Abs(c.Shift) > 1<<53-1 || math.IsNaN(c.Shift) || (p.Type != "number" && (p.Type != "integer" || math.Trunc(c.Shift) != c.Shift)) {
			return fmt.Errorf("invalid canv_valueOffset for %s", p.Type)
		}
	}
	labels := aasutil.Child(fields, "", "canv_enumeratedValues")
	if labels != nil {
		if p.Type != "string" || len(aasutil.Children(labels)) == 0 {
			return fmt.Errorf("CAN enumerations need a string property and at least one entry")
		}
		c.Labels = map[uint64]string{}
		seen := map[string]bool{}
		for _, entry := range aasutil.Children(labels) {
			pair := aasutil.Children(entry)
			code, err := strconv.ParseUint(aasutil.PropertyValue(pair, "", "canv_encodedPayload"), 10, 8*c.Length)
			name := aasutil.PropertyValue(pair, "", "canv_decodedPayload")
			if err != nil || strings.TrimSpace(name) == "" || seen[name] || c.Labels[code] != "" {
				return fmt.Errorf("CAN needs distinct labels and distinct codes fitting the signal")
			}
			c.Labels[code] = name
			seen[name] = true
		}
	} else if !slices.Contains([]string{"integer", "number", "boolean"}, p.Type) {
		return fmt.Errorf("CAN requires a number, integer, boolean or enumerated string")
	}
	p.CAN = c
	return nil
}

func (p *Property) canFields(form []types.ISubmodelElement, submodel types.ISubmodel, element types.ISubmodelElement) ([]types.ISubmodelElement, error) {
	mapping := aasutil.Child(form, "", "canv_payloadMapping")
	if mapping == nil && len(p.Keys) == 0 {
		return form, nil
	}
	if mapping == nil || len(p.Keys) != 1 || aasutil.PropertyValue(aasutil.Children(p.Definition), "", "type") != "object" {
		return nil, fmt.Errorf("CAN payload mapping needs a direct child of an object")
	}
	for _, name := range []string{"offset", "length", "valueOffset", "enumeratedValues"} {
		if aasutil.Child(form, "", "canv_"+name) != nil {
			return nil, fmt.Errorf("CAN payload mapping cannot mix with top-level signal fields")
		}
	}
	var match []types.ISubmodelElement
	for _, entry := range aasutil.Children(mapping) {
		fields := aasutil.Children(entry)
		ref, ok := aasutil.Child(fields, "", "canv_referenceToProperty").(types.IReferenceElement)
		if !ok {
			return nil, fmt.Errorf("CAN payload mapping needs canv_referenceToProperty")
		}
		target, err := aasutil.TargetOf(ref.Value())
		if err != nil || target.SubmodelID != submodel.ID() {
			return nil, fmt.Errorf("invalid CAN payload reference")
		}
		child, path, err := target.Resolve(submodel)
		if err != nil || len(path) != 5 || path[3] != p.Definition || aasutil.IDShort(path[4]) != "properties" {
			return nil, fmt.Errorf("CAN payload reference must point to a direct child")
		}
		if child == element {
			if match != nil {
				return nil, fmt.Errorf("duplicate CAN payload mapping")
			}
			match = fields
		}
	}
	if match == nil {
		return nil, fmt.Errorf("no CAN payload mapping for %s", aasutil.IDShort(element))
	}
	return match, nil
}
