// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

const mtCurrent = `<?xml version="1.0"?>
<MTConnectStreams xmlns="urn:mtconnect.org:MTConnectStreams:2.7">
<Header/><Streams><DeviceStream name="lathe"><ComponentStream>
<Samples><RotaryVelocity name="speed" dataItemId="S1"> 1200.5 </RotaryVelocity>
<Load dataItemId="S2">UNAVAILABLE</Load><Load dataItemId="series" sampleCount="1">5</Load></Samples>
<Events><Block dataItemId="block">N10 &amp; N20</Block>
<VariableDataSet dataItemId="set"><Entry key="k">1</Entry></VariableDataSet>
<PowerState dataItemId="dup">ON</PowerState></Events>
<Condition><Normal dataItemId="level"/><Unavailable dataItemId="alarm"/><Fault dataItemId="fault">UNAVAILABLE</Fault></Condition>
</ComponentStream></DeviceStream><DeviceStream name="mill"><ComponentStream>
<Events><PartCount dataItemId="parts">0</PartCount><PowerState dataItemId="dup">OFF</PowerState></Events>
</ComponentStream></DeviceStream></Streams></MTConnectStreams>`

func TestMTConnectSnapshot(t *testing.T) {
	snapshot, err := parseMTConnect([]byte(mtCurrent))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id, typ string
		want    any
	}{
		{"S1", "number", 1200.5}, {"parts", "integer", 0.0}, {"block", "string", "N10 & N20"}, {"level", "string", "Normal"}, {"fault", "string", "Fault"},
		{"S2", "string", nil}, {"alarm", "string", nil}, {"dup", "string", nil}, {"set", "string", nil}, {"series", "string", nil},
		{"speed", "string", nil}, {"s1", "number", nil}, {"S1", "integer", nil},
	} {
		v, err := snapshot.value(test.id, test.typ)
		if (err == nil) != (test.want != nil) || v != test.want {
			t.Errorf("%s: %v, %v", test.id, v, err)
		}
	}
	if _, err := parseMTConnect([]byte("\uFEFF" + mtCurrent)); err != nil {
		t.Errorf("UTF-8 BOM: %v", err)
	}
	for _, bad := range []string{"<MTConnectError/>", "<html/>", mtCurrent[:len(mtCurrent)-10], "bad" + mtCurrent, mtCurrent + "bad", mtCurrent + mtCurrent} {
		if _, err := parseMTConnect([]byte(bad)); err == nil {
			t.Error("accepted invalid XML response")
		}
	}
}

func TestMTConnectHTTP(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		user, password, ok := r.BasicAuth()
		if !ok || user != "operator" || password != "test" || r.Method != "GET" || r.RequestURI != "/OKUMA/current" || r.Header.Get("Accept") != "application/xml" {
			t.Error("unexpected request")
			w.WriteHeader(400)
			return
		}
		_, _ = fmt.Fprint(w, mtCurrent)
	}))
	defer server.Close()
	t.Setenv("MT_USER", "operator")
	t.Setenv("MT_PASSWORD", "test")
	pool := localPool()
	pool.secrets = secrets.Store{{AID: "urn:aid", Interface: "Machine", Origin: server.URL, Scheme: "basic", Username: secrets.Secret{Env: "MT_USER"}, Password: secrets.Secret{Env: "MT_PASSWORD"}}}
	d := aid.Property{AIDSubmodelID: "urn:aid", Interface: "Machine", Binding: aid.BindingMTConnect, Method: "GET", Href: server.URL + "/OKUMA/current", ContentType: "application/xml", Type: "number", MTConnectID: "S1", Security: map[string]string{"basic": "basic"}}
	src := plan.Source{Device: &d}
	raw, err := pool.fetch(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	key := requestKey(src)
	if got, err := decode(src, raw); err != nil || got != 1200.5 {
		t.Fatal(got, err)
	}
	d.MTConnectID = "S2"
	if got, err := decode(src, raw); got != nil || err == nil || !strings.Contains(err.Error(), "UNAVAILABLE") {
		t.Fatal(got, err)
	}
	if requestKey(src) != key {
		t.Error("different data items should share a poll")
	}
	d.Binding = aid.BindingHTTP
	if requestKey(src) == key {
		t.Error("HTTP and MTConnect decode different response types")
	}
	d.Binding = aid.BindingMTConnect
	denied := NewPool(netguard.New(nil), pool.secrets, pool.aas, pool.log)
	if _, err := denied.Read(t.Context(), src); !errors.Is(err, netguard.ErrDenied) {
		t.Fatal(err)
	}
	pool.secrets[0].Origin = "http://other"
	if _, err := pool.Read(t.Context(), src); err == nil || count.Load() != 1 {
		t.Fatalf("wrong origin: %v, %d requests", err, count.Load())
	}
}

// Optional interoperability check against the local C++ reference agent.
func TestMTConnectReferenceAgent(t *testing.T) {
	if os.Getenv("DATALINK_TEST_MTCONNECT") != "1" {
		t.Skip("requires the OKUMA demo agent on loopback")
	}
	pool := localPool()
	d := &aid.Property{Binding: aid.BindingMTConnect, Method: "GET", Href: "http://127.0.0.1:15049/OKUMA/current", ContentType: "application/xml", Type: "number", MTConnectID: "LS1speed"}
	got, err := pool.Read(t.Context(), plan.Source{Device: d})
	if err != nil || got != 1200.0 {
		t.Fatalf("spindle speed: %v, %v", got, err)
	}
}
