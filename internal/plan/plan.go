// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package plan compiles the mapping configurations of an AIMC submodel into
// plans: every reference resolved, the device sources and sinks read from
// their AID, the transformation compiled, and a fingerprint over all of it.
package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/stringification"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// Options are DataLink's settings that a plan depends on.
type Options struct {
	Companion      Companion
	OutputPolicy   map[string]map[string]OutputPolicy // mapping ID, then SinkId
	Freshness      map[string]map[string]Freshness    // mapping ID, then SourceId
	Queues         map[string]int                     // AAS delivery capacity by mapping ID
	CAN            []aid.CANRoute
	BACnet         map[string]string // device instance to UDP peer
	DefaultPolling time.Duration
	MinimumPolling time.Duration
	Lua            luasandbox.Limits
	// Writes allow writes to AID interfaces (devices.writes.allow); without
	// an entry, a mapping can not write to the interface.
	Writes []WriteAllow
	// Events tells whether an event source is configured, which the AAS
	// sources of a mapping that writes to devices need.
	Events bool
}

// WriteAllow allows writes to the properties of one AID interface at one
// origin, from the elements of the submodels in From.
type WriteAllow struct {
	AID        string   `yaml:"aid"`
	Interface  string   `yaml:"interface"`
	Origin     string   `yaml:"origin"`
	Properties []string `yaml:"properties"` // by idShort; all of the interface if empty
	From       []string `yaml:"from"`       // the submodels whose elements may be sources
}

// Plan is one compiled mapping configuration.
type Plan struct {
	ID            string // AIMC submodel ID and index, such as urn:…:aimc#1
	Fingerprint   string
	QueueCapacity int // zero for latest-value delivery
	Sources       []Source
	Sinks         []Sink
	Script        *luasandbox.Script // nil without a transformation
	Findings      []string           // if not empty, the plan is invalid and does not run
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
	// Follows are the submodels of the AAS sources of a plan that writes to
	// devices, whose update events make the plan read those sources.
	Follows []string
	// Ordered writes the device sinks of an evaluation in their order.
	Ordered bool
}

// Writes tells whether the plan writes to devices. A plan's sinks are all
// device sinks or all AAS sinks.
func (p *Plan) Writes() bool {
	return len(p.Sinks) > 0 && p.Sinks[0].Device != nil
}

// Freshness limits how long a runner may use an observation. Zero disables a limit.
type Freshness struct {
	MaxSilence   time.Duration `yaml:"maxSilence"`
	MaxSourceAge time.Duration `yaml:"maxSourceAge"`
}

// Source is a resolved source.
type Source struct {
	Freshness Freshness
	ID        string
	Device    *aid.Property // nil for an AAS source
	Submodel  string        // the submodel and path of an AAS source
	Path      string
	Interval  time.Duration // 0 for a pushed source
	Sampling  time.Duration // how often the server samples a pushed OPC UA source
	Node      string        // the element, or the device address, for the loop check
}

// OutputPolicy applies to the inputs of one sink. Zero values impose no requirements.
type OutputPolicy struct {
	RequireGood  bool          `yaml:"requireGood"`
	MaxInputSkew time.Duration `yaml:"maxInputSkew"`
}

// Sink is a resolved sink: a Property of a submodel, or an AID property
// definition, a device sink.
type Sink struct {
	Entry     string // reserved DataQuality entry, empty for ordinary sinks
	Policy    OutputPolicy
	ID        string
	Submodel  string // of the element, or of the AID for a device sink
	Path      string
	IDShort   string
	ValueType types.DataTypeDefXSD // of an AAS sink
	Device    *aid.Property        // nil for an AAS sink
}

// Getter reads a submodel by its ID.
type Getter func(id string) (types.ISubmodel, error)

// Compile compiles each mapping configuration of the AIMC submodel. Problems
// of one mapping are its findings; Compile fails only if the submodel can not
// be parsed at all.
func Compile(submodel types.ISubmodel, get Getter, options Options) ([]Plan, error) {
	if submodel.ID() == options.Companion.Submodel && options.Companion.Submodel != "" {
		return nil, errors.New("reserved dataQuality submodel")
	}
	mappings, err := aimc.Parse(submodel)
	if err != nil {
		return nil, err
	}
	plans := make([]Plan, 0, len(mappings))
	var inputs [][]any
	for _, m := range mappings {
		p, in := compile(submodel.ID(), m, get, options)
		for i, sink := range p.Sinks {
			if options.Companion.Submodel != "" {
				options.Companion.bind(&p, &p.Sinks[i])
				if entry := p.Sinks[i].Entry; entry != "" {
					in = append(in, "dataQuality", entry, p.ID)
				}
			}
			if policy, ok := options.OutputPolicy[p.ID][sink.ID]; ok {
				p.Sinks[i].Policy = policy
				in = append(in, "outputPolicy", sink.ID, policy)
			}
		}
		if capacity := options.Queues[p.ID]; capacity > 0 && !p.Writes() {
			p.QueueCapacity = capacity
			in = append(in, capacity)
		}
		plans, inputs = append(plans, p), append(inputs, in)
	}
	checkCycles(plans)
	seen := map[string]int{}
	for i := range plans {
		p := &plans[i]
		p.Fingerprint = fingerprint(submodel.ID(), append(inputs[i], p.Findings))
		// Two identical mappings in one AIMC are two plans.
		seen[p.Fingerprint]++
		if n := seen[p.Fingerprint]; n > 1 {
			p.Fingerprint = fmt.Sprintf("%s-%d", p.Fingerprint, n)
		}
	}
	return plans, nil
}

// node names an element for the cycle check. A Modbus coil or register and
// an OPC UA node are named by their address on the device: with
// modv_function, a read and a write of one register are two definitions.
// shortcut: Modbus by start address, not by overlapping ranges; compare
// ranges if AIDs read and write parts of one value.
func node(submodel, path string, d *aid.Property) string {
	switch {
	case d != nil && d.SparkplugMetric != "":
		// A command changes the same metric that DDATA reports.
		if broker, err := brokerNode(d.Base); err == nil {
			parts := strings.Split(d.Href, "/")
			parts[2] = "DDATA"
			return broker + "#" + strings.Join(parts, "/") + "#" + d.SparkplugMetric
		}
	case d != nil && d.Modbus != nil:
		m := d.Modbus
		table := "holding"
		switch m.Function {
		case aid.ReadCoils, aid.WriteSingleCoil, aid.WriteMultipleCoils:
			table = "coil"
		case aid.ReadDiscreteInputs:
			table = "discrete"
		case aid.ReadInputRegisters:
			table = "input"
		}
		return fmt.Sprintf("modbus://%s/%d/%s/%d", m.Host, m.Unit, table, m.Address)
	case d != nil && d.OPCUA != nil:
		return d.OPCUA.Endpoint + "#" + d.OPCUA.NodeID
	case d != nil && d.CAN != nil:
		return d.CAN.FrameKey()
	case d != nil && d.ENIP != nil:
		// A one-element operation on the array name starts at element zero.
		// Only the comparison key changes. Keep the requested tag on the wire.
		for _, suffix := range []string{"[0]", "[0,0]", "[0,0,0]"} {
			if base, ok := strings.CutSuffix(d.Href, suffix); ok {
				return base
			}
		}
		return d.Href
	case d != nil && (d.BACnet != nil || d.S7 != nil):
		return d.Href
	case d != nil && d.SNMP != nil:
		return d.Href // snmp://host:port/OID
	case d != nil && d.IOLink != nil:
		// The URL of the parameter, or of the input or output process data,
		// which are different datapoints, without the query that only reads
		// have. shortcut: parameters by index or name as written, and a
		// parameter apart from its subindices; resolve names and link
		// subindices if AIDs read a record and write a part of it. The run
		// time check still links each device sink to its AID's sources.
		return strings.TrimSuffix(d.Href, "?format=byteArray")
	}
	return submodel + "/" + path
}

// loopNode names an element for the loop checks: as node, but an HTTP
// property by its URL and an MQTT property by its broker and topic, so that
// the definitions that read and write one datapoint are one node.
// shortcut: URLs and brokers are compared as written, apart from MQTT's
// default ports; normalize them if one device is named in two ways.
func loopNode(submodel, path string, d *aid.Property) string {
	switch {
	case d != nil && d.Binding == aid.BindingHTTP:
		return d.Href
	case d != nil && d.Binding == aid.BindingMQTT && d.SparkplugMetric == "":
		if broker, err := brokerNode(d.Base); err == nil {
			return broker + "#" + d.Href
		}
	}
	return node(submodel, path, d)
}

// brokerNode names an MQTT broker, with and without TLS alike.
// shortcut: by the default ports 1883 and 8883; let the configuration name
// the origins of one broker if others matter.
func brokerNode(base string) (string, error) {
	u, err := aid.MQTTBroker(base)
	if err != nil {
		return "", err
	}
	if u.Scheme == "mqtts" && u.Port() == "8883" {
		u.Host = net.JoinHostPort(u.Hostname(), "1883")
	}
	return "mqtt://" + u.Host, nil
}

// submodel is the submodel a source reads: the AID's for a device.
func (s Source) submodel() string {
	if s.Device != nil {
		return s.Device.AIDSubmodelID
	}
	return s.Submodel
}

// Graph links the nodes of plans for the loop checks: each source of a plan
// to each of its sinks, and each AAS sink to the collections and lists above
// it, which a source may read whole.
type Graph struct {
	next map[string][]string
	// For the run time check: each device sink to the device sources of its
	// asset's AID, over any of its interfaces, since a device may report
	// what it was sent under another address, such as a state and a command
	// topic.
	same map[string][]string
}

// NewGraph links the nodes of the plans.
func NewGraph(plans []Plan) Graph {
	g := Graph{next: map[string][]string{}, same: map[string][]string{}}
	sources := map[string][]string{} // device source nodes by AID
	for _, p := range plans {
		for _, src := range p.Sources {
			for _, sink := range p.Sinks {
				g.next[src.Node] = append(g.next[src.Node], loopNode(sink.Submodel, sink.Path, sink.Device))
			}
			if src.Device != nil {
				sources[src.Device.AIDSubmodelID] = append(sources[src.Device.AIDSubmodelID], src.Node)
			}
		}
		for _, sink := range p.Sinks {
			for at := sink.Path; sink.Device == nil; {
				i := strings.LastIndexAny(at, ".[")
				if i <= 0 {
					break
				}
				g.next[node(sink.Submodel, at, nil)] = append(g.next[node(sink.Submodel, at, nil)], node(sink.Submodel, at[:i], nil))
				at = at[:i]
			}
		}
	}
	for _, p := range plans {
		for _, sink := range p.Sinks {
			if sink.Device != nil {
				n := loopNode(sink.Submodel, sink.Path, sink.Device)
				g.same[n] = append(g.same[n], sources[sink.Device.AIDSubmodelID]...)
			}
		}
	}
	return g
}

// Leads tells whether a sink of p leads to the AAS element through the
// mappings of the graph's plans, where a write to a device also leads to
// what is read from its asset.
func (g Graph) Leads(p *Plan, submodel, path string) bool {
	to := node(submodel, path, nil)
	return slices.ContainsFunc(p.Sinks, func(sink Sink) bool {
		return g.reaches(loopNode(sink.Submodel, sink.Path, sink.Device), to, true)
	})
}

// reaches tells whether from leads to to, with same through the links of
// each device sink to its asset's sources.
func (g Graph) reaches(from, to string, same bool) bool {
	seen, todo := map[string]bool{from: true}, []string{from}
	for len(todo) > 0 {
		n := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if n == to {
			return true
		}
		next := g.next[n]
		if same {
			next = slices.Concat(next, g.same[n])
		}
		for _, m := range next {
			if !seen[m] {
				seen[m] = true
				todo = append(todo, m)
			}
		}
	}
	return false
}

// checkCycles makes a plan that writes to devices invalid if it is part of
// a cycle of the AIMC's mappings: each links each of its sources to each of
// its sinks, by element. All plans of an AIMC run on one replica, so the
// check needs no other AIMC.
func checkCycles(plans []Plan) {
	g := NewGraph(plans)
	for i := range plans {
		p := &plans[i]
		if !p.Writes() {
			continue
		}
	edges:
		for _, src := range p.Sources {
			for _, sink := range p.Sinks {
				if g.reaches(loopNode(sink.Submodel, sink.Path, sink.Device), src.Node, false) {
					p.Findings = append(p.Findings, fmt.Sprintf("sink %q leads back to source %q through the mappings of the AIMC, a loop", sink.ID, src.ID))
					break edges
				}
			}
		}
	}
}

func compile(aimcID string, m aimc.Mapping, get Getter, options Options) (Plan, []any) {
	if reserved := options.Companion.Submodel; reserved != "" {
		read := get
		get = func(id string) (types.ISubmodel, error) {
			if id == reserved {
				return nil, errors.New("reserved dataQuality submodel")
			}
			return read(id)
		}
	}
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
	reads := func(id string) {
		// Companion events cannot repair a forbidden mapping reference.
		if id != options.Companion.Submodel {
			add(&p.Reads, id)
		}
	}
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
		if limits, ok := options.Freshness[p.ID][src.ID]; ok {
			src.Freshness = limits
			inputs = append(inputs, src.ID, limits)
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
		device, isDevice, err := aid.SinkAt(sm, target)
		if err == nil && isDevice && device.BACnet != nil {
			err = device.BindBACnet(options.BACnet)
		}
		if err == nil && isDevice && device.CAN != nil {
			err = device.BindCAN(options.CAN, true)
		}
		switch {
		case err != nil:
			fail("sink %q: %v", s.ID, err)
			reads(target.SubmodelID)
			continue
		case isDevice:
			reads(target.SubmodelID)
			if err := checkDeviceSink(device); err != nil {
				fail("sink %q: %v", s.ID, err)
				continue
			}
			inputs = append(inputs, device.Binding, jsonable(device.Endpoint), jsonable(device.Definition))
			name := aasutil.IDShort(device.Definition)
			if device.CAN != nil && len(device.Keys) > 0 {
				name += "." + target.Keys[len(target.Keys)-1].Value()
			}
			p.Sinks = append(p.Sinks, Sink{ID: s.ID, Submodel: target.SubmodelID, Path: target.Path(),
				IDShort: name, Device: device})
			continue
		case aid.InActions(sm, target):
			fail("sink %q: AID 1.2 defines no actions, so an action can not be a sink yet", s.ID)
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

	devices := 0
	for _, s := range p.Sinks {
		if s.Device != nil {
			devices++
		}
	}
	switch {
	case devices > 0 && devices < len(p.Sinks):
		fail("the sinks of a mapping are all AID properties or all AAS elements; one that writes to both is two mappings")
	case devices > 0:
		checkWrites(&p, m, options, fail)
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

// checkDeviceSink checks what a device sink can be.
func checkDeviceSink(d *aid.Property) error {
	if err := checkSecurity(d); err != nil {
		return err
	}
	switch {
	case len(d.Keys) > 0 && d.CAN == nil:
		return errors.New("only a top-level property can be written")
	case d.Type != "boolean" && d.Type != "integer" && d.Type != "number" && d.Type != "string":
		return fmt.Errorf("a property of type %q can not be written; it must be boolean, integer, number or string", d.Type)
	case d.Const != "":
		return errors.New("a property with const can not be written")
	case !slices.Contains([]string{aid.BindingHTTP, aid.BindingMQTT, aid.BindingModbus, aid.BindingOPCUA, aid.BindingSNMP, aid.BindingIOLink, aid.BindingBACnet, aid.BindingS7, aid.BindingENIP, aid.BindingCAN}, d.Binding):
		return fmt.Errorf("the %s binding is not supported yet", d.Binding)
	}
	return nil
}

// checkWrites checks a plan that writes to devices against the operator's
// allowance and the event source.
func checkWrites(p *Plan, m aimc.Mapping, options Options, fail func(string, ...any)) {
	p.Ordered = m.Ordered
	for _, sink := range p.Sinks {
		d := sink.Device
		var allow *WriteAllow
		// The entry that allows the sink wins; else the one that comes
		// closest, for the finding: at the device's origin, then listing
		// the property, then listing the sources' submodels.
		best := -1
		for i, a := range options.Writes {
			if a.AID != d.AIDSubmodelID || a.Interface != d.Interface {
				continue
			}
			rank := 0
			if WriteOrigin(a.Origin) == DeviceOrigin(d) {
				rank = 1
				if len(a.Properties) == 0 || slices.Contains(a.Properties, sink.IDShort) {
					rank = 2
					if !slices.ContainsFunc(p.Sources, func(src Source) bool { return !slices.Contains(a.From, src.submodel()) }) {
						rank = 3
					}
				}
			}
			if rank > best {
				allow, best = &options.Writes[i], rank
			}
			if rank == 3 {
				break
			}
		}
		switch {
		case allow == nil:
			fail("sink %q: devices.writes.allow does not allow writes to interface %s of AID %s", sink.ID, d.Interface, d.AIDSubmodelID)
			continue
		case WriteOrigin(allow.Origin) != DeviceOrigin(d):
			fail("sink %q: devices.writes.allow allows writes to interface %s at %s, not at %s", sink.ID, d.Interface, allow.Origin, DeviceOrigin(d))
			continue
		case len(allow.Properties) > 0 && !slices.Contains(allow.Properties, sink.IDShort):
			fail("sink %q: devices.writes.allow does not list property %s of interface %s", sink.ID, sink.IDShort, d.Interface)
			continue
		}
		for _, src := range p.Sources {
			if sm := src.submodel(); !slices.Contains(allow.From, sm) {
				fail("source %q: devices.writes.allow does not list submodel %s in from for interface %s", src.ID, sm, d.Interface)
			}
		}
	}
	for _, src := range p.Sources {
		if src.Device == nil {
			if !options.Events {
				fail("source %q: an AAS source of a mapping that writes to devices follows events, and events.source is none", src.ID)
				break
			}
			if !slices.Contains(p.Follows, src.Submodel) {
				p.Follows = append(p.Follows, src.Submodel)
			}
		}
	}
	if !p.Ordered {
		for i, a := range p.Sinks {
			for _, b := range p.Sinks[i+1:] {
				if node(a.Submodel, a.Path, a.Device) == node(b.Submodel, b.Path, b.Device) {
					fail("sinks %q and %q write the same property, which needs orderRelevant on the Sinks list", a.ID, b.ID)
				}
			}
		}
	}
}

// TelemetryOrigin groups reads and writes by endpoint. CAN ignores the
// AID base and its gateway path identifies the bus.
func TelemetryOrigin(d *aid.Property) string {
	if d.CAN != nil {
		return d.CAN.Origin()
	}
	return secrets.Origin(d.Base)
}

// DeviceOrigin gives the origin a device sink writes to.
func DeviceOrigin(d *aid.Property) string {
	switch {
	case d.CAN != nil:
		return d.CAN.Origin()
	case d.Modbus != nil:
		return WriteOrigin("modbus+tcp://" + d.Modbus.Host)
	case d.OPCUA != nil:
		return WriteOrigin(d.OPCUA.Endpoint)
	case d.Binding == aid.BindingMQTT:
		return WriteOrigin(d.Base)
	}
	return WriteOrigin(d.Href)
}

// WriteOrigin gives the origin of devices.writes.allow: tcp:// is MQTT and
// modbus:// Modbus TCP, as in AIDs.
func WriteOrigin(raw string) string {
	if strings.HasPrefix(raw, "socketcand://") {
		return raw
	}
	o := secrets.Origin(raw)
	for from, to := range map[string]string{"tcp://": "mqtt://", "modbus://": "modbus+tcp://"} {
		if rest, ok := strings.CutPrefix(o, from); ok {
			return to + rest
		}
	}
	return o
}

// CompileOne compiles a mapping configuration that is not stored, such as
// for a dry run. It has no fingerprint.
func CompileOne(element types.ISubmodelElement, get Getter, options Options) Plan {
	p, _ := compile("dry-run", aimc.ParseMapping(0, element), get, options)
	// A loop within the mapping, as Compile finds it.
	plans := []Plan{p}
	checkCycles(plans)
	return plans[0]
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
	if err == nil && isDevice && device.BACnet != nil {
		err = device.BindBACnet(options.BACnet)
	}
	if err == nil && isDevice && device.CAN != nil {
		err = device.BindCAN(options.CAN, false)
	}
	if err != nil {
		return Source{}, target, err
	}
	if interval == 0 {
		interval = options.DefaultPolling
	}
	interval = max(interval, options.MinimumPolling)

	src := Source{ID: id, Node: loopNode(target.SubmodelID, target.Path(), device)}
	switch {
	case !isDevice:
		if _, _, err := target.Resolve(sm); err != nil {
			return Source{}, target, err
		}
		src.Submodel, src.Path, src.Interval = target.SubmodelID, target.Path(), interval
		return src, target, nil
	case device.BACnet != nil && device.BACnet.COV:
		src.Device = device
	case device.Binding == aid.BindingMTConnect, device.Binding == aid.BindingENIP, device.Binding == aid.BindingS7, device.Binding == aid.BindingBACnet, device.Binding == aid.BindingHTTP, device.Binding == aid.BindingModbus, device.Binding == aid.BindingSNMP, device.Binding == aid.BindingIOLink:
		src.Device, src.Interval = device, interval
	case device.Binding == aid.BindingMQTT, device.CAN != nil:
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

// checkSecurity accepts the schemes DataLink can apply yet. OPC UA's and
// SNMP's are checked as the AID is read.
func checkSecurity(p *aid.Property) error {
	if p.OPCUA != nil || p.SNMP != nil {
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
