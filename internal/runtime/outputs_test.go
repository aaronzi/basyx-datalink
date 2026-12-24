// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"errors"
	"math"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

// Studio's guarded flow shape. The current conversion feeds two outputs.
// The synthetic equipment code describes the equipment, not its measurement.
const studioFlow = `
local json_encode
local function num(value)
 local number = tonumber(value)
 if number == nil then error("not a number: " .. tostring(value), 2) end
 return number
end
local function text(value)
 if type(value) == "number" then
  if value == math.floor(value) and value > -1e15 and value < 1e15 then return string.format("%d", value) end
  if value == value and value ~= math.huge and value ~= -math.huge then return string.format("%.14g", value) end
 end
 if type(value) == "table" and json_encode then return json_encode(value) end
 return tostring(value)
end
function aimc_main(sources)
 local v, result = {}, {}
 do
  local in1 = sources["Current"]
  if in1 ~= nil then
   local value = in1
   value = num(value) * 0.001
   v[1] = value
  end
 end
 do
  local in1, in2 = sources["Voltage"], v[1]
  if in1 ~= nil and in2 ~= nil then
   local value = in1
   value = num(value) * num(in2)
   v[2] = value
  end
 end
 do
  local in1 = sources["Temperature"]
  if in1 ~= nil then
   local value = in1
   value = num(value) * 1.8 + 32
   v[3] = value
  end
 end
 do
  local in1 = sources["ErrorCode"]
  if in1 ~= nil then
   local value = in1
   local key = text(value)
   if key == "0" then value = "Ready"
   elseif key == "5" then value = "Current limit" end
   v[4] = value
  end
 end
 do
  local in1 = sources["ErrorCode"]
  if in1 ~= nil then
   local value = in1
   value = value ~= 0
   v[5] = value
  end
 end
 do local value = v[1] if value ~= nil then result["CurrentA"] = value end end
 do local value = v[2] if value ~= nil then result["CalculatedPowerW"] = value end end
 do local value = v[3] if value ~= nil then result["TemperatureF"] = value end end
 do local value = v[4] if value ~= nil then result["Status"] = value end end
 do local value = v[5] if value ~= nil then result["HasError"] = value end end
 return result
end`

func measurement(id string, value float64, q string, stamp time.Time) update {
	m := endpoint.Metadata{ReceivedAt: time.Now()}
	if q != "" {
		m.OPCUAMetadata = &endpoint.OPCUAMetadata{Severity: q, SourceTimestamp: stamp}
	}
	return update{source: id, value: value, meta: m}
}

func TestStudioOutputs(t *testing.T) {
	for _, q := range []string{"Good", ""} {
		synctest.Test(t, func(t *testing.T) {
			p := plan.Plan{Script: compile(t, studioFlow)}
			for _, id := range []string{"Voltage", "Current", "Temperature", "ErrorCode"} {
				limit := time.Minute
				if id == "Current" {
					limit = 5 * time.Second
				}
				p.Sources = append(p.Sources, plan.Source{ID: id, Freshness: plan.Freshness{MaxSilence: limit}})
			}
			for _, id := range []string{"CurrentA", "CalculatedPowerW", "TemperatureF", "Status", "HasError"} {
				p.Sinks = append(p.Sinks, plan.Sink{ID: id})
			}
			w := newSinks()
			r := Start(t.Context(), p, &fakeSources{}, w, quiet)
			defer r.Stop()
			send := func(id string, v float64) { r.send(measurement(id, v, q, time.Now().UTC())); synctest.Wait() }
			send("Current", 527)
			time.Sleep(time.Second)
			send("Voltage", 238)
			send("Temperature", 26)
			send("ErrorCode", 5)
			check := func(stale bool) {
				t.Helper()
				want := q
				if q == "" {
					want = "Unknown"
				}
				for id, out := range r.Status().Outputs {
					expired := stale && (id == "CurrentA" || id == "CalculatedPowerW")
					if out.Dependencies != "verified" || out.Quality != want || (out.Reason == "stale") != expired || (out.Freshness == "fresh") == expired || out.LastUsable == nil || out.LastUsable.SourceTimestamp.IsZero() != (q == "") {
						t.Fatalf("%s: %+v", id, out)
					}
				}
				if w.get("CurrentA") != 0.527 || math.Abs(w.get("CalculatedPowerW").(float64)-125.426) > 1e-10 || w.get("Status") != "Current limit" || w.get("HasError") != true {
					t.Fatal(w.written)
				}
			}
			check(false)
			first := r.Status().Outputs["CalculatedPowerW"]
			if !slices.Equal(first.Inputs, []string{"Current", "Voltage"}) || first.EvaluatedAt.Sub(first.ReceivedAt) != time.Second || math.Abs(w.get("TemperatureF").(float64)-78.8) > 1e-10 {
				t.Fatal(first, w.written)
			}
			count := len(w.history)
			time.Sleep(4 * time.Second)
			synctest.Wait()
			check(true)
			if len(w.history) != count {
				t.Fatal("expiry evaluated the mapping")
			}
			send("Temperature", 21)
			check(true)
			if len(w.history) != count+3 || math.Abs(w.get("TemperatureF").(float64)-69.8) > 1e-10 || r.Status().Outputs["CalculatedPowerW"].LastUsable.Sequence != first.Sequence {
				t.Fatal(w.history)
			}
			send("Current", 527)
			check(false)
			if o := r.Status().Outputs["CalculatedPowerW"]; o.LastUsable.Sequence <= first.Sequence || o.ReceivedAt != first.EvaluatedAt {
				t.Fatal(o)
			}
			send("ErrorCode", 0)
			if w.get("Status") != "Ready" || w.get("HasError") != false {
				t.Fatal(w.written)
			}
		})
	}
}

func TestConservativeOutputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{Script: compile(t, `function aimc_main(s) local k="a" return {out=s[k]} end`),
			Sources: []plan.Source{{ID: "a"}, {ID: "b", Freshness: plan.Freshness{MaxSilence: time.Minute}}},
			Sinks:   []plan.Sink{{ID: "out", Policy: plan.OutputPolicy{RequireGood: true, MaxInputSkew: time.Second}}}}
		w := newSinks()
		r := Start(t.Context(), p, &fakeSources{}, w, quiet)
		defer r.Stop()
		now := time.Now().UTC()
		send := func(q string, timestamp time.Time, reason, quality string) {
			t.Helper()
			n := len(w.history)
			r.send(measurement("b", 2, q, timestamp))
			synctest.Wait()
			o := r.Status().Outputs["out"]
			if o.Dependencies != "all" || o.Reason != reason || o.Quality != quality || (len(w.history) > n) != (reason == "") {
				t.Fatal(o, w.history)
			}
		}
		r.send(measurement("a", 1, "Good", now))
		synctest.Wait()
		send("", time.Time{}, "missingQuality", "Unknown")
		send("Good", time.Time{}, "missingTimestamp", "Good")
		send("Good", now.Add(-time.Second-time.Nanosecond), "inputSkew", "Good")
		send("Good", now.Add(-time.Second), "", "Good")
		good := r.Status().Outputs["out"]
		if good.SourceTimestamp != now.Add(-time.Second) || good.Freshness != "unknown" {
			t.Fatal(good)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		r.send(measurement("a", 22, "Good", now))
		synctest.Wait()
		if o := r.Status().Outputs["out"]; o.Reason != "stale" || w.get("out") != 1.0 {
			t.Fatal(o)
		}
		send("Uncertain", now, "rejectedQuality", "Uncertain")
		r.send(measurement("a", 22, "Bad", now))
		synctest.Wait()
		send("Uncertain", now, "rejectedQuality", "Bad")
		r.send(update{source: "a", err: errors.New("offline")})
		synctest.Wait()
		send("Good", now, "sourceFailure", "Unknown")
		if o := r.Status().Outputs["out"]; *o.LastUsable != good.Observation {
			t.Fatal(o)
		}
	})
}

func TestOutputDelivery(t *testing.T) {
	for _, capacity := range []int{0, 8} {
		synctest.Test(t, func(t *testing.T) {
			repo := &pausedRepository{gate: make(chan struct{})}
			w := writer.New(repo, 50, quiet)
			go w.Run(t.Context())
			p := plan.Plan{Fingerprint: "fp", QueueCapacity: capacity, Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x", ValueType: types.DataTypeDefXSDDouble}}}
			s := NewSupervisor(&fakeSources{}, w, quiet)
			s.Apply(t.Context(), []plan.Plan{p})
			defer s.StopAll()
			r := s.runners["fp"]
			output := func() Output { synctest.Wait(); return s.Status()[0].Outputs["x"] }
			start := time.Now().UTC()
			r.send(measurement("x", 21.5, "Good", start))
			time.Sleep(time.Second)
			first := output()
			if first.Active == nil || *first.Active != first.Observation || first.LastUsable == nil || first.Written != nil {
				t.Fatal(first)
			}
			second := time.Now().UTC()
			r.send(measurement("x", 22, "Bad", second))
			if o := output(); capacity == 0 && (o.Quality != "Bad" || o.Reason != "rejectedQuality" || o.SourceTimestamp != second || *o.LastUsable != first.Observation || o.Pending != nil || o.Active.SourceTimestamp != start) {
				t.Fatal(o)
			}
			close(repo.gate)
			if o := output(); o.Failed == nil || *o.Failed != first.Observation || *o.Pending != first.Observation || o.Written != nil {
				t.Fatal(o)
			}
			time.Sleep(2 * time.Second)
			if o := output(); o.Reason != "rejectedQuality" || *o.Written != first.Observation || o.Failed != nil || o.Pending != nil || o.WrittenAt.Sub(start) < 2*time.Second || !slices.Equal(repo.attempts, []string{"21.5", "21.5"}) {
				t.Fatal(o, repo.attempts)
			}
			r.send(measurement("x", 22, "Uncertain", time.Now().UTC()))
			if o := output(); o.Quality != "Uncertain" || *o.LastUsable != first.Observation {
				t.Fatal(o)
			}
			r.send(measurement("x", 21.5, "Good", time.Now().UTC()))
			if o := output(); o.Reason != "" || o.LastUsable.SourceTimestamp.Equal(start) || *o.Written != first.Observation || len(repo.attempts) != 2 {
				t.Fatal(o)
			}
			repo.gate = make(chan struct{})
			r.send(measurement("x", 7, "Good", time.Now().UTC()))
			time.Sleep(time.Second)
			refused := output()
			if refused.Active == nil {
				t.Fatal(refused)
			}
			r.send(measurement("x", 8, "Good", time.Now().UTC()))
			synctest.Wait()
			time.Sleep(time.Second)
			last := time.Now().UTC()
			r.send(measurement("x", 9, "", time.Time{}))
			if o := output(); capacity == 0 && (o.Pending == nil || o.Pending.ReceivedAt != last || o.Pending.Quality != "Unknown" || o.Active.Sequence != refused.Sequence) {
				t.Fatal(o)
			}
			close(repo.gate)
			if o := output(); o.Failed == nil || *o.Failed != refused.Observation || *o.Written != first.Observation {
				t.Fatal(o)
			}
			time.Sleep(2 * time.Second)
			o := output()
			expected := []string{"21.5", "21.5", "7", "9"}
			if capacity > 0 {
				expected = []string{"21.5", "21.5", "7", "8", "9"}
			}
			if !slices.Equal(repo.attempts, expected) || o.Written.Quality != "Unknown" || o.Written.ReceivedAt != last || !o.Written.SourceTimestamp.IsZero() || o.Failed != nil || s.Status()[0].SinkValues["x"].Value != "9" {
				t.Fatal(o, repo.attempts)
			}
		})
	}
}

func TestRejectedCommand(t *testing.T) {
	for _, bad := range []string{"Bad", "Unknown", "missingTime"} {
		synctest.Test(t, func(t *testing.T) {
			sender := &recordingSender{}
			devices := writer.NewDevices(sender, 1, quiet)
			p := plan.Plan{Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "x", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/x", Method: "PUT"}}}}
			if bad != "Bad" {
				p.Sinks[0].Policy = plan.OutputPolicy{RequireGood: true, MaxInputSkew: time.Second}
			}
			r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
			defer r.Stop()
			for _, v := range []float64{0, 1, 2} {
				r.send(measurement("x", v, "Good", time.Now()))
				synctest.Wait()
			}
			if o := r.Status().Outputs["x"]; o.Reason != "" || o.Quality != "Good" {
				t.Fatal(o)
			}
			d := devices.Delivery(&p, "x")
			if d.Pending == nil || d.Written == nil || d.Pending.Sequence == d.Written.Sequence {
				t.Fatal(d)
			}
			rejected := measurement("x", 3, bad, time.Now())
			if bad == "missingTime" {
				rejected = measurement("x", 3, "Good", time.Time{})
			}
			r.send(rejected, measurement("x", 2, "Good", time.Now()))
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if o := r.Status().Outputs["x"]; o.Reason != "" || o.Quality != "Good" || o.LastUsable.Sequence != d.Pending.Sequence {
				t.Fatal(o)
			}
			if got := devices.Delivery(&p, "x"); got.Pending != nil || *got.Written != *d.Written || !slices.Equal(sender.sent, []string{"http://device.local/x=1"}) {
				t.Fatal(got, sender.sent)
			}
		})
	}
}

// Hold the runner between selecting inputs and submitting a command.
type gatedPrime struct {
	*writer.Devices
	gate chan struct{}
}

func (d *gatedPrime) Prime(p *plan.Plan, values map[string]any) {
	if _, ok := values["y"]; ok {
		<-d.gate
	}
	d.Devices.Prime(p, values)
}

func directDevicePairs(method string) plan.Plan {
	p := plan.Plan{}
	for _, id := range []string{"x", "y"} {
		p.Sources = append(p.Sources, plan.Source{ID: id})
		p.Sinks = append(p.Sinks, plan.Sink{ID: id, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/" + id, Method: method}})
	}
	return p
}

func TestRejectionDuringEvaluation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &recordingSender{}
		devices := &gatedPrime{writer.NewDevices(sender, 100, quiet), make(chan struct{})}
		p := directDevicePairs("PUT")
		r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
		defer r.Stop()
		r.send(measurement("x", 0, "Good", time.Now()))
		synctest.Wait()
		r.send(measurement("x", 1, "Good", time.Now()), measurement("y", 0, "Good", time.Now()))
		synctest.Wait()
		r.send(measurement("x", 2, "Bad", time.Now()), measurement("x", 1, "Good", time.Now()))
		close(devices.gate)
		synctest.Wait()
		if len(sender.sent) != 0 {
			t.Fatal(sender.sent)
		}
	})
}

func TestOrderedBlockInputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sender := &recordingSender{}
		devices := writer.NewDevices(sender, 100, quiet)
		p := plan.Plan{Ordered: true, Script: compile(t, `function aimc_main(s) local r={} if s.y then r.out=s.y end return r end`),
			Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSilence: time.Second}}, {ID: "y"}},
			Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/out", Method: "PUT"}}}}
		p.Sinks = append(p.Sinks, plan.Sink{ID: "spare", Policy: plan.OutputPolicy{RequireGood: true}, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/spare", Method: "PUT"}})
		r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
		defer r.Stop()
		r.send(update{source: "x", value: 0.0}, update{source: "y", value: 0.0})
		synctest.Wait()
		r.send(update{source: "x", value: 1.0})
		synctest.Wait()
		if len(sender.sent) > 0 {
			t.Fatal("unused input issued a command", sender.sent)
		}
		time.Sleep(2 * time.Second)
		r.send(update{source: "y", value: 1.0})
		synctest.Wait()
		if spare := r.Status().Outputs["spare"]; spare.Reason != "noResult" || len(spare.Inputs) != 0 {
			t.Fatal(spare)
		}
		if out := r.Status().Outputs["out"]; out.Reason != "" || out.Written == nil || !slices.Equal(sender.sent, []string{"http://device.local/out=1"}) {
			t.Fatal(out, sender.sent)
		}
	})
}

func TestUnchangedDeviceSuppression(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{Script: compile(t, `function aimc_main(s) local r={} if s.x<0 then error("negative") end if s.x>0 then r.out=s.x end return r end`),
			Sources: []plan.Source{{ID: "x"}}, Sinks: []plan.Sink{{ID: "out", Policy: plan.OutputPolicy{MaxInputSkew: time.Second}, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/out", Method: "PUT"}}}}
		devices := &fakeDevices{fakeSinks: newSinks()}
		r := start(t.Context(), p, &fakeSources{}, nil, devices, nil, quiet)
		defer r.Stop()
		send := func(v float64, stamp time.Time) Output {
			time.Sleep(time.Second)
			r.send(measurement("x", v, "Good", stamp))
			synctest.Wait()
			return r.Status().Outputs["out"]
		}
		first := send(1, time.Now())
		for _, tc := range []struct {
			v      float64
			reason string
		}{{0, "noResult"}, {-1, "evaluationError"}, {1, ""}} {
			if blocked := send(tc.v, time.Time{}); blocked.Reason != "missingTimestamp" {
				t.Fatal(blocked)
			}
			before, after := send(tc.v, time.Now()), send(tc.v, time.Now())
			if before.Reason != tc.reason || after.Reason != tc.reason || after.LastUsable != first.LastUsable || !after.ReceivedAt.After(before.ReceivedAt) || len(devices.history) > 0 {
				t.Fatal(before, after)
			}
		}
	})
}

func TestFirstReadingAfterSuppression(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := directDevicePairs("POST")
		p.Sinks[0].Policy.MaxInputSkew = time.Second
		sender := &recordingSender{}
		r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 100, quiet), nil, quiet)
		defer r.Stop()
		for _, v := range []float64{0, 1} {
			r.send(measurement("x", v, "Good", time.Now()))
			synctest.Wait()
		}
		r.send(measurement("x", 2, "Good", time.Time{}))
		synctest.Wait()
		if out := r.Status().Outputs["x"]; out.Reason != "missingTimestamp" {
			t.Fatal(out)
		}
		r.send(measurement("x", 1, "Good", time.Now()), update{source: "y", value: 5.0})
		time.Sleep(time.Second)
		synctest.Wait()
		if !slices.Equal(sender.sent, []string{"http://device.local/x=1"}) {
			t.Fatal(sender.sent)
		}
	})
}

func TestRejectedFirstReading(t *testing.T) {
	for _, timing := range []string{"together", "separate"} {
		t.Run(timing, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := directDevicePairs("PUT")
				p.Sinks[0].Policy.MaxInputSkew = time.Second
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 100, quiet), nil, quiet)
				defer r.Stop()
				send := func(u ...update) { r.send(u...); synctest.Wait() }
				send(measurement("y", 0, "Good", time.Now()))
				x, y := measurement("x", 1, "Good", time.Time{}), measurement("y", 1, "Good", time.Now())
				if timing == "together" {
					send(x, y)
				} else {
					send(x)
					send(y)
				}
				send(measurement("x", 2, "Good", time.Time{}))
				send(measurement("x", 1, "Good", time.Now()))
				time.Sleep(time.Second)
				synctest.Wait()
				if !slices.Equal(sender.sent, []string{"http://device.local/y=1", "http://device.local/x=1"}) {
					t.Fatal(sender.sent)
				}
			})
		})
	}
}

func TestClosedGuardCancelsCommand(t *testing.T) {
	for _, limit := range []time.Duration{0, time.Minute} {
		t.Run(limit.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := plan.Plan{Script: compile(t, `function aimc_main(s) local r={} if s.x>0 then r.out=s.x end return r end`),
					Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSilence: limit}}},
					Sinks:   []plan.Sink{{ID: "out", Policy: plan.OutputPolicy{RequireGood: true}, Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/out", Method: "PUT"}}}}
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 1, quiet), nil, quiet)
				defer r.Stop()
				for _, v := range []float64{0, 1, 2, 0} {
					r.send(measurement("x", v, "Good", time.Now()))
					synctest.Wait()
					if v == 2 && r.Status().Outputs["out"].Pending == nil {
						t.Fatal("no command waiting")
					}
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if o := r.Status().Outputs["out"]; o.Reason != "noResult" || o.Pending != nil || !slices.Equal(sender.sent, []string{"http://device.local/out=1"}) {
					t.Fatal(o, sender.sent)
				}
			})
		})
	}
}

func TestFirstReadingReplacesDefault(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset float64
		reason string
	}{
		{"closed guard", -1, "noResult"},
		{"changed result", 1, ""},
		{"same result", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := plan.Plan{Script: compile(t, `function aimc_main(s)
					local r={}
					if (s.offset or 0)>=0 then r.out=s.x+(s.offset or 0) end
					return r
				end`),
					Sources: []plan.Source{{ID: "x"}, {ID: "offset"}},
					Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/out", Method: "PUT"}}}}
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 1, quiet), nil, quiet)
				defer r.Stop()
				for _, v := range []float64{0, 1, 2} {
					r.send(update{source: "x", value: v})
					synctest.Wait()
				}
				pending := r.Status().Outputs["out"].Pending
				if pending == nil {
					t.Fatal("no command waiting")
				}
				r.send(update{source: "offset", value: tc.offset})
				synctest.Wait()
				time.Sleep(2 * time.Second)
				synctest.Wait()
				want := []string{"http://device.local/out=1"}
				if tc.offset == 0 {
					want = append(want, "http://device.local/out=2")
				}
				if o := r.Status().Outputs["out"]; o.Reason != tc.reason || o.Pending != nil || (o.Written == pending) != (tc.offset == 0) || !slices.Equal(sender.sent, want) {
					t.Fatal(o, sender.sent)
				}
			})
		})
	}
}

func TestPrimeWithUnusableEarlierInput(t *testing.T) {
	for _, loss := range []string{"expiry", "rejection"} {
		t.Run(loss, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := plan.Plan{Script: compile(t, `function aimc_main(s)
					local r={}
					if s.x and s.x>0 and s.y then r.out=s.x+s.y end
					return r
				end`),
					Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSilence: time.Minute}}, {ID: "y"}},
					Sinks:   []plan.Sink{{ID: "out", Device: &aid.Property{Binding: aid.BindingHTTP, Href: "http://device.local/out", Method: "PUT"}}}}
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 1, quiet), nil, quiet)
				defer r.Stop()
				send := func(u ...update) { r.send(u...); synctest.Wait() }
				send(measurement("x", 1, "Good", time.Now()))
				if loss == "expiry" {
					time.Sleep(time.Minute)
					synctest.Wait()
				} else {
					send(measurement("x", 2, "Bad", time.Now()))
				}
				send(measurement("x", -1, "Good", time.Now()), measurement("y", 10, "Good", time.Now()))
				if o := r.Status().Outputs["out"]; o.Reason != "noResult" || len(sender.sent) > 0 {
					t.Fatal(o, sender.sent)
				}
				send(measurement("x", 1, "Good", time.Now()))
				if !slices.Equal(sender.sent, []string{"http://device.local/out=11"}) {
					t.Fatal(sender.sent)
				}
			})
		})
	}
}

func TestEqualDirectRecoveryAfterIndependentChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := directDevicePairs("PUT")
		sender := &recordingSender{}
		r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 100, quiet), nil, quiet)
		defer r.Stop()
		send := func(u ...update) { r.send(u...); synctest.Wait() }
		send(measurement("x", 1, "Good", time.Now()), measurement("y", 1, "Good", time.Now()))
		first := r.Status().Outputs["x"].LastUsable
		send(measurement("x", 2, "Bad", time.Now()))
		send(measurement("y", 2, "Good", time.Now()))
		if o := r.Status().Outputs["x"]; o.Reason != "rejectedQuality" {
			t.Fatal(o)
		}
		send(measurement("x", 1, "Good", time.Now()))
		time.Sleep(time.Second)
		synctest.Wait()
		if o := r.Status().Outputs["x"]; o.Reason != "" || o.Quality != "Good" || o.LastUsable != first || !slices.Equal(sender.sent, []string{"http://device.local/y=2"}) {
			t.Fatal(o, sender.sent)
		}
	})
}

func TestIndependentFirstReadingAfterEqualRecovery(t *testing.T) {
	for _, timing := range []string{"before", "after"} {
		t.Run(timing, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := directDevicePairs("PUT")
				p.Sinks[0].Policy.MaxInputSkew = time.Second
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 100, quiet), nil, quiet)
				defer r.Stop()
				send := func(u update) { r.send(u); synctest.Wait() }
				send(measurement("x", 0, "Good", time.Now()))
				send(measurement("x", 1, "Good", time.Time{}))
				send(measurement("x", 1, "Good", time.Now()))
				if timing == "before" {
					send(measurement("y", 1, "Good", time.Now()))
				}
				send(measurement("x", 2, "Good", time.Time{}))
				if timing == "after" {
					send(measurement("y", 1, "Good", time.Now()))
				}
				send(measurement("x", 1, "Good", time.Now()))
				time.Sleep(time.Second)
				synctest.Wait()
				if !slices.Equal(sender.sent, []string{"http://device.local/x=1"}) {
					t.Fatal(sender.sent)
				}
			})
		})
	}
}

func TestPendingCommandDuringLuaError(t *testing.T) {
	for _, tc := range []struct {
		name, expr string
		startY     bool
		keep       bool
	}{
		{"independent change", "s.x", true, true},
		{"independent first", "s.x", false, true},
		{"shared change", "s.x+(s.y or 2)", true, false},
		{"shared first", "s.x+(s.y or 2)", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := directDevicePairs("PUT")
				p.Script = compile(t, `function aimc_main(s)
					local r={}
					if s.x then r.x=`+tc.expr+` end
					if s.y then r.y=1/s.y end
					return r
				end`)
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 1, quiet), nil, quiet)
				defer r.Stop()
				send := func(id string, v float64) { r.send(update{source: id, value: v}); synctest.Wait() }
				if tc.startY {
					send("y", 2)
				}
				for _, x := range []float64{0, 1, 2} {
					send("x", x)
				}
				pending := r.Status().Outputs["x"].Pending
				if pending == nil {
					t.Fatal("no command waiting")
				}
				send("y", 0)
				if o := r.Status().Outputs["y"]; o.Reason != "evaluationError" || o.Dependencies != "verified" {
					t.Fatal(o)
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				want := []string{"http://device.local/x=3"}
				if tc.keep {
					want = []string{"http://device.local/x=1", "http://device.local/x=2"}
				}
				if o := r.Status().Outputs["x"]; o.Pending != nil || (o.Written == pending) != tc.keep || !slices.Equal(sender.sent, want) {
					t.Fatal(o, sender.sent)
				}
			})
		})
	}
}

func TestDeferredCommandRecovery(t *testing.T) {
	for _, loss := range []string{"none", "expiry", "rejection", "coalesced"} {
		t.Run(loss, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := directDevicePairs("PUT")
				p.Sinks = p.Sinks[:1]
				p.Script = compile(t, `function aimc_main(s) return {x=s.x+s.y} end`)
				if loss == "expiry" {
					p.Sources[0].Freshness.MaxSilence = time.Second
				}
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 1, quiet), nil, quiet)
				defer r.Stop()
				send := func(u ...update) { r.send(u...); synctest.Wait() }
				good := func(id string, v float64) update { return measurement(id, v, "Good", time.Now()) }
				send(good("x", 0), good("y", 10))
				send(measurement("y", 20, "Bad", time.Now()))
				send(good("x", 1))
				switch loss {
				case "expiry":
					time.Sleep(time.Second)
					synctest.Wait()
				case "rejection":
					send(measurement("x", 2, "Bad", time.Now()))
				case "coalesced":
					send(measurement("x", 2, "Bad", time.Now()), good("x", 1))
				}
				send(good("y", 10))
				send(good("x", 1))
				var want []string
				if loss == "none" {
					want = []string{"http://device.local/x=11"}
				}
				if !slices.Equal(sender.sent, want) {
					t.Fatal(sender.sent)
				}
				send(good("x", 2))
				time.Sleep(time.Second)
				synctest.Wait()
				if !slices.Equal(sender.sent, append(want, "http://device.local/x=12")) {
					t.Fatal(sender.sent)
				}
			})
		})
	}
}

func TestOrderedPendingStepAfterReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := directDevicePairs("PUT")
		p.Sources = p.Sources[:1]
		p.Ordered = true
		p.Script = compile(t, `function aimc_main(s)
			local r={}
			if s.x then r.x=s.x end
			if s.x>0 then r.y=s.x end
			return r
		end`)
		sender := &recordingSender{}
		r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 1, quiet), nil, quiet)
		defer r.Stop()
		send := func(x float64) Status { r.send(update{source: "x", value: x}); synctest.Wait(); return r.Status() }
		send(0)
		first := send(1)
		waiting := send(2)
		if first.Outputs["y"].Pending == nil || waiting.Outputs["y"].Pending == nil || first.Outputs["y"].Pending == waiting.Outputs["y"].Pending {
			t.Fatal(first, waiting)
		}
		st := send(-1)
		if d := st.DeviceSinks["y"]; d.Pending == nil || *d.Pending != *first.DeviceSinks["y"].Pending || st.Outputs["y"].Pending != first.Outputs["y"].Pending {
			t.Error(d, st.Outputs["y"])
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if o := r.Status().Outputs["y"]; o.Pending != nil || o.Written != first.Outputs["y"].Pending || !slices.Equal(sender.sent, []string{"http://device.local/x=1", "http://device.local/y=1", "http://device.local/x=-1"}) {
			t.Fatal(o, sender.sent)
		}
	})
}

func TestDeferredOutputPolicy(t *testing.T) {
	for _, ordered := range []bool{false, true} {
		for _, missing := range []string{"timestamp", "quality", "timestamp restored"} {
			synctest.Test(t, func(t *testing.T) {
				p := directDevicePairs("PUT")
				p.Ordered = ordered
				p.Script = compile(t, `function aimc_main(s)
					local r={}
					do r.x=s.x end
					do r.y=s.x+s.y end
					return r
				end`)
				q := "Good"
				if missing != "quality" {
					p.Sinks[0].Policy.MaxInputSkew = time.Second
				} else {
					p.Sinks[0].Policy.RequireGood = true
					q = ""
				}
				sender := &recordingSender{}
				r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 10, quiet), nil, quiet)
				defer r.Stop()
				send := func(u update) { r.send(u); synctest.Wait() }
				good := func(id string, v float64) update { return measurement(id, v, "Good", time.Now()) }
				send(good("x", 0))
				send(good("x", 1))
				send(measurement("x", 1, q, time.Time{}))
				if missing == "timestamp restored" {
					send(good("x", 1))
				}
				send(good("y", 10))
				time.Sleep(time.Second)
				synctest.Wait()
				var want []string
				if !ordered {
					want = []string{"http://device.local/y=11"}
				}
				if !slices.Equal(sender.sent, want) {
					t.Fatalf("ordered=%v missing=%s: %v", ordered, missing, sender.sent)
				}
			})
		}
	}
}

func TestEqualRecoveryAfterGuardInputChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := directDevicePairs("PUT")
		p.Sinks = p.Sinks[:1]
		p.Script = compile(t, `function aimc_main(s) local r={} if s.x and s.y>0 then r.x=s.x+s.y end return r end`)
		sender := &recordingSender{}
		r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 1, quiet), nil, quiet)
		defer r.Stop()
		send := func(u ...update) Output { r.send(u...); synctest.Wait(); return r.Status().Outputs["x"] }
		good := func(id string, v float64) update { return measurement(id, v, "Good", time.Now()) }
		first := send(good("x", 1), good("y", 1))
		send(measurement("x", 2, "Bad", time.Now()))
		if o := send(good("y", 0)); o.Reason != "rejectedQuality" {
			t.Fatal(o)
		}
		if o := send(good("x", 1)); o.Reason != "waiting" || o.LastUsable != first.LastUsable || len(sender.sent) > 0 {
			t.Fatal(o, sender.sent)
		}
		if o := send(good("x", 2)); o.Reason != "noResult" || len(sender.sent) > 0 {
			t.Fatal(o, sender.sent)
		}
	})
}

func TestClearedLuaInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := directDevicePairs("PUT")
		p.Script = compile(t, `function aimc_main(s)
			local r={}
			if s.x then r.x=s.x end
			if s.y then r.y=s.y end
			return r
		end`)
		sender := &recordingSender{}
		r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 10, quiet), nil, quiet)
		defer r.Stop()
		send := func(u ...update) Status { r.send(u...); synctest.Wait(); return r.Status() }
		send(update{source: "x", value: 1.0}, update{source: "y", value: 1.0})
		before := send(update{source: "x", value: 2.0}).Outputs["x"]
		st := send(update{source: "x"})
		if x := st.Outputs["x"]; x.Reason != "waiting" || x.LastUsable != before.LastUsable || x.Written == nil || x.Written != before.Written || st.Outputs["y"].Reason != "" || !slices.Equal(sender.sent, []string{"http://device.local/x=2"}) {
			t.Fatal(st.Outputs, sender.sent)
		}
		time.Sleep(time.Second)
		if x := send(update{source: "y", value: 2.0}).Outputs["x"]; x.Reason != "noResult" {
			t.Fatal(x)
		}
	})
}

func TestUnusedSourceCannotMaskLuaError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{Script: compile(t, `function aimc_main(s) local r={} if s.x then r.x=s.x+1 end return r end`),
			Sources: []plan.Source{{ID: "x"}, {ID: "unused"}}, Sinks: []plan.Sink{{ID: "x"}}}
		r := Start(t.Context(), p, &fakeSources{}, newSinks(), quiet)
		defer r.Stop()
		r.send(update{source: "x", value: "invalid"})
		synctest.Wait()
		if st := r.Status(); st.State != "failing" || st.Outputs["x"].Reason != "evaluationError" {
			t.Fatal(st)
		}
	})
}

func TestUndeclaredDeviceResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := directDevicePairs("PUT")
		p.Sources, p.Sinks = p.Sources[:1], p.Sinks[:1]
		p.Script = compile(t, `function aimc_main(s) local r={} if s.x>0 then r.typo=s.x end return r end`)
		sender := &recordingSender{}
		r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 10, quiet), nil, quiet)
		defer r.Stop()
		for _, x := range []float64{0, 1, 2} {
			r.send(update{source: "x", value: x})
			synctest.Wait()
			st := r.Status()
			if (st.State == "failing") != (x > 0) || (st.Outputs["x"].Reason == "evaluationError") != (x > 0) || st.Outputs["x"].Dependencies != "all" || len(sender.sent) > 0 {
				t.Fatal(x, st, sender.sent)
			}
		}
	})
}

func TestDeferredCommandWithUnusedIntermediate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := directDevicePairs("PUT")
		p.Sinks = p.Sinks[:1]
		p.Script = compile(t, `function aimc_main(s)
			local v,r={},{}
			do v[1]=s.y+1 end
			do r.x=s.x end
			return r
		end`)
		sender := &recordingSender{}
		r := start(t.Context(), p, &fakeSources{}, nil, writer.NewDevices(sender, 10, quiet), nil, quiet)
		defer r.Stop()
		for _, x := range []float64{0, 1} {
			r.send(update{source: "x", value: x})
			synctest.Wait()
			if o := r.Status().Outputs["x"]; o.Reason != "waiting" || len(sender.sent) > 0 {
				t.Fatal(o, sender.sent)
			}
		}
		r.send(update{source: "y", value: 10.0})
		synctest.Wait()
		if o := r.Status().Outputs["x"]; o.Dependencies != "all" || o.Reason != "" || !slices.Equal(sender.sent, []string{"http://device.local/x=1"}) {
			t.Fatal(o, sender.sent)
		}
	})
}

func TestFailedAttemptFreshness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{Sources: []plan.Source{{ID: "x", Freshness: plan.Freshness{MaxSilence: time.Minute, MaxSourceAge: 10 * time.Second}}},
			Sinks: []plan.Sink{{ID: "x", Entry: "Meter"}}}
		r := Start(t.Context(), p, &fakeSources{}, newSinks(), quiet)
		defer r.Stop()
		now := time.Now().UTC()
		r.send(measurement("x", 21.5, "Good", now))
		synctest.Wait()
		first := r.Status().Outputs["x"].LastUsable
		if first == nil || first.Freshness != "fresh" {
			t.Fatal(first)
		}
		check := func(u update, reason, want string) {
			t.Helper()
			r.send(u)
			synctest.Wait()
			o := r.Status().Outputs["x"]
			if o.Reason != reason || o.Freshness != want || o.Evidence.Freshness != want || o.LastUsable != first || !o.Evidence.ValidUntil.IsZero() {
				t.Fatalf("%s: got %s, evidence %+v", reason, o.Freshness, o.Evidence)
			}
		}
		check(update{source: "x", err: errors.New("offline")}, "sourceFailure", "unknown")
		for _, at := range []time.Time{{}, now.Add(time.Nanosecond), now.Add(-10 * time.Second)} {
			check(measurement("x", 22, "Bad", at), "rejectedQuality", "unknown")
		}
		check(measurement("x", 22, "Uncertain", now), "rejectedQuality", "fresh")
	})
}

func TestMaximumInputSkew(t *testing.T) {
	var r Runner
	sink := plan.Sink{Policy: plan.OutputPolicy{MaxInputSkew: math.MaxInt64}}
	newest := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	oldest := newest.Add(-sink.Policy.MaxInputSkew)
	for _, want := range []string{"", "inputSkew"} {
		samples := map[string]Value{
			"a": {Metadata: measurement("a", 1, "Good", oldest).meta},
			"b": {Metadata: measurement("b", 2, "Good", newest).meta},
		}
		if _, got := r.assess(samples, []string{"a", "b"}, sink); got != want {
			t.Fatalf("oldest %v: got %q, want %q", oldest, got, want)
		}
		oldest = oldest.Add(-time.Nanosecond)
	}
}
