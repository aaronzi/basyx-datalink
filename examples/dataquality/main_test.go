// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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

func models(t *testing.T, paths ...string) map[string]types.ISubmodel {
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
	if !ok || len(entries) != 2 {
		t.Fatal("invalid companion")
	}
	for name, addr := range map[string]dq.Address{"Meter": meter, "Other": other} {
		p, ok := entries[name].Resolve(subs[addr.Submodel], addr)
		if !ok || aasutil.IDShort(p) != "Reading" || p.ValueType() != types.DataTypeDefXSDDouble {
			t.Fatal(name)
		}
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

// Part 2 v3.2.1 SSP-001, GetSubmodelById and PatchSubmodelElementByPath-ValueOnly.
func TestReader(t *testing.T) {
	subs := models(t, "instance.json")
	now := time.Now().UTC()
	o := dq.Observation{Quality: "Unknown", Freshness: "fresh", ReceivedAt: now, EvaluatedAt: now, ValidUntil: now.Add(time.Minute), Inputs: []dq.Input{{Quality: "Unknown", ReceivedAt: now, MaxSilence: time.Minute}}}
	snap := dq.Snapshot{Target: other, ValueType: "xs:double", Current: o, LastUsable: &o, SameValue: true, Written: &dq.Success{Observation: o, Value: "22", WrittenAt: now}, PublishedAt: now}
	data, _ := json.Marshal(snap)
	mux := http.NewServeMux()
	path := func(id string) string { return "/submodels/" + base64.RawURLEncoding.EncodeToString([]byte(id)) }
	for id, sm := range subs {
		mux.HandleFunc("GET "+path(id), func(w http.ResponseWriter, _ *http.Request) {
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
	mux.HandleFunc("PATCH "+path(companion)+"/submodel-elements/Other.Snapshot/$value", func(w http.ResponseWriter, r *http.Request) {
		var payload string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload != string(data) {
			t.Error("expected a single JSON string")
		}
		aasutil.Children(subs[companion].SubmodelElements()[1])[1].(types.IProperty).SetValue(&payload)
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	repo := aasclient.Repository{Server: client.Server{HTTPClient: server.Client(), BaseURL: server.URL}}
	p := types.NewProperty(types.DataTypeDefXSDString)
	p.SetValue(new(string(data)))
	p.SetIDShort(new("Snapshot"))
	if err := repo.Patch(t.Context(), companion, "Other.Snapshot", p); err != nil {
		t.Fatal(err)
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

func TestReaderRejectsPartialEvidence(t *testing.T) {
	subs := models(t, "instance.json")
	entries, _ := dq.Entries(subs[companion], companion)
	e := entries["Other"]
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	o := dq.Observation{Quality: "Unknown", Freshness: "fresh", ReceivedAt: now, EvaluatedAt: now, ValidUntil: now.Add(time.Minute), Inputs: []dq.Input{{Quality: "Unknown", ReceivedAt: now, MaxSilence: time.Minute}}}
	snap := dq.Snapshot{Target: other, ValueType: "xs:double", Current: o, LastUsable: &o, SameValue: true, Written: &dq.Success{Observation: o, Value: "22", WrittenAt: now}, PublishedAt: now}
	data, _ := json.Marshal(snap)
	raw := string(data)
	check := func(raw string, at time.Time, bound time.Duration, want string) {
		t.Helper()
		e.Snapshot = raw
		if result := dq.Read(e, subs[other.Submodel], other, at, bound); result.State != want || result.ScalarIdentity != "unknown" {
			t.Fatal(result.State, want)
		}
	}
	for _, bad := range []string{
		strings.ReplaceAll(strings.ReplaceAll(raw, "T12:", "T13:"), "Z", "+01:00"),
		raw[:len(raw)-1], strings.Replace(raw, `"requireGood":false,`, "", 1),
		strings.Replace(raw, `"sameValue":true`, `"sameValue":false,"sameValue":true`, 1),
		strings.ReplaceAll(raw, "12:01:00Z", "12:01:01Z"), strings.ReplaceAll(raw, "Unknown", "Bad"),
		strings.Replace(raw, "xs:double", "xs:float", 1), strings.Replace(raw, "Reading", "reading", 1),
		strings.Replace(raw, `"requireGood":false`, `"requireGood":true`, 1),
		strings.ReplaceAll(raw, `"maxSilenceNs"`, `"maxSourceAgeNs"`),
		strings.ReplaceAll(raw, `"maxSilenceNs":60000000000`, `"maxSilenceNs":0`),
	} {
		check(bad, now, 0, "unknown")
	}
	// A rejection must not mask expiry. Neither an explicit stale flag nor
	// a past deadline can make a contradictory record trustworthy.
	rejected := snap
	rejected.Reason = "rejectedQuality"
	rejected.Current.Quality = "Bad"
	rejected.Current.Inputs = []dq.Input{{Quality: "Bad", ReceivedAt: now, MaxSilence: time.Minute}}
	checkHistory := func(s dq.Snapshot, at time.Time, want string) {
		t.Helper()
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		check(string(b), at, 0, want)
	}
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

	// A stale flag alone proves nothing about the stored reading.
	expiry := snap
	expiry.Current.Freshness, expiry.Reason = "stale", "stale"
	checkHistory(expiry, now, "unknown")
	checkHistory(expiry, o.ValidUntil, "unknown") // impossible at publication
	expiry.PublishedAt = o.ValidUntil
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
