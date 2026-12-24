// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dryrun

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/aimc"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

const aimcID = "urn:studio:test:sm:asset-interfaces:aimc"

// fakeAAS serves the submodels of Studio's PM-200 demo and fails on writes.
type fakeAAS struct {
	t    *testing.T
	byID map[string]types.ISubmodel
}

func (f fakeAAS) Get(_ context.Context, id string, _ bool) (types.ISubmodel, error) {
	if sm, ok := f.byID[id]; ok {
		return sm, nil
	}
	return nil, fmt.Errorf("submodel not found: %w", aasclient.ErrNotRegistered) // not an outage
}

func (f fakeAAS) List(context.Context, ...string) (map[string][]string, error) {
	return nil, errors.New("not listed")
}

func (f fakeAAS) Value(context.Context, string, string) (types.JsonValue, error) {
	return nil, errors.New("no value")
}

func (f fakeAAS) Patch(context.Context, string, string, types.ISubmodelElement) error {
	f.t.Error("a dry run wrote to the AAS")
	return nil
}

func (f fakeAAS) Where(string) string { return "" }

// fakeSources gives the value or error of each source by its ID, an MQTT
// source's after its subscription. A source with neither sends nothing.
type fakeSources struct {
	mu     sync.Mutex
	values map[string]any
	errs   map[string]error
	read   []plan.Source
	// prepare gives the request for a device sink's value, if set.
	prepare func(*aid.Property, any) *endpoint.Request
	t       *testing.T
}

func (f *fakeSources) Read(_ context.Context, src plan.Source) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = append(f.read, src)
	return f.values[src.ID], f.errs[src.ID]
}

func (f *fakeSources) Prepare(_ context.Context, d *aid.Property, v any) (*endpoint.Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.prepare == nil {
		return nil, errors.New("not written in this test")
	}
	if r := f.prepare(d, v); r != nil {
		return r, nil
	}
	return nil, errors.New("refused")
}

// Send is not part of Sources; a dry run that found it and wrote would fail.
func (f *fakeSources) Send(context.Context, *aid.Property, *endpoint.Request) endpoint.Outcome {
	f.t.Error("a dry run wrote to a device")
	return endpoint.Outcome{}
}

func (f *fakeSources) Subscribe(_ context.Context, src plan.Source, deliver func(any, error)) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = append(f.read, src)
	v, ok := f.values[src.ID]
	if err := f.errs[src.ID]; err != nil || ok {
		go deliver(v, err)
	}
	return func() {}, nil
}

func demo(t *testing.T, sources *fakeSources) (Tester, []types.ISubmodelElement) {
	t.Helper()
	return demoWith(t, sources, nil)
}

// demoWith is demo with the JSON of the environment changed first.
func demoWith(t *testing.T, sources *fakeSources, change func(env map[string]any)) (Tester, []types.ISubmodelElement) {
	t.Helper()
	sources.t = t
	b, err := os.ReadFile("../../testdata/pm-200.json")
	if err != nil {
		t.Fatal(err)
	}
	var j map[string]any
	if err := json.Unmarshal(b, &j); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(j)
	}
	env, err := jsonization.EnvironmentFromJsonable(j)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]types.ISubmodel{}
	for _, sm := range env.Submodels() {
		byID[sm.ID()] = sm
	}
	mappings := aasutil.Children(byID[aimcID].SubmodelElements()[0])
	options := plan.Options{DefaultPolling: 10 * time.Second, MinimumPolling: time.Second,
		Lua: luasandbox.Limits{Timeout: time.Second, CallStackSize: 256, RegistryMaxSize: 65536}}
	return Tester{AAS: fakeAAS{t, byID}, Sources: sources, Options: options}, mappings
}

func values(vs []Value) map[string]Value {
	out := map[string]Value{}
	for _, v := range vs {
		out[v.ID] = v
	}
	return out
}

func TestDryRunTransformation(t *testing.T) {
	sources := &fakeSources{values: map[string]any{"voltage_l1": 230.0, "voltage_l2": 231.0, "voltage_l3": 229.0}}
	tester, mappings := demo(t, sources)
	res := tester.DryRun(context.Background(), mappings[1], nil)
	sinks := values(res.Sinks)
	if res.Error != "" || len(res.Findings) > 0 || len(res.Sources) != 3 || values(res.Sources)["voltage_l2"].Value != 231.0 ||
		sinks["voltage_average"].Value != "230" || sinks["voltage_imbalance"].Value != "0.43478260869565216" {
		t.Errorf("%+v", res)
	}
	if len(sources.read) != 3 || sources.read[0].Device == nil {
		t.Errorf("read %+v", sources.read)
	}
}

// A NaN from a device comes as text, so the answer can be encoded.
func TestDryRunNaN(t *testing.T) {
	tester, mappings := demo(t, &fakeSources{values: map[string]any{"voltage_l1": math.NaN(), "voltage_l2": 231.0, "voltage_l3": 229.0}})
	res := tester.DryRun(context.Background(), mappings[1], nil)
	if _, err := json.Marshal(res); err != nil || values(res.Sources)["voltage_l1"].Value != "NaN" {
		t.Errorf("%v %+v", err, res.Sources)
	}
}

func TestDryRunMQTT(t *testing.T) {
	defer func(w time.Duration) { mqttWait = w }(mqttWait)
	mqttWait = 50 * time.Millisecond
	// No transformation, and energy_total publishes nothing.
	sources := &fakeSources{values: map[string]any{"power_total": 1.5}}
	tester, mappings := demo(t, sources)
	res := tester.DryRun(context.Background(), mappings[0], nil)
	src, sinks := values(res.Sources), values(res.Sinks)
	if res.Error != "" || src["power_total"].Value != 1.5 || sinks["power_total"].Value != "1.5" {
		t.Errorf("%+v", res)
	}
	if !strings.Contains(src["energy_total"].Error, ErrNoMessage.Error()) || sinks["energy_total"] != (Value{ID: "energy_total"}) {
		t.Errorf("the silent source: %+v", res)
	}
}

func TestDryRunErrors(t *testing.T) {
	tester, mappings := demo(t, &fakeSources{errs: map[string]error{"temperature": fmt.Errorf("dial 10.1.2.3:4840: %w", netguard.ErrDenied)}})
	res := tester.DryRun(context.Background(), mappings[3], nil)
	// Without a value, nothing is evaluated.
	if e := values(res.Sources)["temperature"].Error; e != "the address is not on the allowlist" || res.Error != "" || len(res.Sinks) != 2 || res.Sinks[0].Value != nil {
		t.Errorf("denied: %+v", res)
	}
	tester.Sources = &fakeSources{errs: map[string]error{"temperature": &net.OpError{Op: "dial", Net: "tcp",
		Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 4840}, Err: errors.New("connect: connection refused")}}}
	res = tester.DryRun(context.Background(), mappings[3], nil)
	if e := values(res.Sources)["temperature"].Error; e != "dial tcp: connect: connection refused" {
		t.Errorf("refused: %q, not without the resolved address", e)
	}

	tester.Sources = &fakeSources{values: map[string]any{"temperature": "hot"}}
	if res := tester.DryRun(context.Background(), mappings[3], nil); !strings.Contains(res.Error, "compare") || res.Sinks[0].Value != nil {
		t.Errorf("a failing transformation: %+v", res)
	}

	// A value that does not fit the sink's value type.
	tester.Sources = &fakeSources{values: map[string]any{"current_l1": "abc", "current_l2": 1.0}}
	sinks := values(tester.DryRun(context.Background(), mappings[2], nil).Sinks)
	// Without a transformation, the pairs are written apart.
	if !strings.Contains(sinks["current_l1"].Error, "does not fit") || sinks["current_l1"].Value != nil || sinks["current_l2"].Value != "1" {
		t.Errorf("value types: %+v", sinks)
	}
}

func TestDryRunMisfit(t *testing.T) {
	sources := &fakeSources{values: map[string]any{"voltage_l1": 230.0, "voltage_l2": 231.0, "voltage_l3": 229.0}}
	tester, mappings := demo(t, sources)
	// The average, 230, does not fit xs:byte.
	for _, sink := range aimc.ParseMapping(1, mappings[1]).Sinks {
		if sink.ID != "voltage_average" {
			continue
		}
		target, err := aasutil.TargetOf(sink.Ref)
		if err != nil {
			t.Fatal(err)
		}
		element, _, err := target.Resolve(tester.AAS.(fakeAAS).byID[target.SubmodelID])
		if err != nil {
			t.Fatal(err)
		}
		element.(types.IProperty).SetValueType(types.DataTypeDefXSDByte)
	}
	res := tester.DryRun(context.Background(), mappings[1], nil)
	sinks := values(res.Sinks)
	// The writer writes a transformation's results whole or not at all.
	if !strings.Contains(res.Error, "nothing would be written") || !strings.Contains(sinks["voltage_average"].Error, "does not fit") ||
		sinks["voltage_average"].Value != nil || sinks["voltage_imbalance"] != (Value{ID: "voltage_imbalance"}) {
		t.Errorf("%+v", res)
	}
}

func TestDryRunAASSource(t *testing.T) {
	sources := &fakeSources{values: map[string]any{"power_total": 1.5, "energy_total": 2.0}}
	tester, mappings := demo(t, sources)
	// energy_total now reads a stored Property, which DataLink would read
	// with its own identity.
	m := aimc.ParseMapping(0, mappings[0])
	m.Sources[1].Ref.SetKeys(m.Sinks[0].Ref.Keys())
	res := tester.DryRun(context.Background(), mappings[0], nil)
	src, sinks := values(res.Sources), values(res.Sinks)
	if len(res.Findings) > 0 || src["energy_total"].Error != "AAS sources are not read in a dry run; give their values" || src["energy_total"].Value != nil ||
		sinks["power_total"].Value != "1.5" || sinks["energy_total"].Value != nil {
		t.Errorf("%+v", res)
	}
	if len(sources.read) != 1 || sources.read[0].ID != "power_total" {
		t.Errorf("read %+v", sources.read)
	}
	// The caller gives the AAS source's value.
	res = tester.DryRun(context.Background(), mappings[0], map[string]any{"energy_total": 7.0})
	if sinks := values(res.Sinks); res.Error != "" || sinks["energy_total"].Value != "7" {
		t.Errorf("with values: %+v", res)
	}
}

func TestDryRunFindings(t *testing.T) {
	sources := &fakeSources{}
	tester, mappings := demo(t, sources)
	if res := tester.DryRun(context.Background(), types.NewSubmodelElementCollection(), nil); len(res.Findings) == 0 || res.Sources == nil {
		t.Errorf("an empty mapping: %+v", res)
	}
	delete(tester.AAS.(fakeAAS).byID, "urn:studio:test:sm:asset-interfaces:aid")
	res := tester.DryRun(context.Background(), mappings[1], nil)
	if len(res.Findings) != 3 || !strings.Contains(res.Findings[0], "not found") {
		t.Errorf("no AID: %+v", res)
	}
	if len(sources.read) != 0 {
		t.Errorf("an invalid mapping read %+v", sources.read)
	}
}

func TestRead(t *testing.T) {
	sources := &fakeSources{values: map[string]any{"": 230.5}}
	tester, mappings := demo(t, sources)
	m := aimc.ParseMapping(1, mappings[1])
	v, err := tester.Read(context.Background(), m.Sources[0].Ref)
	if err != nil || v != 230.5 || len(sources.read) != 1 || sources.read[0].Device.Href == "" {
		t.Errorf("%v %v %+v", v, err, sources.read)
	}
	// A sink is an AAS element, not an AID property.
	if _, err := tester.Read(context.Background(), m.Sinks[0].Ref); !errors.Is(err, ErrUnresolved) || !strings.Contains(err.Error(), "no AID property") {
		t.Errorf("an AAS element: %v", err)
	}
	delete(tester.AAS.(fakeAAS).byID, "urn:studio:test:sm:asset-interfaces:aid")
	if _, err := tester.Read(context.Background(), m.Sources[0].Ref); !errors.Is(err, ErrUnresolved) || !strings.Contains(err.Error(), "not found") {
		t.Errorf("no AID: %v", err)
	}
	if len(sources.read) != 1 {
		t.Errorf("read %+v", sources.read)
	}
}

func TestDryRunDeviceSink(t *testing.T) {
	sources := &fakeSources{prepare: func(d *aid.Property, v any) *endpoint.Request {
		return &endpoint.Request{Binding: d.Binding, Target: d.Href, Node: d.OPCUA.NodeID, DataType: "Double", Payload: fmt.Sprint(v)}
	}}
	tester, mappings := demoWith(t, sources, turnAround(t, false))
	tester.Options.Writes = []plan.WriteAllow{{AID: "urn:studio:test:sm:asset-interfaces:aid", Interface: "InterfaceOPCUA",
		Origin: "opc.tcp://pm-200.local:4840", From: []string{"urn:studio:test:sm:asset-interfaces:operational-data"}}}
	tester.Options.Events = true
	res := tester.DryRun(context.Background(), mappings[3], map[string]any{"temperature": 42.5})
	sink := values(res.Sinks)["temperature"]
	if len(res.Findings) > 0 || res.Error != "" || sink.Value != 42.5 || sink.Request == nil ||
		sink.Request.Payload != "42.5" || sink.Request.Node != "ns=2;s=Device.Temperature" {
		t.Fatalf("%+v %+v", res, sink.Request)
	}
	if len(sources.read) != 0 {
		t.Errorf("read %+v", sources.read)
	}
}

// In order, a refused sink ends the sequence, as in the writer.
func TestDryRunOrderedRefusal(t *testing.T) {
	calls := 0
	sources := &fakeSources{prepare: func(d *aid.Property, v any) *endpoint.Request {
		if calls++; calls == 1 {
			return nil
		}
		return &endpoint.Request{Binding: d.Binding, Payload: fmt.Sprint(v)}
	}}
	tester, mappings := demoWith(t, sources, turnAround(t, true))
	tester.Options.Writes = []plan.WriteAllow{{AID: "urn:studio:test:sm:asset-interfaces:aid", Interface: "InterfaceOPCUA",
		Origin: "opc.tcp://pm-200.local:4840", From: []string{"urn:studio:test:sm:asset-interfaces:operational-data"}}}
	tester.Options.Events = true
	res := tester.DryRun(context.Background(), mappings[3], map[string]any{"temperature": 42.5})
	if len(res.Findings) > 0 || len(res.Sinks) != 2 {
		t.Fatalf("%+v", res)
	}
	first, second := res.Sinks[0], res.Sinks[1]
	if first.Error != "refused" || second.Request != nil || !strings.Contains(second.Error, "sequence ends at sink "+first.ID) || calls != 1 {
		t.Errorf("%+v %+v, %d prepared", first, second, calls)
	}
}

// unreachable prepares the first sink with a real pool that can not reach
// the OPC UA server, and the others with a fixed request.
type unreachable struct {
	*fakeSources
	pool  *endpoint.Pool
	calls int
	first error
}

func (u *unreachable) Prepare(ctx context.Context, d *aid.Property, v any) (*endpoint.Request, error) {
	if u.calls++; u.calls == 1 {
		// Canceled, so the server's name is not looked up.
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		_, u.first = u.pool.Prepare(ctx, d, v)
		return nil, u.first
	}
	return &endpoint.Request{Binding: d.Binding}, nil
}

// The writer retries a device it could not reach and then writes the
// sinks after it, so an ordered dry run goes on, too.
func TestDryRunOrderedUnreachable(t *testing.T) {
	sources := &fakeSources{}
	tester, mappings := demoWith(t, sources, turnAround(t, true))
	u := &unreachable{fakeSources: sources, pool: endpoint.NewPool(netguard.New(nil), nil, aasclient.Repository{}, slog.New(slog.DiscardHandler))}
	tester.Sources = u
	tester.Options.Writes = []plan.WriteAllow{{AID: "urn:studio:test:sm:asset-interfaces:aid", Interface: "InterfaceOPCUA",
		Origin: "opc.tcp://pm-200.local:4840", From: []string{"urn:studio:test:sm:asset-interfaces:operational-data"}}}
	tester.Options.Events = true
	res := tester.DryRun(context.Background(), mappings[3], map[string]any{"temperature": 42.5})
	if !endpoint.NotSent(u.first) || len(res.Sinks) != 2 {
		t.Fatalf("%v, %+v", u.first, res)
	}
	if second := res.Sinks[1]; second.Request == nil || second.Error != "" {
		t.Errorf("%+v", second)
	}
}

// turnAround turns the demo's OPC UA mapping around: the AAS's Temperature
// to the device; ordered, the sink twice with orderRelevant.
func turnAround(t *testing.T, ordered bool) func(env map[string]any) {
	return func(env map[string]any) {
		m := env["submodels"].([]any)[1].(map[string]any)["submodelElements"].([]any)[0].(map[string]any)["value"].([]any)[3].(map[string]any)
		parts := map[string]map[string]any{}
		for _, e := range m["value"].([]any) {
			parts[e.(map[string]any)["idShort"].(string)] = e.(map[string]any)
		}
		m["value"] = []any{parts["Sources"], parts["Sinks"]}
		parts["Sinks"]["value"] = parts["Sinks"]["value"].([]any)[:1]
		ref := func(list string, name string) map[string]any {
			for _, e := range parts[list]["value"].([]any)[0].(map[string]any)["value"].([]any) {
				if e.(map[string]any)["idShort"] == name {
					return e.(map[string]any)
				}
			}
			t.Fatalf("no %s in %s", name, list)
			return nil
		}
		src, sink := ref("Sources", "Source"), ref("Sinks", "Sink")
		src["value"], sink["value"] = sink["value"], src["value"]
		if ordered {
			var again map[string]any
			b, _ := json.Marshal(parts["Sinks"]["value"].([]any)[0])
			_ = json.Unmarshal(b, &again)
			for _, e := range again["value"].([]any) {
				if e := e.(map[string]any); e["idShort"] == "SinkId" {
					e["value"] = "again"
				}
			}
			parts["Sinks"]["value"] = append(parts["Sinks"]["value"].([]any), again)
			parts["Sinks"]["orderRelevant"] = true
			lua := `function aimc_main(s) return { temperature = s.temperature, again = s.temperature } end`
			parts["Transformation"]["value"] = base64.StdEncoding.EncodeToString([]byte(lua))
			m["value"] = []any{parts["Transformation"], parts["Sources"], parts["Sinks"]}
		}
	}
}

func TestDryRunFailedInputWithDefault(t *testing.T) {
	tester, mappings := demo(t, &fakeSources{values: map[string]any{"voltage_l1": 230.0, "voltage_l2": 230.0}, errs: map[string]error{"voltage_l3": errors.New("offline")}})
	blob := aasutil.Child(aasutil.Children(mappings[1]), "", "Transformation").(types.IBlob)
	for _, tc := range []struct {
		lua         string
		independent any
	}{
		{`function aimc_main(s) return {voltage_average=(s.voltage_l1+s.voltage_l2+(s.voltage_l3 or 0))/3,voltage_imbalance=s.voltage_l1-s.voltage_l2} end`, nil},
		{`function aimc_main(s)
			local r={}
			do r.voltage_average=(s.voltage_l1+s.voltage_l2+(s.voltage_l3 or 0))/3 end
			do r.voltage_imbalance=s.voltage_l1-s.voltage_l2 end
			return r
		end`, "0"},
	} {
		blob.SetValue([]byte(tc.lua))
		res := tester.DryRun(t.Context(), mappings[1], nil)
		sinks := values(res.Sinks)
		if len(res.Findings) > 0 || res.Error != "" || values(res.Sources)["voltage_l3"].Error == "" || sinks["voltage_average"].Value != nil || sinks["voltage_imbalance"].Value != tc.independent {
			t.Fatal(res)
		}
	}
}

func TestDryRunIncompleteDirectSequence(t *testing.T) {
	calls := 0
	sources := &fakeSources{prepare: func(_ *aid.Property, _ any) *endpoint.Request { calls++; return &endpoint.Request{} }}
	tester, mappings := demoWith(t, sources, func(env map[string]any) {
		turnAround(t, true)(env)
		m := env["submodels"].([]any)[1].(map[string]any)["submodelElements"].([]any)[0].(map[string]any)["value"].([]any)[3].(map[string]any)
		parts := m["value"].([]any)[1:] // remove the transformation
		m["value"] = parts
		list := parts[0].(map[string]any)
		items := list["value"].([]any)
		var again map[string]any
		data, _ := json.Marshal(items[0])
		_ = json.Unmarshal(data, &again)
		for _, e := range again["value"].([]any) {
			if e := e.(map[string]any); e["idShort"] == "SourceId" {
				e["value"] = "again"
			}
		}
		list["value"] = append(items, again)
	})
	tester.Options.Writes = []plan.WriteAllow{{AID: "urn:studio:test:sm:asset-interfaces:aid", Interface: "InterfaceOPCUA",
		Origin: "opc.tcp://pm-200.local:4840", From: []string{"urn:studio:test:sm:asset-interfaces:operational-data"}}}
	tester.Options.Events = true
	inputs := map[string]any{"again": 42.5}
	res := tester.DryRun(t.Context(), mappings[3], inputs)
	if len(res.Findings) > 0 || len(res.Sinks) != 2 || res.Sinks[1].Request != nil || calls != 0 {
		t.Fatal(res, calls)
	}
	inputs["temperature"] = 40.0
	if res := tester.DryRun(t.Context(), mappings[3], inputs); calls != 2 {
		t.Fatal(res, calls)
	}
}

func TestReservedCompanionStopsDryRun(t *testing.T) {
	sources := &fakeSources{}
	tester, mappings := demo(t, sources)
	tester.Options.Companion.Submodel = "urn:studio:test:sm:asset-interfaces:operational-data"
	result := tester.DryRun(t.Context(), mappings[1], nil)
	if !strings.Contains(strings.Join(result.Findings, " "), "reserved dataQuality submodel") || len(sources.read) != 0 {
		t.Fatal(result.Findings, sources.read)
	}
}
