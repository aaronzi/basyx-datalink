// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package plan compiles the mapping configurations of an AIMC submodel into
// plans: every reference resolved, the device sources read from their AID,
// the transformation compiled, and a fingerprint over all of it.
package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
)

// Options are DataLink's settings that a plan depends on.
type Options struct {
	DefaultPolling time.Duration
	MinimumPolling time.Duration
	Lua            luasandbox.Limits
}

// Plan is one compiled mapping configuration.
type Plan struct {
	ID          string // AIMC submodel ID and index, such as urn:…:aimc#1
	Fingerprint string
	Sources     []Source
	Sinks       []Sink
	Script      *luasandbox.Script // nil without a transformation
	Findings    []string           // if not empty, the plan is invalid and does not run
	// Reads are the submodels whose change can change the plan: the AIMC,
	// the AIDs of device sources, and the submodel of each source or sink
	// that could not be resolved. Values of AAS sources and sinks are not
	// part of a plan, so their submodels are left out.
	Reads []string
	// Uses are the submodels of the AAS sources and sinks that resolved.
	// Only their creation and deletion are followed, since an update is
	// most often DataLink's own write. A change in place, such as a deleted
	// or renamed element or a new value type, waits for the resync.
	Uses []string
}

// Source is a resolved source.
type Source struct {
	ID       string
	Device   *aid.Property // nil for an AAS source
	Submodel string        // the submodel and path of an AAS source
	Path     string
	Interval time.Duration // 0 for a pushed source
	Sampling time.Duration // how often the server samples a pushed OPC UA source
}

// Sink is a resolved sink, a Property.
type Sink struct {
	ID        string
	Submodel  string
	Path      string
	IDShort   string
	ValueType types.DataTypeDefXSD
}

// Getter reads a submodel by its ID.
type Getter func(id string) (types.ISubmodel, error)

// Compile compiles each mapping configuration of the AIMC submodel. Problems
// of one mapping are its findings; Compile fails only if the submodel can not
// be parsed at all.
func Compile(submodel types.ISubmodel, get Getter, options Options) ([]Plan, error) {
	mappings, err := aimc.Parse(submodel)
	if err != nil {
		return nil, err
	}
	plans := make([]Plan, 0, len(mappings))
	seen := map[string]int{}
	for _, m := range mappings {
		p, inputs := compile(submodel.ID(), m, get, options)
		p.Fingerprint = fingerprint(submodel.ID(), inputs)
		// Two identical mappings in one AIMC are two plans.
		seen[p.Fingerprint]++
		if n := seen[p.Fingerprint]; n > 1 {
			p.Fingerprint = fmt.Sprintf("%s-%d", p.Fingerprint, n)
		}
		plans = append(plans, p)
	}
	return plans, nil
}

func compile(aimcID string, m aimc.Mapping, get Getter, options Options) (Plan, []any) {
	p := Plan{ID: fmt.Sprintf("%s#%d", aimcID, m.Index), Findings: m.Findings, Reads: []string{aimcID}}
	inputs := []any{jsonable(m.Element)}
	fail := func(format string, args ...any) {
		p.Findings = append(p.Findings, fmt.Sprintf(format, args...))
	}
	add := func(ids *[]string, id string) {
		if id != "" && !slices.Contains(*ids, id) {
			*ids = append(*ids, id)
		}
	}
	reads := func(id string) { add(&p.Reads, id) }
	uses := func(id string) { add(&p.Uses, id) }

	for _, s := range m.Sources {
		if s.Ref == nil {
			continue
		}
		interval := s.Polling
		if interval == 0 {
			interval = m.DefaultPolling
		}
		src, target, err := source(s.ID, s.Ref, interval, get, options)
		switch {
		case err != nil:
			fail("source %q: %v", s.ID, err)
			reads(target.SubmodelID)
			continue
		case src.Device != nil:
			reads(target.SubmodelID)
			d := src.Device
			inputs = append(inputs, d.Binding, jsonable(d.Endpoint), jsonable(d.Definition))
		default:
			uses(target.SubmodelID)
		}
		p.Sources = append(p.Sources, src)
	}

	for _, s := range m.Sinks {
		if s.Ref == nil {
			continue
		}
		target, sm, err := lookup(s.Ref, get)
		if err != nil {
			fail("sink %q: %v", s.ID, err)
			reads(target.SubmodelID)
			continue
		}
		element, _, err := target.Resolve(sm)
		if err != nil {
			fail("sink %q: %v", s.ID, err)
			reads(target.SubmodelID)
			continue
		}
		prop, ok := element.(types.IProperty)
		if !ok || element.ModelType() != types.ModelTypeProperty {
			fail("sink %q: only a Property can be a sink yet", s.ID)
			reads(target.SubmodelID)
			continue
		}
		uses(target.SubmodelID)
		valueType, _ := stringification.DataTypeDefXSDToString(prop.ValueType())
		inputs = append(inputs, target.SubmodelID+"/"+target.Path()+":"+valueType)
		p.Sinks = append(p.Sinks, Sink{
			ID: s.ID, Submodel: target.SubmodelID, Path: target.Path(),
			IDShort: aasutil.IDShort(element), ValueType: prop.ValueType(),
		})
	}

	if m.Lua != "" {
		script, err := luasandbox.Compile(m.Lua, options.Lua)
		if err != nil {
			fail("transformation: %v", err)
		}
		p.Script = script
	}
	return p, inputs
}

// CompileOne compiles a mapping configuration that is not stored, such as
// for a dry run. It has no fingerprint.
func CompileOne(element types.ISubmodelElement, get Getter, options Options) Plan {
	p, _ := compile("dry-run", aimc.ParseMapping(0, element), get, options)
	return p
}

// SourceOf resolves a reference to an AID property or an AAS element as a
// source with the default polling interval, such as for a one-off read.
func SourceOf(ref types.IReference, get Getter, options Options) (Source, error) {
	src, _, err := source("", ref, 0, get, options)
	return src, err
}

// InterfaceOf resolves the reference of an AID interface, for browsing.
func InterfaceOf(ref types.IReference, get Getter) (*aid.Property, error) {
	target, sm, err := lookup(ref, get)
	if err != nil {
		return nil, err
	}
	itf, ok, err := aid.InterfaceAt(sm, target)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, errors.New("it points to no AID interface")
	}
	if err := checkSecurity(itf); err != nil {
		return nil, err
	}
	return itf, nil
}

// source resolves the reference of a source: an AID property, or else an
// AAS element. The target is set also when resolving fails after the
// reference was read.
func source(id string, ref types.IReference, interval time.Duration, get Getter, options Options) (Source, aasutil.Target, error) {
	target, sm, err := lookup(ref, get)
	if err != nil {
		return Source{}, target, err
	}
	device, isDevice, err := aid.PropertyAt(sm, target)
	if err != nil {
		return Source{}, target, err
	}
	if interval == 0 {
		interval = options.DefaultPolling
	}
	interval = max(interval, options.MinimumPolling)

	src := Source{ID: id}
	switch {
	case !isDevice:
		if _, _, err := target.Resolve(sm); err != nil {
			return Source{}, target, err
		}
		src.Submodel, src.Path, src.Interval = target.SubmodelID, target.Path(), interval
		return src, target, nil
	case device.Binding == aid.BindingHTTP, device.Binding == aid.BindingModbus:
		src.Device, src.Interval = device, interval
	case device.Binding == aid.BindingMQTT:
		src.Device = device // pushed
	case device.Binding == aid.BindingOPCUA && device.Observable:
		src.Device, src.Sampling = device, interval // pushed
	case device.Binding == aid.BindingOPCUA:
		src.Device, src.Interval = device, interval
	default:
		return Source{}, target, fmt.Errorf("the %s binding is not supported yet", device.Binding)
	}
	if err := checkSecurity(device); err != nil {
		return Source{}, target, err
	}
	return src, target, nil
}

func lookup(ref types.IReference, get Getter) (aasutil.Target, types.ISubmodel, error) {
	target, err := aasutil.TargetOf(ref)
	if err != nil {
		return target, nil, err
	}
	sm, err := get(target.SubmodelID)
	if err != nil {
		return target, nil, fmt.Errorf("submodel %s: %w", target.SubmodelID, err)
	}
	return target, sm, nil
}

// checkSecurity accepts the schemes DataLink can apply yet. OPC UA's are
// checked as the AID is read.
func checkSecurity(p *aid.Property) error {
	if p.OPCUA != nil {
		return nil
	}
	for name, scheme := range p.Security {
		if scheme != "nosec" && scheme != "basic" {
			return fmt.Errorf("security scheme %s (%s) is not supported yet", name, scheme)
		}
	}
	return nil
}

func jsonable(element types.IClass) any {
	j, err := jsonization.ToJsonable(element)
	if err != nil {
		return err.Error()
	}
	return j
}

func fingerprint(aimcID string, inputs []any) string {
	// encoding/json sorts map keys, so equal inputs give equal bytes.
	b, err := json.Marshal(append([]any{aimcID}, inputs...))
	if err != nil {
		b = []byte(err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
