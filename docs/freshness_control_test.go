// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package docs_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// All three local field handlers share a broker subscription.
type sources struct {
	*endpoint.Pool
	ready chan struct{}
}

func (s sources) SubscribeSamples(ctx context.Context, src plan.Source, deliver endpoint.Deliver) (func(), error) {
	stop, err := s.Pool.SubscribeSamples(ctx, src, deliver)
	if err == nil {
		select {
		case s.ready <- struct{}{}:
		case <-ctx.Done():
		}
	}
	return stop, err
}

func examplePlan(t *testing.T) plan.Plan {
	t.Helper()
	data, err := os.ReadFile("freshness-example.json")
	if err != nil {
		t.Fatal(err)
	}
	var model any
	if err := json.Unmarshal(data, &model); err != nil {
		t.Fatal(err)
	}
	env, err := jsonization.EnvironmentFromJsonable(model)
	if err != nil {
		t.Fatal(err)
	}
	subs := map[string]types.ISubmodel{}
	for _, s := range env.Submodels() {
		subs[s.ID()] = s
	}
	get := func(id string) (types.ISubmodel, error) {
		if subs[id] == nil {
			return nil, fmt.Errorf("missing submodel %s", id)
		}
		return subs[id], nil
	}
	plans, err := plan.Compile(subs["https://example.org/aimc"], get, plan.Options{})
	if err != nil || len(plans) != 1 {
		t.Fatalf("compile: %v, plans: %v", err, plans)
	}
	p := plans[0]
	if len(p.Findings) != 0 || len(p.Sources) != 3 || len(p.Sinks) != 3 || p.Writes() || p.Script != nil {
		t.Fatalf("%+v", p)
	}

	return p
}

func TestMixedSample(t *testing.T) {
	p := examplePlan(t)
	const topic = "demo/sample"
	broker := mqtttest.New(t, "")
	for _, s := range p.Sources {
		if s.Device == nil || s.Device.Base != "mqtt://broker.invalid:1883" || s.Device.Href != topic || s.Interval != 0 {
			t.Fatalf("unexpected source: %+v", s)
		}
		s.Device.Base = "mqtt://" + broker.Addr
	}

	start := time.Now()
	var mu sync.Mutex
	writes := map[string]string{}
	var expected map[string]string
	applied := map[string]string{}
	mux := http.NewServeMux()
	id := base64.RawURLEncoding.EncodeToString([]byte("https://example.org/data"))
	mux.HandleFunc("PATCH /submodels/"+id+"/submodel-elements/{target}/$value", func(w http.ResponseWriter, r *http.Request) {
		var value any
		if err := json.NewDecoder(r.Body).Decode(&value); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		target := r.PathValue("target")
		t.Logf("PATCH %dms %s %v", time.Since(start).Milliseconds(), target, value)
		// Check each request before a later PATCH can hide a regression.
		if got := fmt.Sprint(value); expected[target] != got {
			t.Errorf("unexpected intermediate PATCH %s=%s, want %v", target, got, expected)
		}
		writes[target] = fmt.Sprint(value)
		applied[target] = writes[target]
		if applied["Reading"] == "22" && applied["Quality"] == "Good" {
			t.Log("replaying separate requests yields 22 with Good")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	repo := aasclient.Repository{Server: client.Server{HTTPClient: server.Client(), BaseURL: server.URL}}
	log := slog.New(slog.DiscardHandler)
	guard := netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}})
	pool := endpoint.NewPool(guard, nil, repo, log)
	defer pool.Close()
	src := sources{pool, make(chan struct{}, 3)}
	sink := writer.New(repo, 50, log)
	go sink.Run(t.Context())
	runner := runtime.Start(t.Context(), p, src, sink, log)
	defer runner.Stop()
	for range p.Sources {
		select {
		case <-src.ready:
		case <-time.After(5 * time.Second):
			t.Fatal(runner.Status())
		}
	}
	select {
	case got := <-broker.Subscribed:
		if got != topic {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal(runner.Status())
	}

	publish := func(reading, stamp, quality string) {
		t.Helper()
		payload := fmt.Sprintf(`{"value":%s,"timestamp":"%s","quality":"%s"}`, reading, stamp, quality)
		t.Logf("INPUT %dms %s", time.Since(start).Milliseconds(), payload)
		want := map[string]string{"Reading": reading, "MeasuredAt": stamp, "Quality": quality}
		mu.Lock()
		expected = want
		mu.Unlock()
		broker.Publish(topic, payload)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			mu.Lock()
			done := maps.Equal(writes, want)
			mu.Unlock()
			if done {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		// Match the Java control's observation window without fixing the order or count.
		time.Sleep(350 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		if !maps.Equal(writes, want) {
			t.Fatalf("got %v, want %v", writes, want)
		}
		clear(writes)
	}
	publish("21.5", "2026-01-01T12:00:00Z", "Good")
	publish("22", "2026-01-01T12:00:01Z", "Bad")
}
