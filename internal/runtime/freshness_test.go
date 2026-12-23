// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/telemetrytest"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

func TestFreshnessSilence(t *testing.T) {
	telemetrytest.Start()
	synctest.Test(t, func(t *testing.T) {
		count := func(result string) float64 {
			return telemetrytest.Value(t, "datalink.freshness.transitions", attribute.String("result", result))
		}
		gauge := func() float64 { return telemetrytest.Value(t, "datalink.sources.stale") }
		initial, expired, ok := gauge(), count("stale"), count("recovered")
		limits := plan.Freshness{MaxSilence: 5 * time.Second}
		p := plan.Plan{Sources: []plan.Source{{ID: "a", Freshness: limits}, {ID: "b", Freshness: limits}}, Sinks: []plan.Sink{{ID: "a"}, {ID: "b"}}}
		src := &twoSources{deliver: map[string]endpoint.Deliver{}}
		sinks := newSinks()
		r := Start(t.Context(), p, src, sinks, quiet)
		defer r.Stop()
		synctest.Wait()
		const tick = 1100 * time.Millisecond
		for range 7 {
			src.send("a", 1.0, nil)
			src.send("b", 2.0, nil)
			synctest.Wait()
			time.Sleep(tick)
		}
		synctest.Wait()
		last := r.Status().SourceValues["a"]
		for range 4 {
			src.send("b", 3.0, nil)
			synctest.Wait()
			time.Sleep(tick)
		}
		// Only b published, and a expired between ticks.
		synctest.Wait()
		st := r.Status()
		f := st.SourceFreshness["a"]
		if st.State != "degraded" || st.Source != "a" || len(st.SourceFreshness) != 1 || f.Reason != "silence" || f.Limit != "5s" || f.Age != "5.5s" || f.Since.Sub(last.At) != 5*time.Second || st.SourceValues["a"] != last || len(st.SourceFailures) != 0 {
			t.Fatal(st)
		}
		start := len(sinks.history)
		src.send("b", 4.0, nil)
		synctest.Wait()
		if !slices.Equal(sinks.history[start:], []any{4.0}) || gauge() != initial+1 || count("stale") != expired+1 {
			t.Fatal(sinks.history[start:], gauge(), count("stale"))
		}
		src.send("a", 1.0, nil)
		synctest.Wait()
		if st := r.Status(); st.State != "running" || st.SourceFreshness != nil || gauge() != initial || count("recovered") != ok+1 {
			t.Fatal(st)
		}
	})
}

func TestFreshnessAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src, sinks := &fakeSources{}, newSinks()
		p := plan.Plan{Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSourceAge: 3 * time.Second}}}, Sinks: []plan.Sink{{ID: "x"}}}
		r := Start(t.Context(), p, src, sinks, quiet)
		defer r.Stop()
		time.Sleep(time.Hour)
		synctest.Wait()
		if st := r.Status(); st.State != "starting" {
			t.Fatal(st)
		}
		send := func(ts time.Time, v float64) Status {
			src.deliver(v, endpoint.Metadata{ReceivedAt: time.Now().UTC(), OPCUAMetadata: &endpoint.OPCUAMetadata{SourceTimestamp: ts, ServerTimestamp: time.Now().UTC(), Severity: "Good"}}, nil)
			synctest.Wait()
			return r.Status()
		}
		ts := time.Now().Add(-time.Second).UTC()
		last := send(ts, 42).SourceValues["x"]
		time.Sleep(2*time.Second - time.Nanosecond)
		synctest.Wait()
		if st := r.Status(); st.State != "running" {
			t.Fatal(st)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		st := r.Status()
		if f := st.SourceFreshness["x"]; st.State != "degraded" || f.Reason != "sourceAge" || f.Age != "3s" || f.Limit != "3s" || last.SourceTimestamp != ts {
			t.Fatal(st)
		}
		for _, test := range []struct {
			ts     time.Time
			reason string
		}{{ts, "sourceAge"}, {time.Time{}, "missingTimestamp"}, {time.Now().Add(time.Second), "futureTimestamp"}, {time.Now().Add(-24 * time.Hour), "sourceAge"}} {
			st = send(test.ts, 90)
			if st.State != "degraded" || st.SourceFreshness["x"].Reason != test.reason || st.SourceValues["x"] != last || st.SourceFailures["x"].SourceTimestamp != test.ts || len(sinks.history) != 1 {
				t.Fatal(st, sinks.history)
			}
		}
		if st := send(time.Now(), 42); st.State != "running" || len(st.SourceFailures) != 0 || st.SourceFreshness != nil || len(sinks.history) != 2 {
			t.Fatal(st)
		}
	})
}

func TestFreshnessStartupAndReload(t *testing.T) {
	telemetrytest.Start()
	synctest.Test(t, func(t *testing.T) {
		gauge := func() float64 { return telemetrytest.Value(t, "datalink.sources.stale") }
		initial := gauge()
		s := NewSupervisor(&fakeSources{}, newSinks(), quiet)
		defer s.StopAll()
		p := plan.Plan{Fingerprint: "a", Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSilence: time.Second}}}}
		s.Apply(t.Context(), []plan.Plan{p})
		time.Sleep(750 * time.Millisecond)
		s.Apply(t.Context(), []plan.Plan{p})
		time.Sleep(250 * time.Millisecond)
		synctest.Wait()
		if st := s.Status()[0]; st.State != "degraded" || st.SourceFreshness["x"].Age != "1s" || len(st.SourceValues) != 0 || gauge() != initial+1 {
			t.Fatal(st)
		}
		p.Fingerprint = "b"
		s.Apply(t.Context(), []plan.Plan{p})
		synctest.Wait()
		if gauge() != initial {
			t.Fatal("stale source survived replacement")
		}
		time.Sleep(500 * time.Millisecond)
		p.Fingerprint = "c"
		p.Sources = []plan.Source{{ID: "x"}}
		s.Apply(t.Context(), []plan.Plan{p})
		synctest.Wait()
		// Change-only sources have no implicit deadline. The old timer must be gone.
		s.runners["c"].send(update{source: "x", value: 1})
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if st := s.Status()[0]; st.State != "running" || st.SourceFreshness != nil || gauge() != initial {
			t.Fatal(st)
		}
	})
}

func TestFreshnessQueue(t *testing.T) {
	for _, capacity := range []int{0, 3} {
		synctest.Test(t, func(t *testing.T) {
			sinks := newSinks()
			sinks.gate = make(chan struct{})
			p := plan.Plan{QueueCapacity: capacity, Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSourceAge: time.Second, MaxSilence: 5 * time.Second}}}, Sinks: []plan.Sink{{ID: "x"}}}
			r := Start(t.Context(), p, &fakeSources{}, sinks, quiet)
			defer r.Stop()
			send := func(v int) {
				r.send(update{source: "x", value: v, meta: endpoint.Metadata{OPCUAMetadata: &endpoint.OPCUAMetadata{SourceTimestamp: time.Now().UTC()}}})
				synctest.Wait()
			}
			send(1)
			send(2)
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if st := r.Status(); st.State != "degraded" || st.SourceFreshness["x"].Reason != "sourceAge" {
				t.Fatal(st)
			}
			close(sinks.gate)
			synctest.Wait()
			if st := r.Status(); st.State != "degraded" || st.SourceValues["x"].Value != 1 || st.Queued != 0 || !slices.Equal(sinks.history, []any{1}) {
				t.Fatal(st, sinks.history)
			}
			send(3)
			if st := r.Status(); st.State != "running" || sinks.get("x") != 3 {
				t.Fatal(st)
			}
		})
	}
}

func TestFreshnessDeviceCalculation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{Script: compile(t, `function aimc_main(s) return {out=s.a+s.b} end`),
			Sources: []plan.Source{{ID: "a", Freshness: plan.Freshness{MaxSilence: time.Second}}, {ID: "b"}},
			Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/out", Method: "PUT"}}}}
		devices := &fakeDevices{fakeSinks: newSinks()}
		r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
		defer r.Stop()
		r.send(update{source: "a", value: 1.0}, update{source: "b", value: 2.0})
		synctest.Wait()
		time.Sleep(time.Second)
		r.send(update{source: "b", value: 5.0})
		synctest.Wait()
		if st := r.Status(); st.State != "degraded" || len(devices.history) != 0 {
			t.Fatal(st, devices.history)
		}
		r.send(update{source: "a", value: 1.0})
		synctest.Wait()
		if st := r.Status(); st.State != "running" || !slices.Equal(devices.history, []any{6.0}) {
			t.Fatal(st, devices.history)
		}
	})
}

func TestFreshnessDeviceQueue(t *testing.T) {
	for _, mode := range []string{"silent", "repeated", "delayed", "recovered"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sender := &recordingSender{}
				devices := writer.NewDevices(sender, 1, quiet)
				limits := plan.Freshness{MaxSilence: 500 * time.Millisecond, MaxSourceAge: time.Minute}
				if mode == "delayed" || mode == "recovered" {
					limits.MaxSilence = 0
				}
				p := plan.Plan{Sources: []plan.Source{{ID: "x", Freshness: limits}},
					Sinks: []plan.Sink{{ID: "x", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}}}
				r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
				defer r.Stop()
				send := func(v int, age time.Duration) {
					r.send(update{source: "x", value: v, meta: endpoint.Metadata{OPCUAMetadata: &endpoint.OPCUAMetadata{SourceTimestamp: time.Now().Add(-age).UTC()}}})
					synctest.Wait()
				}
				send(0, 0) // prime
				send(1, 0) // takes the first rate-limit slot
				send(2, 0)
				want := []string{"http://device.local/x=1"}
				switch mode {
				case "repeated":
					for range 4 {
						time.Sleep(200 * time.Millisecond)
						send(2, 0)
					}
					want = append(want, "http://device.local/x=2")
				case "delayed", "recovered":
					send(3, 2*time.Minute)
					if mode == "recovered" {
						send(2, 0)
					}
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if !slices.Equal(sender.sent, want) {
					t.Fatalf("sent %v, want %v", sender.sent, want)
				}
			})
		})
	}
}

func BenchmarkFreshness(b *testing.B) {
	for _, n := range []int{1, 1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			p := plan.Plan{}
			for i := range n {
				p.Sources = append(p.Sources, plan.Source{ID: fmt.Sprint(i), Freshness: plan.Freshness{MaxSilence: 5 * time.Second}})
			}
			r := Runner{plan: p, ctx: b.Context(), status: Status{Since: time.Now()}}
			r.mu.Lock()
			r.watchSources()
			r.mu.Unlock()
			defer r.stopWatching()
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				r.mu.Lock()
				now := time.Now()
				_ = r.observe(update{source: p.Sources[i%n].ID, at: now, value: 1}, now)
				r.expire(now)
				r.mu.Unlock()
				i++
			}
		})
	}
}

func TestFreshnessEarliestLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plan.Freshness{MaxSilence: 5 * time.Second, MaxSourceAge: time.Minute}
		p := plan.Plan{Sources: []plan.Source{{ID: "x", Freshness: limits}}, Sinks: []plan.Sink{{ID: "x"}}}
		sinks := newSinks()
		r := Start(t.Context(), p, &fakeSources{}, sinks, quiet)
		defer r.Stop()
		send := func(received, source time.Time) {
			r.send(update{source: "x", value: 42, meta: endpoint.Metadata{ReceivedAt: received, OPCUAMetadata: &endpoint.OPCUAMetadata{SourceTimestamp: source.UTC(), Severity: "Good"}}})
			synctest.Wait()
		}
		// Joining a shared poll must not make its cached answer new.
		cached := time.Now().Add(-6 * time.Second)
		send(cached, cached)
		if st := r.Status(); st.SourceFreshness["x"].Reason != "silence" || st.SourceFreshness["x"].Age != "6s" || len(sinks.history) != 0 {
			t.Fatal(st)
		}
		// A fresh receipt just before the old deadline supersedes it.
		ts := time.Now()
		send(ts, ts)
		time.Sleep(5*time.Second - time.Nanosecond)
		send(time.Now(), ts)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if st := r.Status(); st.State != "running" || !st.SourceValues["x"].SourceTimestamp.Equal(ts) {
			t.Fatal(st)
		}
		// Repeated verification of an unchanged value does not reset device time.
		for range 14 {
			time.Sleep(4 * time.Second)
			send(time.Now(), ts)
		}
		if st := r.Status(); st.State != "degraded" || st.SourceFreshness["x"].Reason != "sourceAge" || st.SourceFreshness["x"].Age != "1m1s" || st.SourceFreshness["x"].Since.Sub(ts) != time.Minute {
			t.Fatal(st)
		}
	})
}

func TestFreshnessRecoveryWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{Script: compile(t, `function aimc_main(s) return {out=s.a+s.b} end`),
			Sources: []plan.Source{{ID: "a", Freshness: plan.Freshness{MaxSilence: time.Second}}, {ID: "b"}},
			Sinks:   []plan.Sink{{ID: "out"}}}
		r := Start(t.Context(), p, &fakeSources{}, newSinks(), quiet)
		defer r.Stop()
		time.Sleep(time.Second)
		synctest.Wait()
		if st := r.Status(); st.State != "degraded" || st.Source != "a" {
			t.Fatal(st)
		}
		r.send(update{source: "a", value: 1.0})
		synctest.Wait()
		if st := r.Status(); st.State != "starting" || st.Source != "" || st.Error != "" || st.SourceFreshness != nil {
			t.Fatal(st)
		}
		r.send(update{source: "b", value: 2.0})
		synctest.Wait()
		if st := r.Status(); st.State != "running" {
			t.Fatal(st)
		}
	})
}

func TestFreshnessBlockedAASPair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plan.Freshness{MaxSilence: 500 * time.Millisecond}
		p := plan.Plan{Sources: []plan.Source{{ID: "a"}, {ID: "b", Freshness: limits}}, Sinks: []plan.Sink{{ID: "a"}, {ID: "b"}}}
		sinks := newSinks()
		sinks.gate = make(chan struct{})
		r := Start(t.Context(), p, &fakeSources{}, sinks, quiet)
		defer r.Stop()
		r.send(update{source: "a", value: 1}, update{source: "b", value: 2})
		synctest.Wait()
		time.Sleep(1 * time.Second)
		synctest.Wait()
		if st := r.Status(); st.State != "degraded" || st.Source != "b" {
			t.Fatal(st)
		}
		close(sinks.gate)
		synctest.Wait()
		if !slices.Equal(sinks.history, []any{1}) {
			t.Errorf("writes %v", sinks.history)
		}
	})
}

func TestFreshnessIndependentPairs(t *testing.T) {
	for _, host := range []string{"device.local", "other.local"} {
		t.Run(host, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sender := &recordingSender{}
				devices := writer.NewDevices(sender, 1, quiet)
				limits := plan.Freshness{MaxSilence: 500 * time.Millisecond}
				p := plan.Plan{}
				for _, id := range []string{"a", "b"} {
					p.Sources = append(p.Sources, plan.Source{ID: id, Freshness: limits})
					p.Sinks = append(p.Sinks, plan.Sink{ID: id, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + id, Method: "PUT"}})
				}
				p.Sinks[1].Device.Href = "http://" + host + "/b"
				r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
				defer r.Stop()
				r.send(update{source: "a", value: 0}, update{source: "b", value: 0})
				synctest.Wait()
				r.send(update{source: "a", value: 1})
				synctest.Wait()
				r.send(update{source: "a", value: 2})
				synctest.Wait()
				time.Sleep(1100 * time.Millisecond)
				synctest.Wait()
				// Recover the expired setpoint without changing it. The change to b
				// must not replay a=2, even though only a=1 reached the device.
				r.send(update{source: "a", value: 2})
				synctest.Wait()
				r.send(update{source: "b", value: 1})
				synctest.Wait()
				time.Sleep(time.Second)
				synctest.Wait()
				if !slices.Equal(sender.sent, []string{"http://device.local/a=1", "http://" + host + "/b=1"}) {
					t.Errorf("writes %v", sender.sent)
				}
			})
		})
	}
}

func TestFreshnessOrderedTrigger(t *testing.T) {
	for _, verified := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			sender := &recordingSender{}
			devices := writer.NewDevices(sender, 1, quiet)
			p := plan.Plan{Ordered: true, Sources: []plan.Source{{ID: "setpoint", Freshness: plan.Freshness{MaxSilence: 500 * time.Millisecond}}, {ID: "trigger"}}}
			if verified {
				p.Sources = append(p.Sources, plan.Source{ID: "unused"}, plan.Source{ID: "z"})
				p.Sinks = append(p.Sinks, plan.Sink{ID: "guarded", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/guarded", Method: "PUT"}})
				p.Script = compile(t, `function aimc_main(s)
              local r={}
              if s.setpoint~=nil then r.setpoint=s.setpoint end
              if s.trigger~=nil then r.trigger=s.trigger end
              if s.z and s.z>0 then r.guarded=s.z end
              return r
            end`)
			}
			for _, id := range []string{"setpoint", "trigger"} {
				p.Sinks = append(p.Sinks, plan.Sink{ID: id, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + id, Method: "PUT"}})
			}
			r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
			defer r.Stop()
			r.send(update{source: "setpoint", value: 0.0}, update{source: "trigger", value: false})
			synctest.Wait()
			r.send(update{source: "setpoint", value: 1.0})
			synctest.Wait()
			if verified {
				r.send(update{source: "unused", value: 0.0})
				synctest.Wait()
				r.send(update{source: "unused", value: 1.0})
				synctest.Wait()
				// A participating first reading silently recomputes the trigger
				// while the previous sequence is waiting for its rate limit.
				r.send(update{source: "z", value: 0.0})
				synctest.Wait()
			}
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if out := r.Status().Outputs["trigger"]; out.Reason != "sequenceBlocked" || out.Pending != nil || out.Written != nil {
				t.Fatalf("dropped trigger: %+v", out)
			}
			// The stale setpoint must also block a new trigger-only sequence.
			r.send(update{source: "trigger", value: true})
			synctest.Wait()
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if !slices.Equal(sender.sent, []string{"http://device.local/setpoint=1"}) {
				t.Fatal(sender.sent)
			}
		})
	}
}

func TestFreshnessRecoveryBeforeWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{QueueCapacity: 2, Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSourceAge: time.Minute}}}, Sinks: []plan.Sink{{ID: "x"}}}
		sinks := newSinks()
		sinks.gate = make(chan struct{})
		r := Start(t.Context(), p, &fakeSources{}, sinks, quiet)
		defer r.Stop()
		defer close(sinks.gate)
		r.send(update{source: "x", value: 1})
		synctest.Wait()
		if st := r.Status(); st.State != "degraded" || st.SourceFreshness["x"].Reason != "missingTimestamp" {
			t.Fatal(st)
		}
		r.send(update{source: "x", value: 2, meta: endpoint.Metadata{OPCUAMetadata: &endpoint.OPCUAMetadata{SourceTimestamp: time.Now().UTC()}}})
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if st := r.Status(); st.Queued != 1 || st.State != "running" || st.Error != "" || st.Source != "" || len(st.SourceFailures) > 0 || st.SourceFreshness != nil {
			t.Fatal(st)
		}
	})
}

func TestFreshnessPrimeIndependentPairs(t *testing.T) {
	for _, lua := range []bool{false, true} {
		for _, together := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				sender := &recordingSender{}
				devices := writer.NewDevices(sender, 1, quiet)
				p := plan.Plan{Sources: []plan.Source{{ID: "a", Freshness: plan.Freshness{MaxSilence: 500 * time.Millisecond}}, {ID: "b"}}}
				if lua {
					p.Script = compile(t, `function aimc_main(s) return {a=s.a,b=s.b} end`)
				}
				for _, id := range []string{"a", "b"} {
					p.Sinks = append(p.Sinks, plan.Sink{ID: id, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + id, Method: "POST"}})
				}
				r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
				defer r.Stop()
				for i := range 3 {
					r.send(update{source: "a", value: float64(i)})
					synctest.Wait()
				}
				time.Sleep(1100 * time.Millisecond)
				synctest.Wait()
				r.send(update{source: "a", value: 2.0}) // recover without sending the expired 2
				synctest.Wait()
				first, change := update{source: "b", value: 0.0}, update{source: "a", value: 1.0}
				if together {
					r.send(first, change)
				} else {
					r.send(first)
					synctest.Wait()
					r.send(change)
				}
				synctest.Wait()
				if !slices.Equal(sender.sent, []string{"http://device.local/a=1"}) {
					t.Fatalf("lua=%t together=%t: %v", lua, together, sender.sent)
				}
			})
		}
	}
}

func TestFreshnessOrderedPulse(t *testing.T) {
	for _, limit := range []time.Duration{time.Minute, 900 * time.Millisecond} {
		synctest.Test(t, func(t *testing.T) {
			sender := &recordingSender{}
			devices := writer.NewDevices(sender, 1, quiet)
			bit := &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/bit", Method: "PUT"}
			p := plan.Plan{Ordered: true,
				Script:  compile(t, `function aimc_main(s) if s.x > 0 then return {on=true,off=false} end return {} end`),
				Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSilence: limit}}},
				Sinks:   []plan.Sink{{ID: "on", Device: bit}, {ID: "off", Device: bit}}}
			r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
			defer r.Stop()
			for _, v := range []float64{0, 1, 0} {
				r.send(update{source: "x", value: v})
				synctest.Wait()
				time.Sleep(200 * time.Millisecond)
			}
			time.Sleep(2 * time.Second)
			synctest.Wait()
			want := []string{bit.Href + "=true"}
			if limit > time.Second {
				want = append(want, bit.Href+"=false")
			}
			if !slices.Equal(sender.sent, want) {
				t.Fatalf("limit %v: sent %v, want %v", limit, sender.sent, want)
			}
		})
	}
}

func TestFreshnessPrimePendingCalculation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &recordingSender{}
		devices := writer.NewDevices(sender, 1, quiet)
		p := plan.Plan{Script: compile(t, `function aimc_main(s) return {out=math.floor(s.a)+(s.b or 0)} end`),
			Sources: []plan.Source{{ID: "a", Freshness: plan.Freshness{MaxSilence: time.Minute}}, {ID: "b"}},
			Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/out", Method: "PUT"}}}}
		r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
		defer r.Stop()
		for _, u := range []update{{source: "a", value: 0.0}, {source: "a", value: 1.0}, {source: "a", value: 2.0}, {source: "b", value: 0.0}, {source: "a", value: 2.1}} {
			r.send(u)
			synctest.Wait()
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !slices.Equal(sender.sent, []string{"http://device.local/out=1", "http://device.local/out=2"}) {
			t.Fatal(sender.sent)
		}
	})
}
