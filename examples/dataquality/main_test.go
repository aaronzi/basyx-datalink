// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-aascw/aas-core3.2-golang/verification"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

const companion = "https://example.org/quality"

var meter = dq.Address{Submodel: "https://example.org/data", Path: "Reading"}
var other = dq.Address{Submodel: "https://example.org/meter/β?slot=1#lab", Path: "Channels[0].Reading"}

func models(t testing.TB, paths ...string) map[string]types.ISubmodel {
	t.Helper()
	subs := map[string]types.ISubmodel{}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var raw any
		if err = json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		env, err := jsonization.EnvironmentFromJsonable(raw)
		if err != nil {
			t.Fatal(err)
		}
		verification.Verify(env, func(e *verification.VerificationError) bool { t.Fatalf("%s: %v", path, e); return true })
		for _, sm := range env.Submodels() {
			subs[sm.ID()] = sm
		}
	}
	return subs
}

func TestTemplateAndInstance(t *testing.T) {
	template := models(t, "template.json")[dq.Namespace+"Template"]
	if template.KindOrDefault() != types.ModellingKindTemplate || aasutil.SemanticID(template) != dq.Namespace+"Submodel" {
		t.Fatal("wrong template")
	}
	prototype := template.SubmodelElements()[0]
	for i, e := range append([]types.ISubmodelElement{prototype}, aasutil.Children(prototype)...) {
		q := e.Qualifiers()[0]
		if q.KindOrDefault() != types.QualifierKindTemplateQualifier || q.Type() != "SMT/Cardinality" || *q.Value() != []string{"OneToMany", "One", "One"}[i] || aasutil.SemanticID(e) != dq.Namespace+[]string{"Entry", "Target", "Snapshot"}[i] {
			t.Fatal(q)
		}
	}
	subs := models(t, "../../docs/freshness-example.json", "instance.json")
	sm := subs[companion]
	entries, ok := dq.Entries(sm, companion)
	if !ok || len(entries) != 2 || len(entries["Meter"].Snapshot.Value()) != 0 {
		t.Fatal("invalid companion")
	}
	for name, addr := range map[string]dq.Address{"Meter": meter, "Other": other} {
		p, ok := entries[name].Resolve(subs[addr.Submodel], addr)
		if !ok || aasutil.IDShort(p) != "Reading" || p.ValueType() != types.DataTypeDefXSDDouble {
			t.Fatal(name)
		}
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if r := dq.Read(entries["Other"], subs[other.Submodel], other, at, 0); r.State != "usableSnapshot" {
		t.Fatal(r)
	}
	if r := dq.Read(entries["Other"], subs[other.Submodel], other, at.Add(5*time.Second), 0); r.State != "stale" {
		t.Fatal(r)
	}
	cfg, err := config.Load("datalink.yaml")
	if err != nil {
		t.Fatal(err)
	}
	compile := func(c plan.Companion) plan.Plan {
		plans, err := plan.Compile(subs["https://example.org/aimc"], func(id string) (types.ISubmodel, error) { return subs[id], nil }, plan.Options{Companion: c, Freshness: cfg.Freshness})
		if err != nil || len(plans) != 1 {
			t.Fatal(err)
		}
		return plans[0]
	}
	p, base := compile(cfg.DataQuality), compile(plan.Companion{})
	if len(p.Findings) > 0 || len(p.Sources) != 3 || len(p.Sinks) != 3 || p.Sinks[0].Entry != "Meter" || p.Writes() || p.Script != nil {
		t.Fatal(p)
	}
	for i, s := range p.Sinks {
		s.Entry = ""
		if s != base.Sinks[i] || s.Path != []string{"Reading", "MeasuredAt", "Quality"}[i] || p.Sources[i].Device.Href != "demo/sample" {
			t.Fatal(s)
		}
	}
	c := cfg.DataQuality
	c.Submodel = "https://example.org/aid"
	if len(compile(c).Findings) == 0 {
		t.Fatal("reserved source")
	}
	c.Submodel = meter.Submodel
	if len(compile(c).Findings) == 0 {
		t.Fatal("reserved sink")
	}
	c = cfg.DataQuality
	b := c.Entries["Meter"]
	b.Mapping += "#1"
	c.Entries["Meter"] = b
	if len(compile(c).Findings) == 0 {
		t.Fatal("duplicate writer")
	}
}

func TestExactTarget(t *testing.T) {
	for _, mutate := range []func(types.IReference){
		func(r types.IReference) { r.Keys()[3].SetValue("reading") },
		func(r types.IReference) { r.Keys()[2].SetValue("00") },
		func(r types.IReference) { r.Keys()[2].SetValue("1") },
		func(r types.IReference) { r.Keys()[2].SetType(types.KeyTypesSubmodelElementList) },
		func(r types.IReference) { r.Keys()[3].SetType(types.KeyTypesRange) },
		func(r types.IReference) { r.SetType(types.ReferenceTypesExternalReference) },
		func(r types.IReference) {
			r.Keys()[0].SetValue(meter.Submodel)
			r.SetKeys([]types.IKey{r.Keys()[0], r.Keys()[3]})
		},
	} {
		subs := models(t, "instance.json")
		sm := subs[companion]
		ref := aasutil.Children(sm.SubmodelElements()[1])[0].(types.IReferenceElement).Value()
		mutate(ref)
		if entries, ok := dq.Entries(sm, companion); ok {
			if _, ok = entries["Other"].Resolve(subs[other.Submodel], other); ok {
				t.Fatal("accepted altered key")
			}
		}
	}
}

func TestContradictoryListType(t *testing.T) {
	subs := models(t, "instance.json")
	entries, _ := dq.Entries(subs[companion], companion)
	target := subs[other.Submodel]
	target.SubmodelElements()[0].(types.ISubmodelElementList).SetTypeValueListElement(types.AASSubmodelElementsProperty)
	if _, ok := entries["Other"].Resolve(target, other); ok {
		t.Fatal("accepted a collection in a list of Properties")
	}
}

func TestAmbiguousTarget(t *testing.T) {
	subs := models(t, "instance.json")
	entries, _ := dq.Entries(subs[companion], companion)
	target := subs[other.Submodel]
	list := target.SubmodelElements()[0]
	group := aasutil.Children(list)[0].(types.ISubmodelElementCollection)
	leaf := group.Value()[0]
	group.SetValue([]types.ISubmodelElement{leaf, leaf})
	if _, ok := entries["Other"].Resolve(target, other); ok {
		t.Fatal("duplicate Property")
	}
	group.SetValue([]types.ISubmodelElement{leaf})
	target.SetSubmodelElements([]types.ISubmodelElement{list, list})
	if _, ok := entries["Other"].Resolve(target, other); ok {
		t.Fatal("duplicate ancestor")
	}
}

// Part 2 v3.2.1 SSP-001, GetSubmodelById and PutSubmodelElementByPath.
func TestReader(t *testing.T) {
	subs := models(t, "instance.json")
	now := time.Now().UTC()
	o := dq.Observation{Quality: "Unknown", Freshness: "fresh", ReceivedAt: now, EvaluatedAt: now, ValidUntil: now.Add(time.Minute), Inputs: []dq.Input{{Quality: "Unknown", ReceivedAt: now, MaxSilence: time.Minute}}}
	snap := dq.Snapshot{Target: other, ValueType: "xs:double", Current: o, LastUsable: &o, SameValue: true, Written: &dq.Success{Observation: o, Value: "22", WrittenAt: now}, PublishedAt: now}
	var mu sync.Mutex
	mux := http.NewServeMux()
	path := func(id string) string { return "/submodels/" + base64.RawURLEncoding.EncodeToString([]byte(id)) }
	for id, sm := range subs {
		mux.HandleFunc("GET "+path(id), func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			obj, err := jsonization.ToJsonable(sm)
			if err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			if err = json.NewEncoder(w).Encode(obj); err != nil {
				t.Error(err)
			}
		})
	}
	var puts atomic.Int32
	mux.HandleFunc("PUT "+path(companion)+"/submodel-elements/Other.Snapshot", func(w http.ResponseWriter, r *http.Request) {
		puts.Add(1)
		if r.Header.Get("If-Match") != "*" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("expected conditional deep PUT")
		}
		var body any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		v, err := jsonization.SubmodelElementCollectionFromJsonable(body)
		if err != nil || aasutil.IDShort(v) != "Snapshot" {
			t.Error("expected a Snapshot collection", err)
			return
		}
		mu.Lock()
		aasutil.Children(subs[companion].SubmodelElements()[1])[1] = v
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	repo := aasclient.Repository{Server: client.Server{HTTPClient: dq.Client(server.Client()), BaseURL: server.URL}}
	if err := repo.Replace(t.Context(), companion, "Other.Snapshot", element(t, snap)); err != nil || puts.Load() != 1 {
		t.Fatal(err, puts.Load())
	}
	for _, tc := range []struct {
		name string
		addr dq.Address
		want string
	}{{"Other", other, "usableSnapshot"}, {"Meter", other, "unknown"}, {"Other", meter, "unknown"}} {
		result := read(server.URL, companion, tc.name, tc.addr, 0)
		if result.State != tc.want || result.ScalarIdentity != "unknown" {
			t.Fatal(result)
		}
	}
}

func TestConfiguration(t *testing.T) {
	raw, err := os.ReadFile("datalink.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for i, bad := range []string{
		strings.Replace(string(raw), "true", "false", 1),
		strings.Replace(string(raw), "path: Reading", "path: Reading[01]", 1),
		strings.Replace(string(raw), meter.Submodel, companion, 1),
		strings.Replace(string(raw), "Meter:", "Meter.Snapshot:", 1),
		string(raw) + "    Another:\n      mapping: 'other#0'\n      sink: Other\n      target: {submodel: https://example.org/data, path: Reading}\n",
	} {
		path := fmt.Sprintf("%s/%d.yaml", t.TempDir(), i)
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.Load(path); err == nil {
			t.Fatal(i)
		}
	}
}

func element(t *testing.T, s dq.Snapshot) types.ISubmodelElementCollection {
	t.Helper()
	el, ok := s.Element()
	if !ok {
		t.Fatal("encoding failed")
	}
	return el
}

func field(e types.ISubmodelElement, path ...string) types.IProperty {
	for _, part := range path {
		if part == "" {
			e = aasutil.Children(e)[0]
		} else {
			e = aasutil.Child(aasutil.Children(e), "", part)
		}
	}
	return e.(types.IProperty)
}

func TestReaderRejectsPartialEvidence(t *testing.T) {
	subs := models(t, "instance.json")
	entries, _ := dq.Entries(subs[companion], companion)
	e := entries["Other"]
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	o := dq.Observation{Quality: "Unknown", Freshness: "fresh", ReceivedAt: now, EvaluatedAt: now, ValidUntil: now.Add(time.Minute), Inputs: []dq.Input{{Quality: "Unknown", ReceivedAt: now, MaxSilence: time.Minute}}}
	snap := dq.Snapshot{Target: other, ValueType: "xs:double", Current: o, LastUsable: &o, SameValue: true, Written: &dq.Success{Observation: o, Value: "22", WrittenAt: now}, PublishedAt: now}
	raw := element(t, snap)
	check := func(raw types.ISubmodelElementCollection, at time.Time, bound time.Duration, want string) {
		t.Helper()
		e.Snapshot = raw
		if result := dq.Read(e, subs[other.Submodel], other, at, bound); result.State != want || result.ScalarIdentity != "unknown" {
			t.Fatal(result.State, want)
		}
	}
	for i, mutate := range []func(types.ISubmodelElementCollection){
		func(c types.ISubmodelElementCollection) {
			field(c, "PublishedAt").SetValue(new("2026-01-01T13:00:00+01:00"))
		},
		func(c types.ISubmodelElementCollection) { c.SetValue(c.Value()[1:]) },
		func(c types.ISubmodelElementCollection) { c.SetValue(append(c.Value(), field(c, "SameValue"))) },
		func(c types.ISubmodelElementCollection) { field(c, "SameValue").SetValue(nil) },
		func(c types.ISubmodelElementCollection) { field(c, "SameValue").SetSemanticID(nil) },
		func(c types.ISubmodelElementCollection) {
			field(c, "SameValue").SetValueType(types.DataTypeDefXSDString)
		},
		func(c types.ISubmodelElementCollection) {
			field(c, "Current", "ValidUntil").SetValue(new("2026-01-01T12:01:01Z"))
		},
		func(c types.ISubmodelElementCollection) { field(c, "Current", "Quality").SetValue(new("Bad")) },
		func(c types.ISubmodelElementCollection) {
			field(c, "Written", "Value").SetValueType(types.DataTypeDefXSDFloat)
		},
		func(c types.ISubmodelElementCollection) { field(c, "TargetPath").SetValue(new("Channels[0].reading")) },
		func(c types.ISubmodelElementCollection) { field(c, "Policy", "RequireGood").SetValue(new("true")) },
		func(c types.ISubmodelElementCollection) {
			field(c, "Current", "Inputs", "", "MaxSilenceNs").SetValue(new("0"))
		},
		func(c types.ISubmodelElementCollection) {
			field(c, "Current", "Inputs", "", "MaxSilenceNs").SetIDShort(new("MaxSourceAgeNs"))
		},
		func(c types.ISubmodelElementCollection) { field(c, "PropertyCount").SetValue(new("10")) },
	} {
		t.Log("mutation", i)
		v := element(t, snap)
		mutate(v.Value()[0].(types.ISubmodelElementCollection))
		check(v, now, 0, "unknown")
	}
	// Removing only the optional failure would otherwise look like success.
	filtered := snap
	filtered.Failed = &o
	v := element(t, filtered)
	record := v.Value()[0].(types.ISubmodelElementCollection)
	record.SetValue(slices.DeleteFunc(record.Value(), func(el types.ISubmodelElement) bool { return aasutil.IDShort(el) == "Failed" }))
	check(v, now, 0, "unknown")
	// A rejection must not mask expiry. Neither an explicit stale flag nor
	// a past deadline can make a contradictory record trustworthy.
	rejected := snap
	rejected.Reason = "rejectedQuality"
	rejected.Current.Quality = "Bad"
	rejected.Current.Inputs = []dq.Input{{Quality: "Bad", ReceivedAt: now, MaxSilence: time.Minute}}
	checkHistory := func(s dq.Snapshot, at time.Time, want string) {
		t.Helper()
		check(element(t, s), at, 0, want)
	}
	conflict := snap
	conflict.PublishedAt = now.Add(time.Second)
	conflict.Current.EvaluatedAt = conflict.PublishedAt
	checkHistory(conflict, o.ValidUntil, "unknown")
	checkHistory(rejected, now, "unknown")
	checkHistory(rejected, o.ValidUntil, "stale")
	rejected.Current = dq.Observation{Quality: "unrecognized", Freshness: "stale"}
	checkHistory(rejected, now, "unknown")
	invalid := snap
	invalid.RequireGood = true
	good := o
	good.Quality = "Good"
	good.Inputs = []dq.Input{{Quality: "Good", ReceivedAt: now, MaxSilence: time.Minute}}
	invalid.Current, invalid.LastUsable = good, &good
	invalid.Written = &dq.Success{Observation: good, Value: "22", WrittenAt: now}
	invalid.Written.Quality = "Bad"
	checkHistory(invalid, o.ValidUntil, "unknown")
	invalid.Current.Freshness, invalid.Reason = "stale", "stale"
	checkHistory(invalid, o.ValidUntil, "unknown")

	// A suppressed decision can have older inputs, but its evaluation
	// cannot precede the success that it claims to follow.
	failure := snap
	failure.Reason = "evaluationError"
	failure.Current.ReceivedAt = now.Add(-time.Second)
	failure.Current.Inputs = []dq.Input{{Quality: "Unknown", ReceivedAt: failure.Current.ReceivedAt, MaxSilence: time.Minute}}
	failure.Current.ValidUntil = dq.Deadline(failure.Current.Inputs)
	failure.Current.EvaluatedAt = now.Add(-time.Nanosecond)
	checkHistory(failure, o.ValidUntil, "unknown")
	failure.Current.EvaluatedAt = now
	checkHistory(failure, o.ValidUntil, "stale")
	failure.Current.EvaluatedAt = time.Time{}
	failure.Current.Freshness, failure.Reason = "stale", "stale"
	failure.PublishedAt = o.ValidUntil
	checkHistory(failure, o.ValidUntil, "stale")

	// A stale flag alone proves nothing about the stored reading.
	expiry := snap
	expiry.Current.Freshness, expiry.Reason = "stale", "stale"
	checkHistory(expiry, now, "unknown")
	checkHistory(expiry, o.ValidUntil, "unknown") // impossible at publication
	expiry.Current.ValidUntil = time.Time{}
	checkHistory(expiry, o.ValidUntil, "unknown")
	expiry.PublishedAt = o.ValidUntil
	checkHistory(expiry, o.ValidUntil, "stale")
	expiry.Current.ValidUntil = o.ValidUntil
	checkHistory(expiry, o.ValidUntil, "stale")
	unbounded := dq.Observation{Quality: "Unknown", Freshness: "unknown", ReceivedAt: now, EvaluatedAt: now, Inputs: []dq.Input{{Quality: "Unknown", ReceivedAt: now}}}
	expiry.Current, expiry.LastUsable = unbounded, &unbounded
	expiry.Written = &dq.Success{Observation: unbounded, Value: "22", WrittenAt: now}
	expiry.Current.Freshness = "stale"
	checkHistory(expiry, o.ValidUntil, "unknown")
	// Missing measurement time blocks the attempt. The earlier success
	// still expires at its own source-age deadline.
	timed := o
	timed.SourceTime = now
	timed.Inputs = []dq.Input{{Quality: "Unknown", ReceivedAt: now, SourceTime: now, MaxSourceAge: time.Minute}}
	expiry.PublishedAt = now
	expiry.LastUsable = &timed
	expiry.Written = &dq.Success{Observation: timed, Value: "22", WrittenAt: now}
	expiry.Current.Inputs = []dq.Input{{Quality: "Unknown", ReceivedAt: now, MaxSourceAge: time.Minute}}
	checkHistory(expiry, now, "unknown")
	checkHistory(expiry, o.ValidUntil, "stale")

	// The scalar write can finish after its inputs expire. Its evaluation
	// must still precede expiry and cannot be newer than the latest result.
	w := snap.Written
	w.ReceivedAt = now.Add(-90 * time.Second)
	w.Inputs = []dq.Input{{Quality: "Unknown", ReceivedAt: w.ReceivedAt, MaxSilence: time.Minute}}
	w.ValidUntil = dq.Deadline(w.Inputs)
	w.WrittenAt = now.Add(time.Second)
	snap.PublishedAt = w.WrittenAt
	history := func(at time.Time, want string) {
		w.EvaluatedAt = at
		checkHistory(snap, snap.PublishedAt, want)
	}
	history(w.ReceivedAt, "usableSnapshot")
	history(w.ValidUntil, "unknown")
	history(now, "unknown")
	w.Observation = o
	history(w.WrittenAt, "unknown")
	check(raw, now, -1, "unknown")
	check(raw, o.ValidUntil, time.Second, "unknown")
	check(raw, o.ValidUntil.Add(time.Second), time.Second, "stale")
	check(raw, o.ValidUntil.Add(-2*time.Second), time.Second, "usableSnapshot")
}

func TestBoundedReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			return
		}
		w.(http.Flusher).Flush()
		_, _ = w.Write(make([]byte, 4<<20+1))
	}))
	defer server.Close()
	c := dq.Client(server.Client())
	for _, path := range []string{"/redirect", "/large"} {
		resp, err := c.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if path == "/redirect" && resp.StatusCode != 307 || path == "/large" && err == nil {
			t.Fatal(path, resp.StatusCode, err)
		}
	}
}

// Compare every optional member too. SDK verification alone cannot tell
// whether a valid AAS element conforms to this template.
func TestNativeTemplate(t *testing.T) {
	template := models(t, "template.json")[dq.Namespace+"Template"]
	prototype := aasutil.Children(template.SubmodelElements()[0])[1]
	now := time.Date(2026, 1, 1, 12, 0, 0, 123456789, time.UTC)
	in := dq.Input{Quality: "Good", ReceivedAt: now, SourceTime: now, ServerTime: now, MaxSilence: time.Minute, MaxSourceAge: time.Minute}
	o := dq.Observation{Quality: "Good", Freshness: "fresh", ReceivedAt: now, SourceTime: now, EvaluatedAt: now, ValidUntil: now.Add(time.Minute), Inputs: []dq.Input{in}}
	snap := dq.Snapshot{Target: other, ValueType: "xs:double", Current: o, LastUsable: &o, SameValue: true, Written: &dq.Success{Observation: o, Value: "22", WrittenAt: now}, PublishedAt: now,
		Failed: &o, Active: &o, Pending: &o, Reason: "waiting", RequireGood: true, MaxInputSkew: time.Second}
	var compare func(string, types.ISubmodelElement, types.ISubmodelElement)
	compare = func(parent string, proto, actual types.ISubmodelElement) {
		t.Helper()
		name := aasutil.IDShort(actual)
		if actual.ModelType() != proto.ModelType() || name != aasutil.IDShort(proto) || aasutil.SemanticID(actual) != aasutil.SemanticID(proto) || len(proto.Qualifiers()) != 1 {
			t.Fatalf("template mismatch at %q", name)
		}
		cardinality := "One"
		switch name {
		case "":
			cardinality = "OneToMany"
		case "Record", "ReceivedAt", "SourceTime", "ServerTime", "ValidUntil", "MaxSourceAgeNs", "MaxSilenceNs", "Inputs", "MaxInputSkewNs", "Reason", "LastUsable", "Active", "Pending", "Failed", "Written":
			cardinality = "ZeroToOne"
		case "EvaluatedAt":
			if parent == "Current" {
				cardinality = "ZeroToOne"
			}
		}
		q := proto.Qualifiers()[0]
		if q.KindOrDefault() != types.QualifierKindTemplateQualifier || q.Type() != "SMT/Cardinality" || q.Value() == nil || *q.Value() != cardinality {
			t.Fatal(name, cardinality)
		}
		if name == "Inputs" {
			list := proto.(types.ISubmodelElementList)
			if !list.OrderRelevantOrDefault() || list.TypeValueListElement() != types.AASSubmodelElementsSubmodelElementCollection || !reflect.DeepEqual(list.SemanticIDListElement(), actual.(types.ISubmodelElementList).SemanticIDListElement()) {
				t.Fatal("wrong input list")
			}
		}
		if actual.ModelType() == types.ModelTypeProperty && proto.(types.IProperty).ValueType() != actual.(types.IProperty).ValueType() {
			t.Fatal("wrong type", name)
		}
		want, got := aasutil.Children(proto), aasutil.Children(actual)
		if len(want) != len(got) {
			t.Fatalf("%s has %d children, want %d", name, len(got), len(want))
		}
		for _, child := range got {
			match := want[0]
			if name != "Inputs" {
				match = aasutil.Child(want, "", aasutil.IDShort(child))
			}
			if match == nil {
				t.Fatal("missing", aasutil.IDShort(child))
			}
			compare(name, match, child)
		}
	}
	encoded := element(t, snap)
	compare("Entry", prototype, encoded)
	entry := dq.Entry{Snapshot: encoded}
	if got, ok := entry.Decode(); !ok || !reflect.DeepEqual(got, snap) {
		t.Fatal("lossy native record")
	}
	snap.Current.Inputs = make([]dq.Input, 65)
	if _, ok := snap.Element(); ok {
		t.Fatal("unbounded contributors")
	}
	snap.Current = o
	snap.Written.Value = strings.Repeat("1", 65537)
	if _, ok := snap.Element(); ok {
		t.Fatal("unbounded copied value")
	}
}

func TestReplaceRequiresExistingSlot(t *testing.T) {
	for _, code := range []int{201, 403, 412} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "PUT" || r.Header.Get("If-Match") != "*" {
					t.Error("missing precondition")
				}
				w.WriteHeader(code)
			}))
			defer h.Close()
			repo := aasclient.Repository{Server: client.Server{HTTPClient: dq.Client(h.Client()), BaseURL: h.URL}}
			slot := aasutil.Children(models(t, "instance.json")[companion].SubmodelElements()[0])[1]
			if err := repo.Replace(t.Context(), companion, "Meter.Snapshot", slot); err == nil {
				t.Fatal("reported success", code)
			}
		})
	}
}

func TestCompanionSize(t *testing.T) {
	sm := models(t, "instance.json")[companion]
	entries, ok := dq.Entries(sm, companion)
	if !ok {
		t.Fatal("invalid companion")
	}
	sample, ok := entries["Other"].Decode()
	if !ok {
		t.Fatal("missing record")
	}
	sample.ValueType = "xs:string"
	sample.Written.Value = strings.Repeat("x", 65536)
	large := element(t, sample)
	padding := types.NewExtension("padding")
	padding.SetValue(new(strings.Repeat("x", (4<<20)-(100<<10))))
	sm.SetExtensions([]types.IExtension{padding})
	if entries["Meter"].FitsReplacement(sm, large) {
		t.Fatal("oversized growth")
	}
	if !entries["Other"].FitsReplacement(sm, entries["Other"].Snapshot) {
		t.Fatal("refused healthy sibling")
	}
}

func TestReaderChecksPolicyRejections(t *testing.T) {
	subs := models(t, "instance.json")
	entries, _ := dq.Entries(subs[companion], companion)
	e := entries["Other"]
	s, ok := e.Decode()
	if !ok {
		t.Fatal("missing example")
	}
	check := func(s dq.Snapshot, reason, want string) {
		t.Helper()
		s.Reason = reason
		e.Snapshot = element(t, s)
		if got := dq.Read(e, subs[other.Submodel], other, s.Written.ValidUntil, 0); got.State != want || got.ScalarIdentity != "unknown" {
			t.Fatal(reason, got, want)
		}
	}
	for _, reason := range []string{"missingQuality", "missingTimestamp", "inputSkew", "missingInput", "sourceFailure", "invalid"} {
		check(s, reason, "unknown")
	}
	// A missing input cannot be fresh. Only consistent evidence lets the
	// reader report expiry of the earlier success.
	missing := s
	missing.Current = dq.Observation{Quality: "Unknown", Freshness: "fresh", Inputs: []dq.Input{
		{Quality: "Unknown", MaxSilence: s.Current.Inputs[0].MaxSilence},
	}}
	for _, reason := range []string{"missingInput", "sourceFailure"} {
		missing.Current.Freshness = "fresh"
		check(missing, reason, "unknown")
		missing.Current.Freshness = "unknown"
		check(missing, reason, "stale")
	}

	// A new rejection leaves the previous Good reading's deadline intact.
	t0 := s.PublishedAt
	good := s.Current
	good.Quality, good.SourceTime = "Good", t0
	in := good.Inputs[0]
	in.Quality, in.SourceTime = "Good", t0
	good.Inputs = []dq.Input{in, in}
	s.LastUsable = &good
	s.Written.Observation = good
	s.Current.Inputs = append(s.Current.Inputs, s.Current.Inputs[0])
	s.RequireGood = true
	check(s, "missingQuality", "stale")
	s.Current = good
	check(s, "missingQuality", "unknown")
	s.MaxInputSkew = time.Second
	check(s, "missingTimestamp", "unknown")
	check(s, "inputSkew", "unknown")
	s.Current.Inputs = slices.Clone(good.Inputs)
	s.Current.SourceTime = time.Time{}
	s.Current.Inputs[0].SourceTime = time.Time{}
	check(s, "missingTimestamp", "stale")
	check(s, "inputSkew", "unknown")
	for _, delta := range []time.Duration{time.Second, time.Second + 1} {
		s.Current.SourceTime = t0.Add(-delta)
		s.Current.Inputs[0].SourceTime = s.Current.SourceTime
		want := "unknown"
		if delta > time.Second {
			want = "stale"
		}
		check(s, "inputSkew", want)
	}
}

func TestReaderChecksSourceAgeBeforeExpiry(t *testing.T) {
	subs := models(t, "instance.json")
	entries, _ := dq.Entries(subs[companion], companion)
	e := entries["Other"]
	s, ok := e.Decode()
	if !ok {
		t.Fatal("missing example")
	}
	now := s.PublishedAt
	good := s.Current
	in := good.Inputs[0]
	in.SourceTime, in.MaxSourceAge = now, 10*time.Second
	good.SourceTime, good.Inputs = now, []dq.Input{in, in}
	s.LastUsable = &good
	s.Written.Observation = good
	check := func(reason, want string) {
		t.Helper()
		s.Reason = reason
		e.Snapshot = element(t, s)
		got := dq.Read(e, subs[other.Submodel], other, good.ValidUntil, 0)
		if got.State != want || (got.Snapshot == nil) != (want == "unknown") {
			t.Fatalf("%s with source time %s: got %s, want %s", reason, s.Current.Inputs[1].SourceTime, got.State, want)
		}
	}
	for _, source := range []time.Time{{}, now.Add(time.Nanosecond), now.Add(-in.MaxSourceAge)} {
		s.Current = good
		s.Current.Inputs = slices.Clone(good.Inputs)
		s.Current.Inputs[1].SourceTime = source
		if source.Before(now) {
			s.Current.SourceTime = source
		}
		s.Current.ValidUntil = dq.Deadline(s.Current.Inputs)
		for _, reason := range []string{"waiting", "noResult", "evaluationError", "sequenceBlocked"} {
			check(reason, "unknown")
		}
		// An age rejection can precede the silence deadline. Only the
		// earlier success supplies the deadline for the stored reading.
		s.Current.Freshness = "stale"
		check("stale", "stale")
		s.Current.Freshness = "unknown"
		s.Current.ValidUntil = time.Time{}
		check("sourceFailure", "stale")
		s.Current.Inputs[1].Quality, s.Current.Quality = "Bad", "Bad"
		check("rejectedQuality", "stale")
		s.Current.Freshness = "fresh"
		check("rejectedQuality", "unknown")
	}
	// A rejected sample can arrive on time and expire in the queue.
	// The attempted observation omits ValidUntil even with a known limit.
	for _, reason := range []string{"sourceFailure", "rejectedQuality"} {
		s.Current = good
		s.Current.Inputs = slices.Clone(good.Inputs)
		s.Current.Inputs[1].SourceTime = now.Add(-9 * time.Second)
		s.Current.SourceTime = s.Current.Inputs[1].SourceTime
		if reason == "rejectedQuality" {
			s.Current.Inputs[1].Quality, s.Current.Quality = "Bad", "Bad"
		}
		s.Current.ValidUntil = time.Time{}
		s.PublishedAt = now.Add(time.Second)
		s.Current.EvaluatedAt = s.PublishedAt.Add(-time.Nanosecond)
		check(reason, "stale")
		s.Current.EvaluatedAt = s.PublishedAt
		check(reason, "unknown")
		s.Current.EvaluatedAt = time.Time{}
		check(reason, "unknown")
		s.Current.Freshness = "unknown"
		check(reason, "stale")
	}
	s.Current = good
	check("waiting", "stale")
	s.Current.ValidUntil = time.Time{}
	check("waiting", "unknown")
	s.Current = good
	s.Current.EvaluatedAt, s.PublishedAt = good.ValidUntil, good.ValidUntil
	check("evaluationError", "unknown")
}

func TestMaximumInputSkew(t *testing.T) {
	subs := models(t, "instance.json")
	entries, _ := dq.Entries(subs[companion], companion)
	e := entries["Other"]
	s, ok := e.Decode()
	if !ok {
		t.Fatal("missing example")
	}
	s.MaxInputSkew = math.MaxInt64
	in := s.Current.Inputs[0]
	in.SourceTime = s.PublishedAt
	s.Current.Inputs = []dq.Input{in, in}
	oldest := s.PublishedAt.Add(-s.MaxInputSkew)
	for _, want := range []string{"usableSnapshot", "unknown"} {
		s.Current.SourceTime, s.Current.Inputs[0].SourceTime = oldest, oldest
		s.LastUsable, s.Written.Observation = &s.Current, s.Current
		e.Snapshot = element(t, s)
		if got := dq.Read(e, subs[other.Submodel], other, s.PublishedAt, 0); got.State != want {
			t.Fatalf("oldest %v: got %s, want %s", oldest, got.State, want)
		}
		oldest = oldest.Add(-time.Nanosecond)
	}
}
