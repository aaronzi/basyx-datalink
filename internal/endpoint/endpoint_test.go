// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

func TestReadHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "meter" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"state": "running", "uptime": 42}`)
	}))
	defer server.Close()
	t.Setenv("PM_USER", "meter")
	t.Setenv("PM_PASSWORD", "secret")
	store := secrets.Store{{
		AID: "urn:aid", Interface: "InterfaceHTTP", Scheme: "basic_sc", Origin: server.URL,
		Username: secrets.Secret{Env: "PM_USER"}, Password: secrets.Secret{Env: "PM_PASSWORD"},
	}}
	src := plan.Source{ID: "state", Device: &aid.Property{
		AIDSubmodelID: "urn:aid", Interface: "InterfaceHTTP", Binding: aid.BindingHTTP,
		Base: server.URL + "/api/", Href: server.URL + "/api/status", Method: "GET",
		Type: "string", Keys: []string{"state"}, Security: map[string]string{"basic_sc": "basic"},
	}}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	allowed := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{}, quiet)
	v, err := allowed.Read(context.Background(), src)
	if err != nil || v != "running" {
		t.Fatalf("got %v, %v", v, err)
	}

	denied := NewPool(netguard.New(nil), store, aasclient.Repository{}, quiet)
	if _, err := denied.Read(context.Background(), src); !errors.Is(err, netguard.ErrDenied) {
		t.Fatalf("got %v, want ErrDenied", err)
	}
}

func TestCredentialStaysAtItsOrigin(t *testing.T) {
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); ok {
			leaked = append(leaked, r.URL.Path)
		}
		_, _ = io.WriteString(w, `1`)
	}))
	defer other.Close()
	device := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Another port of the same host keeps the Authorization header in
		// Go's redirect rules.
		http.Redirect(w, r, other.URL+"/redirected", http.StatusFound)
	}))
	defer device.Close()
	t.Setenv("PM_USER", "meter")
	t.Setenv("PM_PASSWORD", "secret")
	store := secrets.Store{{
		AID: "urn:aid", Interface: "InterfaceHTTP", Scheme: "basic_sc", Origin: device.URL,
		Username: secrets.Secret{Env: "PM_USER"}, Password: secrets.Secret{Env: "PM_PASSWORD"},
	}}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), store, aasclient.Repository{}, quiet)
	read := func(href string) error {
		_, err := pool.Read(context.Background(), plan.Source{ID: "x", Device: &aid.Property{
			AIDSubmodelID: "urn:aid", Interface: "InterfaceHTTP", Binding: aid.BindingHTTP,
			Base: device.URL + "/api/", Href: href, Method: "GET", Type: "number",
			Security: map[string]string{"basic_sc": "basic"},
		}})
		return err
	}
	if err := read(device.URL + "/api/x"); err == nil {
		t.Error("a redirect was followed")
	}
	if err := read(other.URL + "/api/x"); err == nil {
		t.Error("a request to another origin got the credential")
	}
	if len(leaked) != 0 {
		t.Fatalf("the credential reached %v", leaked)
	}
}

func TestDecode(t *testing.T) {
	cases := []struct {
		contentType, typ, payload string
		want                      any
		ok                        bool
	}{
		{"application/json", "number", `230.4`, 230.4, true},
		{"application/json", "integer", `9007199254740991`, 9007199254740991.0, true},
		{"application/json", "integer", `9007199254740993`, nil, false},
		{"application/json; charset=utf-8", "integer", `42`, 42.0, true},
		{"application/json", "integer", `4.2`, nil, false},
		{"text/plain", "number", " 50.01\n", 50.01, true},
		{"text/plain", "boolean", "true", true, true},
		{"", "number", `1`, 1.0, true},
		{"application/json", "number", `"x"`, nil, false},
		{"application/octet-stream", "number", `1`, nil, false},
	}
	for _, c := range cases {
		got, err := Decode(c.contentType, c.typ, nil, []byte(c.payload))
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("Decode(%q, %q, %q): got %v, %v", c.contentType, c.typ, c.payload, got, err)
		}
	}
}

func TestErrorsDoNotQuotePayloads(t *testing.T) {
	_, err := Decode("text/plain", "number", nil, []byte(strings.Repeat("x", maxPayload)))
	if err == nil || len(err.Error()) > 100 {
		t.Fatalf("got %d bytes of error", len(err.Error()))
	}
}

func TestBasicSchemeIsChosenByName(t *testing.T) {
	// A form may name several basic schemes; the credential and the MQTT
	// connection follow the same one.
	d := &aid.Property{Security: map[string]string{"b_sc": "basic", "a_sc": "basic", "nosec_sc": "nosec"}}
	for range 20 { // map order varies
		if got := basicScheme(d); got != "a_sc" {
			t.Fatalf("got %q", got)
		}
	}
}
