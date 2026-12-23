// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/gopcua/opcua/ua"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/dryrun"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/opcuasim"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
	"go.yaml.in/yaml/v3"
)

const token = "0123456789abcdef"

// fakeBrowser records the browse and answers with err, or one node, or
// none if empty.
type fakeBrowser struct {
	server     *aid.OPCUA
	node, path string
	broker     *url.URL
	filter     string
	itf        *aid.Property
	err        error
	empty      bool
	wait       chan struct{} // if set, browses wait for it
	entered    chan struct{} // and tell they started waiting
}

func (f *fakeBrowser) BrowseOPCUA(_ context.Context, server *aid.OPCUA, node, path string) ([]endpoint.Node, bool, error) {
	if f.wait != nil {
		f.entered <- struct{}{}
		<-f.wait
		return nil, false, nil
	}
	f.server, f.node, f.path = server, node, path
	if f.err != nil || f.empty {
		return nil, false, f.err
	}
	return []endpoint.Node{{NodeID: "ns=2;s=T", NodeClass: "Variable", Type: "number"}}, true, nil
}

func (f *fakeBrowser) BrowseMQTT(_ context.Context, broker *url.URL, filter string, itf *aid.Property) ([]endpoint.Topic, bool, error) {
	f.broker, f.filter, f.itf = broker, filter, itf
	if f.err != nil || f.empty {
		return []endpoint.Topic{}, false, f.err
	}
	return []endpoint.Topic{{Topic: "pm200/power", Href: "/pm200/power", Type: "number"}}, false, nil
}

// fakeTester records the read or dry run and answers with its fields.
type fakeTester struct {
	ref     types.IReference
	mapping types.ISubmodelElement
	value   any
	err     error
	result  dryrun.Result
	itf     *aid.Property
	wait    chan struct{} // if set, calls wait for it
}

func (f *fakeTester) Interface(_ context.Context, ref types.IReference) (*aid.Property, error) {
	f.ref = ref
	return f.itf, f.err
}

func (f *fakeTester) Read(_ context.Context, ref types.IReference) (any, error) {
	if f.wait != nil {
		<-f.wait
	}
	f.ref = ref
	return f.value, f.err
}

func (f *fakeTester) DryRun(_ context.Context, mapping types.ISubmodelElement, _ map[string]any) dryrun.Result {
	f.mapping = mapping
	return f.result
}

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// handler serves the API with the static token and no plans.
func handler(b Browser) http.Handler {
	return serve(b, &fakeTester{})
}

func serve(b Browser, t Tester) http.Handler {
	return API{Auth: Token(token), Browser: b, Tester: t, Plans: func() []runtime.Status { return nil }, Ready: func() bool { return true }, Reload: func() {}, Log: discard}.Handler()
}

func call(h http.Handler, auth, body string) *httptest.ResponseRecorder {
	return post(h, "/browse", auth, body)
}

func post(h http.Handler, path, auth, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestBrowse(t *testing.T) {
	f := &fakeBrowser{}
	h := handler(f)

	w := call(h, "Bearer "+token, `{"base": "opc.tcp://PM-200.local/ua/"}`)
	var resp browseResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(resp.Nodes) != 1 || resp.Nodes[0].NodeID != "ns=2;s=T" || !resp.Truncated {
		t.Errorf("response %+v", resp)
	}
	if *f.server != (aid.OPCUA{Endpoint: "opc.tcp://pm-200.local:4840/ua", Host: "pm-200.local:4840"}) || f.node != "i=85" || f.path != "/Objects" {
		t.Errorf("browsed %+v %q %q", f.server, f.node, f.path)
	}
	// A node without a path, and one with.
	call(h, "Bearer "+token, `{"base": "opc.tcp://h", "node": "ns=2;s=D"}`)
	if f.node != "ns=2;s=D" || f.path != "" {
		t.Errorf("browsed %q %q", f.node, f.path)
	}
	call(h, "Bearer "+token, `{"base": "opc.tcp://h", "node": "ns=2;s=D", "browsePath": "/Objects/2:D"}`)
	if f.path != "/Objects/2:D" {
		t.Errorf("browsed %q %q", f.node, f.path)
	}

	for _, c := range []struct {
		name, auth, body string
		err              error
		status           int
	}{
		{"no token", "", `{"base": "opc.tcp://h"}`, nil, http.StatusUnauthorized},
		{"wrong token", "Bearer " + token + "x", `{"base": "opc.tcp://h"}`, nil, http.StatusUnauthorized},
		{"not bearer", "Basic " + token, `{"base": "opc.tcp://h"}`, nil, http.StatusUnauthorized},
		{"no JSON", "Bearer " + token, `base`, nil, http.StatusBadRequest},
		{"too large", "Bearer " + token, `{"base": "opc.tcp://h", "pad": "` + strings.Repeat("a", 70<<10) + `"}`, nil, http.StatusBadRequest},
		{"no base", "Bearer " + token, `{}`, nil, http.StatusBadRequest},
		{"HTTP base", "Bearer " + token, `{"base": "http://h"}`, nil, http.StatusBadRequest},
		{"bad node", "Bearer " + token, `{"base": "opc.tcp://h", "node": "ns=x"}`, nil, http.StatusBadRequest},
		{"namespace URI", "Bearer " + token, `{"base": "opc.tcp://h", "node": "nsu=urn:a;s=T"}`, nil, http.StatusBadRequest}, // not yet
		{"relative path", "Bearer " + token, `{"base": "opc.tcp://h", "node": "i=85", "browsePath": "Objects"}`, nil, http.StatusBadRequest},
		{"denied", "Bearer " + token, `{"base": "opc.tcp://h"}`, fmt.Errorf("h:4840: %w", netguard.ErrDenied), http.StatusForbidden},
		{"unknown node", "Bearer " + token, `{"base": "opc.tcp://h"}`, fmt.Errorf("x: %w", endpoint.ErrUnknownNode), http.StatusNotFound},
		{"unreachable", "Bearer " + token, `{"base": "opc.tcp://h"}`, errRefused, http.StatusBadGateway},
	} {
		f.err, f.server = c.err, nil
		w := call(h, c.auth, c.body)
		var e map[string]string
		if w.Code != c.status || json.Unmarshal(w.Body.Bytes(), &e) != nil || e["error"] == "" {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.status)
		}
		if strings.HasSuffix(c.name, "URI") && !strings.Contains(e["error"], "not supported yet") {
			t.Errorf("%s: %s", c.name, e["error"])
		}
		if c.name == "unreachable" && strings.Contains(e["error"], "10.1.2.3") {
			t.Errorf("%s: the error tells the resolved address: %s", c.name, e["error"])
		}
		if c.name == "denied" && strings.Contains(e["error"], "h:4840") {
			t.Errorf("%s: the error tells the address: %s", c.name, e["error"])
		}
		if c.status == http.StatusUnauthorized && (!strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Bearer") || f.server != nil) {
			t.Errorf("%s: browsed without the token", c.name)
		}
	}
}

// TestBrowseLimit: at most maxDeviceCalls browses, reads and dry runs run
// at once; more are refused.
func TestBrowseLimit(t *testing.T) {
	f := &fakeBrowser{wait: make(chan struct{}), entered: make(chan struct{})}
	tester := &fakeTester{}
	h := serve(f, tester)
	done := make(chan int)
	for range maxDeviceCalls {
		go func() { done <- call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`).Code }()
		<-f.entered
	}
	if w := call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`); w.Code != http.StatusTooManyRequests {
		t.Errorf("one more: %d", w.Code)
	}
	if w := post(h, "/read", "Bearer "+token, readBody); w.Code != http.StatusTooManyRequests || tester.ref != nil {
		t.Errorf("a read: %d", w.Code)
	}
	if w := post(h, "/dry-run", "Bearer "+token, dryRunBody); w.Code != http.StatusTooManyRequests || tester.mapping != nil {
		t.Errorf("a dry run: %d", w.Code)
	}
	close(f.wait)
	for range maxDeviceCalls {
		if code := <-done; code != http.StatusOK {
			t.Errorf("a waiting browse: %d", code)
		}
	}
}

func TestBrowseNothing(t *testing.T) {
	h := handler(&fakeBrowser{empty: true})
	w := call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"nodes":[],"truncated":false}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

const (
	readBody   = `{"property": {"type": "ModelReference", "keys": [{"type": "Submodel", "value": "urn:aid"}, {"type": "SubmodelElementCollection", "value": "InterfaceHTTP"}]}}`
	dryRunBody = `{"mapping": {"modelType": "SubmodelElementCollection", "idShort": "m", "value": []}}`
)

func TestRead(t *testing.T) {
	f := &fakeTester{value: 230.5}
	h := serve(&fakeBrowser{}, f)
	w := post(h, "/read", "Bearer "+token, readBody)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"value":230.5}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if keys := f.ref.Keys(); len(keys) != 2 || keys[0].Value() != "urn:aid" {
		t.Errorf("read %+v", keys)
	}
	for _, c := range []struct {
		name, auth, body string
		err              error
		status           int
	}{
		{"no token", "", readBody, nil, http.StatusUnauthorized},
		{"no JSON", "Bearer " + token, `property`, nil, http.StatusBadRequest},
		{"no property", "Bearer " + token, `{}`, nil, http.StatusBadRequest},
		{"no reference", "Bearer " + token, `{"property": "urn:aid"}`, nil, http.StatusBadRequest},
		{"unresolved", "Bearer " + token, readBody, fmt.Errorf("%w: not found", dryrun.ErrUnresolved), http.StatusUnprocessableEntity},
		{"denied", "Bearer " + token, readBody, fmt.Errorf("dial 10.1.2.3:80: %w", netguard.ErrDenied), http.StatusForbidden},
		{"no message", "Bearer " + token, readBody, fmt.Errorf("%w within 10s", dryrun.ErrNoMessage), http.StatusGatewayTimeout},
		{"timeout", "Bearer " + token, readBody, fmt.Errorf("read: %w", context.DeadlineExceeded), http.StatusGatewayTimeout},
		{"Modbus timeout", "Bearer " + token, readBody, &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, http.StatusGatewayTimeout},
		{"OPC UA timeout", "Bearer " + token, readBody, fmt.Errorf("ns=2;s=x: %w", ua.StatusBadTimeout), http.StatusGatewayTimeout},
		{"unreachable", "Bearer " + token, readBody, errRefused, http.StatusBadGateway},
	} {
		f.err, f.ref = c.err, nil
		w := post(h, "/read", c.auth, c.body)
		var e map[string]string
		if w.Code != c.status || json.Unmarshal(w.Body.Bytes(), &e) != nil || e["error"] == "" {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.status)
		}
		if (c.name == "denied" || c.name == "unreachable") && strings.Contains(e["error"], "10.1.2.3") {
			t.Errorf("%s: the error tells the address: %s", c.name, e["error"])
		}
		if c.err == nil && f.ref != nil {
			t.Errorf("%s: read anyway", c.name)
		}
	}
}

func TestDryRun(t *testing.T) {
	f := &fakeTester{result: dryrun.Result{Sources: []dryrun.Value{{ID: "a", Value: 1.5}}, Sinks: []dryrun.Value{{ID: "b", Value: "1.5"}}}}
	h := serve(&fakeBrowser{}, f)
	w := post(h, "/dry-run", "Bearer "+token, dryRunBody)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"sources":[{"id":"a","value":1.5}],"sinks":[{"id":"b","value":"1.5"}]}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f.mapping == nil || *f.mapping.IDShort() != "m" {
		t.Errorf("ran %v", f.mapping)
	}
	f.result = dryrun.Result{Findings: []string{"f"}, Sources: []dryrun.Value{}, Sinks: []dryrun.Value{}}
	if w := post(h, "/dry-run", "Bearer "+token, dryRunBody); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"findings":["f"]`) {
		t.Errorf("findings: %d %s", w.Code, w.Body)
	}
	for name, body := range map[string]string{
		"no JSON":    `mapping`,
		"no mapping": `{}`,
		"no element": `{"mapping": {"modelType": "Submodel", "id": "urn:x"}}`,
		"too large":  `{"mapping": {"modelType": "Blob", "idShort": "b", "contentType": "text/x-lua", "value": "` + strings.Repeat("a", 1<<20) + `"}}`,
	} {
		f.mapping = nil
		if w := post(h, "/dry-run", "Bearer "+token, body); w.Code != http.StatusBadRequest || f.mapping != nil {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := post(h, "/dry-run", "", dryRunBody); w.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", w.Code)
	}
}

func TestOpenAPI(t *testing.T) {
	h := handler(&fakeBrowser{})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil))
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]any
		}
	}
	if err := yaml.Unmarshal(w.Body.Bytes(), &doc); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %v", w.Code, err)
	}
	// The whole document parses, which fails on a key given twice, and each
	// $ref names a component that exists.
	var all map[string]any
	if err := yaml.Unmarshal(w.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	components := all["components"].(map[string]any)
	refs := regexp.MustCompile(`\$ref: ['"]#/components/(\w+)/(\w+)['"]`).FindAllStringSubmatch(w.Body.String(), -1)
	for _, ref := range refs {
		if kind, ok := components[ref[1]].(map[string]any); !ok || kind[ref[2]] == nil {
			t.Errorf("$ref to the missing component %s/%s", ref[1], ref[2])
		}
	}
	if len(refs) < 20 {
		t.Errorf("only %d $refs found", len(refs))
	}
	// Each route of the handler is described.
	for path, method := range map[string]string{"/healthz": "get", "/readyz": "get", "/mappings": "get", "/mappings/{id}": "get", "/reload": "post", "/browse": "post", "/read": "post", "/dry-run": "post"} {
		op, ok := doc.Paths[path][method]
		if !ok {
			t.Errorf("%s %s is not described", method, path)
		}
		// The answers of require.
		for _, code := range []string{"401", "403", "503"} {
			if _, ok := op.Responses[code]; !ok && path != "/healthz" && path != "/readyz" {
				t.Errorf("%s %s has no %s", method, path, code)
			}
		}
	}
	// Other methods and paths are not served.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/browse", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /browse: %d", w.Code)
	}
}

// Follow a monitored item through the real pool, runner and HTTP handler.
func TestMappingObservations(t *testing.T) {
	sim, host, err := opcuasim.NewLocal(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	pool := endpoint.NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), nil, nil, discard)
	defer pool.Close()
	node := &aid.OPCUA{Endpoint: "opc.tcp://" + host, Host: host, NodeID: "ns=2;s=X"}
	src := plan.Source{ID: "x", Device: &aid.Property{Binding: aid.BindingOPCUA, OPCUA: node, Type: "number", Href: node.Endpoint}}
	set := func(code ua.StatusCode, source, server time.Time) {
		dv := &ua.DataValue{Value: ua.MustVariant(42.0), Status: code, SourceTimestamp: source, ServerTimestamp: server}
		dv.UpdateMask()
		sim.Set("X", dv)
	}
	set(ua.StatusUncertain, time.Time{}, time.Time{})
	// Keep the writer stopped so delivery stays pending while evidence changes.
	supervisor := runtime.NewSupervisor(pool, writer.New(nil, 50, discard), discard)
	supervisor.Apply(t.Context(), []plan.Plan{{ID: "p", Sources: []plan.Source{src}, Sinks: []plan.Sink{{ID: "x", ValueType: types.DataTypeDefXSDDouble}}}})
	defer supervisor.StopAll()
	h := API{Plans: supervisor.Status, Auth: Token(token), Log: discard}.Handler()
	type mapping struct {
		SourceValues, SourceFailures map[string]map[string]any
		Outputs                      map[string]runtime.Output
	}
	wait := func(code ua.StatusCode) mapping {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; {
			w := get(h, "/mappings", token)
			var list struct{ Mappings []mapping }
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Mappings) != 1 {
				t.Fatal(w.Code, w.Body)
			}
			m := list.Mappings[0]
			current := m.SourceFailures["x"]
			if current == nil {
				current = m.SourceValues["x"]
			}
			if current["statusCode"] == float64(code) && m.Outputs["x"].Reason != "waiting" {
				return m
			}
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %v: %s", code, w.Body)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	first := wait(ua.StatusUncertain)
	if first.SourceValues != nil || first.SourceFailures["x"]["severity"] != "Uncertain" {
		t.Fatal(first)
	}
	source := time.Date(2026, 12, 1, 8, 0, 0, 123456700, time.UTC)
	set(ua.StatusGoodClamped, source, source.Add(time.Minute))
	good := wait(ua.StatusGoodClamped).SourceValues["x"]
	if good["value"] != 42.0 || good["at"] == nil || good["receivedAt"] == nil || good["severity"] != "Good" ||
		good["sourceTimestamp"] != "2026-12-01T08:00:00.1234567Z" || good["serverTimestamp"] != "2026-12-01T08:01:00.1234567Z" {
		t.Fatal(good)
	}
	// A client that knows only value and at can still read this sample.
	var legacy struct {
		SourceValues map[string]struct {
			Value float64
			At    time.Time
		}
	}
	one := get(h, "/mappings/"+base64.RawURLEncoding.EncodeToString([]byte("p")), token)
	if err := json.Unmarshal(one.Body.Bytes(), &legacy); err != nil || legacy.SourceValues["x"].Value != 42 || legacy.SourceValues["x"].At.IsZero() {
		t.Fatal(err, one.Body)
	}
	set(ua.StatusBadSensorFailure, source.Add(time.Hour), time.Time{})
	bad := wait(ua.StatusBadSensorFailure)
	out := bad.Outputs["x"]
	if out.Quality != "Bad" || out.Reason != "rejectedQuality" || out.LastUsable == nil || out.Pending == nil || *out.Pending != *out.LastUsable || out.Pending.Quality != "Good" || out.Written != nil {
		t.Fatal(out)
	}
	failure := bad.SourceFailures["x"]
	if !maps.Equal(good, bad.SourceValues["x"]) || failure["severity"] != "Bad" || failure["value"] != nil ||
		failure["sourceTimestamp"] != "2026-12-01T09:00:00.1234567Z" || failure["serverTimestamp"] != nil ||
		failure["receivedAt"] == nil || failure["receivedAt"] == good["receivedAt"] || failure["error"] == nil {
		t.Fatal(bad)
	}
	set(ua.StatusOK, time.Time{}, time.Time{})
	recovered := wait(ua.StatusOK)
	one = get(h, "/mappings/"+base64.RawURLEncoding.EncodeToString([]byte("p")), token)
	var single mapping
	if err := json.Unmarshal(one.Body.Bytes(), &single); err != nil || single.Outputs["x"].Quality != "Good" || single.Outputs["x"].Reason != "" || single.Outputs["x"].Sequence <= out.LastUsable.Sequence {
		t.Fatal(err, one.Body)
	}
	v := recovered.SourceValues["x"]
	if recovered.SourceFailures != nil || v["value"] != 42.0 || v["severity"] != "Good" || v["at"] == good["at"] ||
		v["sourceTimestamp"] != nil || v["serverTimestamp"] != nil {
		t.Fatal(recovered)
	}
}

// TestEndpoints: the probes need no token, the status needs the viewer
// role and a discovery the operator role; without authentication, only
// the probes are served.
func TestEndpoints(t *testing.T) {
	ready, reloads := false, 0
	plans := []runtime.Status{{ID: "urn:x/aimc#0", State: "running"}, {ID: "urn:x/aimc#1", State: "invalid", Findings: []string{"f"}}}
	api := API{Plans: func() []runtime.Status { return plans }, Ready: func() bool { return ready }, Reload: func() { reloads++ }, Log: discard}
	is := newIssuer(t)
	api.Auth = is.auth()
	h := api.Handler()
	viewerToken := is.token(t, "RS256", viewer(Viewer))
	operatorToken := is.token(t, "RS256", viewer(Operator))

	if w := get(h, "/healthz", ""); w.Code != http.StatusOK {
		t.Errorf("healthz: %d", w.Code)
	}
	if w := get(h, "/readyz", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("readyz before the discovery: %d", w.Code)
	}
	ready = true
	if w := get(h, "/readyz", ""); w.Code != http.StatusOK {
		t.Errorf("readyz: %d", w.Code)
	}

	w := get(h, "/mappings", viewerToken)
	var list struct{ Mappings []runtime.Status }
	if err := json.Unmarshal(w.Body.Bytes(), &list); w.Code != http.StatusOK || err != nil || len(list.Mappings) != 2 || list.Mappings[1].Findings[0] != "f" {
		t.Fatalf("mappings: %d %s", w.Code, w.Body)
	}
	id := base64.RawURLEncoding.EncodeToString([]byte("urn:x/aimc#0"))
	var one runtime.Status
	if w := get(h, "/mappings/"+id, viewerToken); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &one) != nil || one.State != "running" {
		t.Errorf("one mapping: %d %s", w.Code, w.Body)
	}
	for path, want := range map[string]int{
		"/mappings/" + base64.RawURLEncoding.EncodeToString([]byte("urn:y")): http.StatusNotFound,
		"/mappings/" + base64.URLEncoding.EncodeToString([]byte("urn:y")):    http.StatusNotFound, // padded
		"/mappings/" + id + "=":   http.StatusBadRequest,
		"/mappings/" + id + "%2F": http.StatusBadRequest,
	} {
		if w := get(h, path, viewerToken); w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
	if w := get(h, "/mappings", operatorToken); w.Code != http.StatusForbidden {
		t.Errorf("mappings as operator: %d", w.Code)
	}
	if w := get(h, "/mappings", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("mappings without a token: %d", w.Code)
	}

	reload := func(token string) int {
		r := httptest.NewRequest(http.MethodPost, "/reload", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := reload(viewerToken); code != http.StatusForbidden || reloads != 0 {
		t.Errorf("reload as viewer: %d, %d reloads", code, reloads)
	}
	if code := reload(operatorToken); code != http.StatusAccepted || reloads != 1 {
		t.Errorf("reload as operator: %d, %d reloads", code, reloads)
	}
	for _, path := range []string{"/browse", "/read", "/dry-run"} {
		if w := post(h, path, "Bearer "+viewerToken, `{}`); w.Code != http.StatusForbidden {
			t.Errorf("%s as viewer: %d", path, w.Code)
		}
	}

	// No plans give an empty list, and without authentication only the
	// probes and the description are there.
	plans = nil
	if w := get(h, "/mappings", viewerToken); strings.TrimSpace(w.Body.String()) != `{"mappings":[]}` {
		t.Errorf("no plans: %s", w.Body)
	}
	api.Auth = nil
	h = api.Handler()
	for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusOK, "/openapi.yaml": http.StatusOK, "/mappings": http.StatusNotFound} {
		if w := get(h, path, viewerToken); w.Code != want {
			t.Errorf("without authentication, %s: %d, want %d", path, w.Code, want)
		}
	}
}

// errRefused is a dial to a name that failed, with the address it resolved to.
var errRefused = fmt.Errorf("opcua: %w", &net.OpError{Op: "dial", Net: "tcp",
	Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 4840}, Err: errors.New("connect: connection refused")})

// TestBrowseMQTT: an mqtt:// base browses the broker's topics by filter,
// with the same limit, timeout and answers as OPC UA.
func TestBrowseMQTT(t *testing.T) {
	f := &fakeBrowser{}
	h := handler(f)
	w := call(h, "Bearer "+token, `{"base": "mqtt://broker.local"}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"nodes":[],"topics":[{"topic":"pm200/power","href":"/pm200/power","type":"number"}],"truncated":false}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if f.broker.Host != "broker.local:1883" || f.filter != "#" || len(f.itf.Security) != 0 {
		t.Errorf("browsed %v %q %+v", f.broker, f.filter, f.itf)
	}
	call(h, "Bearer "+token, `{"base": "tcp://broker.local:1884", "filter": "pm200/+/power"}`)
	if f.broker.Host != "broker.local:1884" || f.filter != "pm200/+/power" {
		t.Errorf("browsed %v %q", f.broker, f.filter)
	}
	if w := call(h, "Bearer "+token, `{"base": "mqtts://broker.local"}`); w.Code != http.StatusOK || f.broker.String() != "mqtts://broker.local:8883" {
		t.Errorf("TLS: %d, browsed %v", w.Code, f.broker)
	}
	f.empty = true
	if w := call(h, "Bearer "+token, `{"base": "mqtt://b"}`); !strings.Contains(w.Body.String(), `"topics":[]`) {
		t.Errorf("no topics: %s", w.Body)
	}
	f.empty = false
	if w := call(h, "Bearer "+token, `{"base": "opc.tcp://h"}`); strings.Contains(w.Body.String(), "topics") {
		t.Errorf("OPC UA with topics: %s", w.Body)
	}
	for _, c := range []struct {
		name, body string
		err        error
		status     int
	}{
		{"node", `{"base": "mqtt://b", "node": "i=85"}`, nil, http.StatusBadRequest},
		{"bad filter", `{"base": "mqtt://b", "filter": "pm200#"}`, nil, http.StatusBadRequest},
		{"shared subscription", `{"base": "mqtt://b", "filter": "$share/historian/#"}`, nil, http.StatusBadRequest},
		{"filter for OPC UA", `{"base": "opc.tcp://h", "filter": "#"}`, nil, http.StatusBadRequest},
		{"WebSocket", `{"base": "wss://b"}`, nil, http.StatusBadRequest},
		{"denied", `{"base": "mqtt://b"}`, fmt.Errorf("dial 10.1.2.3:1883: %w", netguard.ErrDenied), http.StatusForbidden},
		{"unreachable", `{"base": "mqtt://b"}`, errRefused, http.StatusBadGateway},
	} {
		f.err = c.err
		w := call(h, "Bearer "+token, c.body)
		if w.Code != c.status || strings.Contains(w.Body.String(), "10.1.2.3") {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.status)
		}
	}
}

const interfaceBody = `{"interface": {"type": "ModelReference", "keys": [{"type": "Submodel", "value": "urn:aid"}, {"type": "SubmodelElementCollection", "value": "InterfaceMQTT"}]}%s}`

// TestBrowseInterface: a stored interface is browsed with its base,
// security and credential.
func TestBrowseInterface(t *testing.T) {
	b, tester := &fakeBrowser{}, &fakeTester{}
	h := serve(b, tester)
	tester.itf = &aid.Property{AIDSubmodelID: "urn:aid", Interface: "InterfaceMQTT", Binding: aid.BindingMQTT, Base: "mqtt://broker.local:1884",
		Security: map[string]string{"basic_sc": "basic"}}
	w := call(h, "Bearer "+token, fmt.Sprintf(interfaceBody, `, "filter": "pm200/#"`))
	if w.Code != http.StatusOK || b.broker.Host != "broker.local:1884" || b.filter != "pm200/#" || b.itf != tester.itf {
		t.Fatalf("%d %s: browsed %v %q %+v", w.Code, w.Body, b.broker, b.filter, b.itf)
	}
	if keys := tester.ref.Keys(); len(keys) != 2 || keys[1].Value() != "InterfaceMQTT" {
		t.Errorf("resolved %+v", keys)
	}
	if call(h, "Bearer "+token, fmt.Sprintf(interfaceBody, "")); b.filter != "#" {
		t.Errorf("default filter %q", b.filter)
	}
	if w := call(h, "Bearer "+token, fmt.Sprintf(interfaceBody, `, "node": "i=85"`)); w.Code != http.StatusBadRequest {
		t.Errorf("node for MQTT: %d %s", w.Code, w.Body)
	}
	server := &aid.OPCUA{Endpoint: "opc.tcp://h:4840", Host: "h:4840", Policy: "p", Mode: 3, Login: &aid.Login{AID: "urn:aid", Interface: "InterfaceOPCUA", Scheme: "login_sc"}}
	tester.itf = &aid.Property{Binding: aid.BindingOPCUA, Base: "opc.tcp://h", OPCUA: server}
	if w := call(h, "Bearer "+token, fmt.Sprintf(interfaceBody, `, "node": "ns=2;s=D"`)); w.Code != http.StatusOK || b.server != server || b.node != "ns=2;s=D" {
		t.Errorf("OPC UA: %d %s, browsed %+v %q", w.Code, w.Body, b.server, b.node)
	}
	for _, c := range []struct {
		name, body string
		err        error
		status     int
		resolved   bool // whether the AAS is read before the answer
	}{
		{"interface and base", fmt.Sprintf(interfaceBody, `, "base": "mqtt://b"`), nil, http.StatusBadRequest, false},
		{"neither", `{"node": "i=85"}`, nil, http.StatusBadRequest, false},
		{"no reference", `{"interface": "urn:aid"}`, nil, http.StatusBadRequest, false},
		{"bad node", fmt.Sprintf(interfaceBody, `, "node": "ns=x"`), nil, http.StatusBadRequest, false},
		{"bad filter", fmt.Sprintf(interfaceBody, `, "filter": "$share/g/#"`), nil, http.StatusBadRequest, false},
		{"bad browsePath", fmt.Sprintf(interfaceBody, `, "node": "i=85", "browsePath": "Objects"`), nil, http.StatusBadRequest, false},
		{"filter for OPC UA", fmt.Sprintf(interfaceBody, `, "filter": "#"`), nil, http.StatusBadRequest, true},
		{"unresolved", fmt.Sprintf(interfaceBody, ""), fmt.Errorf("%w: no AID interface", dryrun.ErrUnresolved), http.StatusUnprocessableEntity, true},
	} {
		tester.err, tester.ref, b.server = c.err, nil, nil
		w := call(h, "Bearer "+token, c.body)
		if w.Code != c.status || b.server != nil || (tester.ref != nil) != c.resolved {
			t.Errorf("%s: %d %s, want %d, browsed %+v, resolved %v", c.name, w.Code, w.Body, c.status, b.server, tester.ref != nil)
		}
	}
}

// Pause one publisher without disconnecting the broker. The other topic
// continues to deliver on the same connection.
func TestMappingMQTTFreshness(t *testing.T) {
	b := mqtttest.New(t, "")
	pool := endpoint.NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), nil, nil, discard)
	defer pool.Close()
	p := plan.Plan{ID: "p"}
	for _, topic := range []string{"power", "current"} {
		p.Sources = append(p.Sources, plan.Source{ID: topic, Freshness: plan.Freshness{MaxSilence: 5 * time.Second}, Device: &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: topic, Type: "number"}})
	}
	r := runtime.Start(t.Context(), p, pool, nil, discard)
	defer r.Stop()
	h := API{Plans: func() []runtime.Status { return []runtime.Status{r.Status()} }, Auth: Token(token), Log: discard}.Handler()
	wait := func(state string) runtime.Status {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); ; {
			w := get(h, "/mappings/"+base64.RawURLEncoding.EncodeToString([]byte(p.ID)), token)
			var st runtime.Status
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &st) != nil {
				t.Fatal(w.Code, w.Body)
			}
			if st.State == state && len(st.SourceValues) == 2 {
				return st
			}
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %s: %s", state, w.Body)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	for range 2 {
		select {
		case <-b.Subscribed:
		case <-time.After(5 * time.Second):
			t.Fatal("missing subscription")
		}
	}
	b.Publish("power", "42")
	b.Publish("current", "0")
	first := wait("running")
	ticker := time.NewTicker(1100 * time.Millisecond)
	defer ticker.Stop()
	for i := 1; i <= 5; i++ {
		<-ticker.C
		b.Publish("current", fmt.Sprint(i))
	}
	st := wait("degraded")
	f := st.SourceFreshness["power"]
	age, err := time.ParseDuration(f.Age)
	if st.Source != "power" || len(st.SourceFreshness) != 1 || f.Reason != "silence" || f.Limit != "5s" || err != nil || age < 5*time.Second || st.SourceValues["power"] != first.SourceValues["power"] || st.SourceValues["current"].Value == 0.0 {
		t.Fatal(st)
	}
	b.Publish("power", "42")
	if st := wait("running"); st.SourceFreshness != nil || !st.SourceValues["power"].At.After(first.SourceValues["power"].At) || b.Connects() != 1 {
		t.Fatal(st, b.Connects())
	}
}
