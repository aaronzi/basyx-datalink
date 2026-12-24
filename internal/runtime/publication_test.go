// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/jsonization"
	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/aasutil"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

const qualityID = "https://example.org/quality"

var address = dq.Address{Submodel: "https://example.org/data", Path: "Reading"}

// Each successful request changes just one Property. synctest.Wait separates
// reads from edits to the fixture. The real writer and publisher run together.
type qualityRepo struct {
	onTarget func()
	aasclient.Submodels
	mu                    sync.Mutex
	sm, target            types.ISubmodel
	scalar                types.IProperty
	snapshot              types.ISubmodelElementCollection
	gets, puts, scalars   int
	fail, refuse, missing bool
	pause, block          chan struct{}
	history               []types.ISubmodelElementCollection
}

func fixtureSubmodel(t *testing.T, path string, index int) types.ISubmodel {
	t.Helper()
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
	return env.Submodels()[index]
}
func fixture(t *testing.T) *qualityRepo {
	t.Helper()
	sm := fixtureSubmodel(t, "../../examples/dataquality/instance.json", 0)
	target := fixtureSubmodel(t, "../../docs/freshness-example.json", 2)
	return &qualityRepo{sm: sm, target: target, scalar: target.SubmodelElements()[0].(types.IProperty), snapshot: aasutil.Children(sm.SubmodelElements()[0])[1].(types.ISubmodelElementCollection)}
}

func (q *qualityRepo) Get(_ context.Context, id string, _ bool) (types.ISubmodel, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.gets++
	switch id {
	case qualityID:
		if q.missing {
			return nil, errors.New("private reason")
		}
		return q.sm, nil
	case address.Submodel:
		if q.onTarget != nil {
			q.onTarget()
		}
		// As with HTTP, a reader owns its copy while scalar writes continue.
		obj, err := jsonization.ToJsonable(q.target)
		if err != nil {
			return nil, err
		}
		return jsonization.SubmodelFromJsonable(obj)
	default:
		panic("unconfigured destination")
	}
}

func (q *qualityRepo) Replace(ctx context.Context, id, path string, e types.ISubmodelElement) error {
	v := e.(types.ISubmodelElementCollection)
	if id != qualityID || !strings.HasSuffix(path, ".Snapshot") {
		panic("unexpected PUT")
	}
	q.mu.Lock()
	q.puts++
	q.mu.Unlock()
	if q.block != nil {
		select {
		case <-q.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.refuse {
		return errors.New("private reason")
	}
	entry := aasutil.Child(q.sm.SubmodelElements(), "", strings.TrimSuffix(path, ".Snapshot"))
	aasutil.Child(aasutil.Children(entry), "", "Snapshot").(types.ISubmodelElementCollection).SetValue(v.Value())
	q.history = append(q.history, v)
	return nil
}

func (q *qualityRepo) Patch(ctx context.Context, id, path string, e types.ISubmodelElement) error {
	v := *e.(types.IProperty).Value()
	if id != address.Submodel {
		panic("unexpected PATCH")
	}
	q.mu.Lock()
	q.scalars++
	pause := q.pause
	q.mu.Unlock()
	if pause != nil {
		select {
		case <-pause:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail {
		return errors.New("private scalar failure")
	}
	aasutil.Child(q.target.SubmodelElements(), "", path).(types.IProperty).SetValue(&v)
	return nil
}

func snapshotText(t *testing.T, e types.ISubmodelElementCollection) string {
	t.Helper()
	obj, err := jsonization.ToJsonable(e)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (q *qualityRepo) read(t *testing.T, when time.Time, want string) dq.Result {
	t.Helper()
	q.mu.Lock()
	defer q.mu.Unlock()
	entries, ok := dq.Entries(q.sm, qualityID)
	if !ok {
		t.Fatal("invalid fixture")
	}
	result := dq.Read(entries["Meter"], q.target, address, when, 0)
	if result.State != want || result.ScalarIdentity != "unknown" {
		t.Fatalf("want %s, got %+v, snapshot %v", want, result, q.snapshot.Value())
	}
	return result
}

func runQuality(t *testing.T, repo *qualityRepo, capacity int) (*Supervisor, *Runner) {
	w := writer.New(repo, 50, quiet)
	go w.Run(t.Context())
	s := NewSupervisor(&fakeSources{}, w, quiet)
	p := plan.Plan{ID: "map#0", Fingerprint: "first", QueueCapacity: capacity, Sources: []plan.Source{{ID: "Reading", Freshness: plan.Freshness{MaxSilence: 5 * time.Second}}},
		Sinks: []plan.Sink{{ID: "Reading", Entry: "Meter", Submodel: address.Submodel, Path: address.Path, IDShort: "Reading", ValueType: types.DataTypeDefXSDDouble}}}
	s.Apply(t.Context(), []plan.Plan{p})
	go s.Publish(t.Context(), repo, qualityID, func(id string) bool { return id == "map#0" })
	synctest.Wait()
	return s, s.runners["first"]
}

func advance(d time.Duration) { synctest.Wait(); time.Sleep(d); synctest.Wait() }

func TestOfflineAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		start := time.Now().UTC()
		send := func(v float64, status string) {
			r.send(measurement("Reading", v, status, time.Now().UTC()))
			advance(150 * time.Millisecond)
		}
		send(21.5, "Good")
		first := q.read(t, time.Now(), "usableSnapshot").Snapshot
		if first.Written.Value != "21.5" || first.Current.Quality != "Good" || !first.Current.ValidUntil.Equal(start.Add(5*time.Second)) {
			t.Fatal(first)
		}
		q.read(t, start.Add(5*time.Second-time.Nanosecond), "usableSnapshot")
		q.read(t, start.Add(5*time.Second), "stale")
		if q.puts != 1 || q.gets != 2 {
			t.Fatal(q.puts, q.gets)
		}
		for _, status := range []string{"Bad", "Uncertain"} {
			send(22, status)
			snap := q.read(t, time.Now(), "unknown").Snapshot
			if snap.Current.Quality != status || snap.Reason != "rejectedQuality" || snap.Written.Value != "21.5" || snap.Written.ValidUntil != first.Written.ValidUntil || snap.LastUsable.Quality != "Good" {
				t.Fatal(snap)
			}
		}
		advance(5 * time.Second)
		q.read(t, time.Now(), "stale")
		send(21.5, "")
		snap := q.read(t, time.Now(), "usableSnapshot").Snapshot
		if snap.Current.Quality != "Unknown" || !snap.Current.SourceTime.IsZero() || snap.Written.Quality != "Good" || snap.Written.WrittenAt != first.Written.WrittenAt || !snap.Current.ValidUntil.After(first.Written.ValidUntil) || q.scalars != 1 {
			t.Fatal(snap)
		}
		advance(5 * time.Second)
		if q.read(t, time.Now(), "stale").Snapshot.Reason != "stale" {
			t.Fatal("missing stale transition")
		}
		t.Logf("steady, rejections, expiry and recovery: %d GET, %d companion PUT, %d scalar PATCH", q.gets, q.puts, q.scalars)
	})
}

func TestInterleavings(t *testing.T) {
	for _, capacity := range []int{0, 2} {
		synctest.Test(t, func(t *testing.T) {
			q := fixture(t)
			s, r := runQuality(t, q, capacity)
			defer s.StopAll()
			send := func(v float64, status string) {
				r.send(measurement("Reading", v, status, time.Now().UTC()))
				advance(150 * time.Millisecond)
			}
			send(21.5, "Good")
			q.mu.Lock()
			q.pause = make(chan struct{})
			q.mu.Unlock()
			send(22, "")
			before := q.read(t, time.Now(), "unknown").Snapshot
			if before.Active == nil || before.Active.Quality != "Unknown" || before.Written.Value != "21.5" || before.SameValue {
				t.Fatal(before)
			}
			q.fail = true
			close(q.pause)
			advance(150 * time.Millisecond)
			failed := q.read(t, time.Now(), "unknown").Snapshot
			if failed.Failed == nil || failed.Pending == nil || failed.Failed.ReceivedAt != before.Active.ReceivedAt || failed.Written.Value != "21.5" {
				t.Fatal(failed)
			}
			q.mu.Lock()
			q.fail = false
			q.refuse = true
			q.mu.Unlock()
			advance(1200 * time.Millisecond)
			q.read(t, time.Now(), "inconsistent")
			q.mu.Lock()
			q.refuse = false
			q.mu.Unlock()
			advance(1200 * time.Millisecond)
			snap := q.read(t, time.Now(), "usableSnapshot").Snapshot
			if snap.Written.Value != "22" || snap.Written.Quality != "Unknown" || snap.Written.ValidUntil != before.Active.ValidUntil {
				t.Fatal(snap)
			}
			send(21.5, "")
			q.read(t, time.Now(), "usableSnapshot")
			// Interleave reads from all prefixes, including A after B and the old A.
			entries, _ := dq.Entries(q.sm, qualityID)
			for _, raw := range q.history {
				if strings.Contains(snapshotText(t, raw), "private") {
					t.Fatal("unsanitized message")
				}
				for _, scalar := range []string{"21.5", "22"} {
					q.scalar.SetValue(&scalar)
					e := entries["Meter"]
					e.Snapshot = raw
					result := dq.Read(e, q.target, address, time.Now(), 0)
					if result.ScalarIdentity != "unknown" || result.State == "usableSnapshot" && (result.Snapshot.Written.Value != scalar || scalar == "22" && result.Snapshot.Current.Quality == "Good") {
						t.Fatal(raw)
					}
				}
			}
		})
	}
}

func TestCompanionIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		q.mu.Lock()
		q.missing = true
		q.mu.Unlock()
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		state := func(want string) {
			t.Helper()
			o := s.Status()[0].Outputs["Reading"]
			if o.Publication.State != want || o.Written == nil {
				t.Fatalf("want %s got %+v", want, o.Publication)
			}
		}
		r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
		advance(200 * time.Millisecond)
		state("unavailable")
		q.mu.Lock()
		q.missing = false
		q.refuse = true
		q.mu.Unlock()
		advance(time.Second)
		state("failed")
		q.mu.Lock()
		q.refuse = false
		q.mu.Unlock()
		advance(2200 * time.Millisecond)
		state("available")
		if s.Status()[0].Outputs["Reading"].Publication.LastSuccess.IsZero() {
			t.Fatal("missing success")
		}
		// Delete, retarget and recreate without changing the mapping.
		q.mu.Lock()
		q.missing = true
		q.mu.Unlock()
		advance(2 * time.Second)
		state("unavailable")
		q.mu.Lock()
		q.missing = false
		ref := aasutil.Children(q.sm.SubmodelElements()[0])[0].(types.IReferenceElement).Value()
		ref.Keys()[1].SetValue("MeasuredAt")
		q.mu.Unlock()
		advance(2200 * time.Millisecond)
		state("invalid")
		q.mu.Lock()
		ref.Keys()[1].SetValue("Reading")
		q.snapshot.SetValue(nil)
		q.mu.Unlock()
		advance(5 * time.Second)
		state("available")
		q.read(t, time.Now(), "stale")
		if q.scalars != 1 {
			t.Fatal(q.scalars)
		}
	})
}

func TestPublicationChecksTargetAndOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		pub := r.publications[0]
		owns := func(string) bool { return true }
		q.target.SetSubmodelElements([]types.ISubmodelElement{q.scalar, q.scalar})
		if state, _ := pub.publish(t.Context(), q, qualityID, owns); state != "invalid" {
			t.Fatal(state)
		}
		q.target.SetSubmodelElements([]types.ISubmodelElement{q.scalar})
		if state, _ := pub.publish(t.Context(), q, qualityID, func(string) bool { return false }); state != "unavailable" {
			t.Fatal(state)
		}
		if q.puts != 0 {
			t.Fatal("unexpected publication")
		}
	})
}

func TestPublicationWithheldValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
		advance(50 * time.Millisecond)
		q.mu.Lock()
		q.scalar.SetValue(nil)
		q.mu.Unlock()
		advance(100 * time.Millisecond)
		if q.puts != 0 || s.Status()[0].Outputs["Reading"].Publication.State != "unavailable" {
			t.Fatal("copied a withheld scalar")
		}
	})
}

func TestPublicationRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		q.block = make(chan struct{})
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
		advance(200 * time.Millisecond)
		s.Apply(t.Context(), []plan.Plan{r.plan})
		if s.runners["first"] != r {
			t.Fatal("resync restarted plan")
		}
		p := r.plan
		p.Fingerprint = "replacement"
		s.Apply(t.Context(), []plan.Plan{p})
		synctest.Wait()
		close(q.block)
		advance(500 * time.Millisecond)
		if len(q.history) != 1 || strings.Contains(snapshotText(t, q.history[0]), "21.5") {
			t.Fatal(q.history)
		}
		q.read(t, time.Now(), "unknown")
		s.runners["replacement"].send(measurement("Reading", 22, "", time.Time{}))
		advance(200 * time.Millisecond)
		q.read(t, time.Now(), "usableSnapshot")
	})
}

func TestPublicationBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		for i := range 100 {
			r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
			advance(100 * time.Millisecond)
			if i%10 == 0 {
				q.read(t, time.Now(), "usableSnapshot")
			}
		}
		if q.puts != 4 || q.scalars != 1 || q.gets != 8 {
			t.Fatal(q.gets, q.puts, q.scalars)
		}
		t.Logf("100 equal observations in 10 s: %d GET, %d companion PUT, %d scalar PATCH", q.gets, q.puts, q.scalars)
		prev := q.puts
		for i := range 1000 {
			r.send(measurement("Reading", float64(i), "Good", time.Now().UTC()))
		}
		advance(time.Second)
		if q.puts-prev > 2 || *q.scalar.Value() != "999" {
			t.Fatal(q.puts)
		}
		t.Logf("burst of 1000: %d companion PUT", q.puts-prev)
		q.mu.Lock()
		prev = q.puts
		q.refuse = true
		q.mu.Unlock()
		for i := range 100 {
			r.send(measurement("Reading", float64(i), "Good", time.Now().UTC()))
			advance(100 * time.Millisecond)
		}
		if q.puts-prev != 4 || *q.scalar.Value() != "99" {
			t.Fatal(q.puts)
		}
		t.Logf("10 s refusal: %d companion attempts", q.puts-prev)
	})
}

func TestPublicationBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		q.mu.Lock()
		q.pause = make(chan struct{})
		q.mu.Unlock()
		s, r := runQuality(t, q, 1)
		defer s.StopAll()
		original := time.Now().UTC()
		r.send(measurement("Reading", 21.5, "Good", original))
		advance(time.Second)
		for range 100 {
			r.send(measurement("Reading", 22, "Good", time.Now().UTC()))
		}
		r.send(measurement("Reading", 22, "Bad", time.Now().UTC()))
		synctest.Wait()
		if s.Status()[0].Queued != 1 {
			t.Fatal("queue not bounded")
		}
		close(q.pause)
		advance(200 * time.Millisecond)
		snap := q.read(t, time.Now(), "unknown").Snapshot
		if snap.Current.Quality != "Bad" || snap.Written.Value != "21.5" || !snap.Written.ValidUntil.Equal(original.Add(5*time.Second)) {
			t.Fatal(snap)
		}
	})
}

func TestStudioPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := plan.Plan{Script: compile(t, studioFlow)}
		for _, id := range []string{"Voltage", "Current", "Temperature", "ErrorCode"} {
			f := plan.Freshness{MaxSilence: time.Minute}
			if id == "Current" {
				f = plan.Freshness{MaxSilence: 5 * time.Second, MaxSourceAge: 8 * time.Second}
			}
			if id == "Voltage" {
				f.MaxSourceAge = 30 * time.Second
			}
			p.Sources = append(p.Sources, plan.Source{ID: id, Freshness: f})
		}
		for _, id := range []string{"CurrentA", "CalculatedPowerW", "TemperatureF", "Status", "HasError"} {
			sink := plan.Sink{ID: id, Entry: id, Path: id, IDShort: id, Submodel: address.Submodel, ValueType: types.DataTypeDefXSDDouble}
			if id == "Status" {
				sink.ValueType = types.DataTypeDefXSDString
			}
			if id == "HasError" {
				sink.ValueType = types.DataTypeDefXSDBoolean
			}
			if id == "CalculatedPowerW" {
				sink.Policy = plan.OutputPolicy{RequireGood: true, MaxInputSkew: 3 * time.Second}
			}
			p.Sinks = append(p.Sinks, sink)
		}
		q := fixture(t)
		q.sm.SetSubmodelElements(nil)
		q.target.SetSubmodelElements(nil)
		for _, sink := range p.Sinks {
			sm := fixture(t).sm
			e := sm.SubmodelElements()[0]
			e.SetIDShort(new(sink.ID))
			aasutil.Children(e)[0].(types.IReferenceElement).Value().Keys()[1].SetValue(sink.ID)
			q.sm.SetSubmodelElements(append(q.sm.SubmodelElements(), e))
			prop := types.NewProperty(sink.ValueType)
			prop.SetIDShort(new(sink.ID))
			q.target.SetSubmodelElements(append(q.target.SubmodelElements(), prop))
		}
		w := writer.New(q, 1000, quiet)
		go w.Run(t.Context())
		s := NewSupervisor(&fakeSources{}, w, quiet)
		s.Apply(t.Context(), []plan.Plan{p})
		defer s.StopAll()
		go s.Publish(t.Context(), q, qualityID, func(string) bool { return true })
		r := s.runners[p.Fingerprint]
		read := func(name, want string) string {
			t.Helper()
			q.mu.Lock()
			defer q.mu.Unlock()
			entries, ok := dq.Entries(q.sm, qualityID)
			if !ok {
				t.Fatal("invalid Studio model")
			}
			got := dq.Read(entries[name], q.target, dq.Address{Submodel: address.Submodel, Path: name}, time.Now(), 0)
			if got.State != want || got.Snapshot == nil {
				t.Fatalf("%s: %+v", name, got)
			}
			return got.Snapshot.Written.Value
		}
		start := time.Now().UTC()
		send := func(id string, v float64, stamp time.Time) {
			r.send(measurement(id, v, "Good", stamp))
			synctest.Wait()
		}
		send("Voltage", 238, start.Add(-5*time.Second))
		send("Temperature", 26, start)
		send("ErrorCode", 5, start)
		advance(time.Second)
		send("Current", 527, start.Add(-3*time.Second))
		advance(time.Second)
		power := r.publications[1]
		snap := power.snapshot()
		if !snap.Current.ValidUntil.Equal(start.Add(5*time.Second)) || !snap.Current.ReceivedAt.Equal(start) || !snap.Current.SourceTime.Equal(start.Add(-5*time.Second)) || snap.Reason != "" || !snap.RequireGood || snap.MaxInputSkew != 3*time.Second || read("CalculatedPowerW", "usableSnapshot") != "125.426" || read("CurrentA", "usableSnapshot") != "0.527" || read("Status", "usableSnapshot") != "Current limit" || read("HasError", "usableSnapshot") != "true" {
			t.Fatal(snap)
		}
		advance(3 * time.Second)
		send("Temperature", 21, time.Now().UTC())
		for i, pub := range r.publications {
			got := pub.snapshot()
			if (got.Reason == "stale") != (i < 2) || got.Current.Quality != "Good" {
				t.Fatal(i, got)
			}
		}
		advance(time.Second)
		read("CurrentA", "stale")
		read("CalculatedPowerW", "stale")
		read("HasError", "usableSnapshot")
		read("Status", "usableSnapshot")
		temp, err := strconv.ParseFloat(read("TemperatureF", "usableSnapshot"), 64)
		if err != nil || math.Abs(temp-69.8) > 1e-10 || !power.snapshot().LastUsable.ValidUntil.Equal(snap.Current.ValidUntil) {
			t.Fatal(temp, err)
		}
		send("Current", 527, time.Time{})
		if power.snapshot().Reason != "stale" {
			t.Fatal("missing source time renewed reading")
		}
		send("Current", 527, time.Now().UTC())
		if power.snapshot().Reason != "inputSkew" {
			t.Fatal(power.snapshot())
		}
		send("Voltage", 238, time.Now().UTC())
		if got := power.snapshot(); got.Reason != "" || !got.Current.ValidUntil.Equal(time.Now().UTC().Add(5*time.Second)) {
			t.Fatal(got)
		}
		advance(time.Second)
		read("CalculatedPowerW", "usableSnapshot")
		read("CurrentA", "usableSnapshot")
	})
}

func (q *qualityRepo) Value(_ context.Context, id, path string) (any, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if id != address.Submodel || path != address.Path {
		panic("unexpected initial read")
	}
	return *q.scalar.Value(), nil
}

func TestPublicationRestartAfterScalar(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
		advance(200 * time.Millisecond)
		q.read(t, time.Now(), "usableSnapshot")
		q.mu.Lock()
		q.refuse = true
		q.mu.Unlock()
		r.send(measurement("Reading", 22, "Good", time.Now().UTC()))
		advance(200 * time.Millisecond)
		q.read(t, time.Now(), "inconsistent")
		s.StopAll()
		q.mu.Lock()
		q.refuse = false
		q.mu.Unlock()
		w := writer.New(q, 50, quiet)
		w.CheckInitial = true
		go w.Run(t.Context())
		s = NewSupervisor(&fakeSources{}, w, quiet)
		s.Apply(t.Context(), []plan.Plan{r.plan})
		defer s.StopAll()
		go s.Publish(t.Context(), q, qualityID, func(string) bool { return true })
		r = s.runners["first"]
		r.send(measurement("Reading", 22, "Good", time.Now().UTC()))
		advance(200 * time.Millisecond)
		q.read(t, time.Now(), "unknown")
		if q.scalars != 2 || r.publications[0].snapshot().Written != nil {
			t.Fatal("initial GET counted as a write")
		}
		r.send(measurement("Reading", 23, "Good", time.Now().UTC()))
		advance(200 * time.Millisecond)
		q.read(t, time.Now(), "usableSnapshot")
	})
}

func TestIndependentPublicationAfterOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		q.pause = make(chan struct{})
		s, r := runQuality(t, q, 1)
		defer s.StopAll()
		p := r.plan
		p.Fingerprint = "two"
		p.Sources = append(p.Sources, plan.Source{ID: "Other"})
		p.Sinks = append(p.Sinks, plan.Sink{ID: "Other", Path: "Other", ValueType: types.DataTypeDefXSDDouble})
		s.Apply(t.Context(), []plan.Plan{p})
		r = s.runners["two"]
		r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
		advance(150 * time.Millisecond)
		r.send(measurement("Other", 22, "Bad", time.Now().UTC()))
		synctest.Wait()
		close(q.pause)
		advance(200 * time.Millisecond)
		q.read(t, time.Now(), "usableSnapshot")
		if r.Status().Outputs["Other"].Quality != "Bad" {
			t.Fatal("lost overflow rejection")
		}
	})
}

func TestWaitingDuringPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		q.mu.Lock()
		q.onTarget = func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.refreshOutputs(true, nil)
		}
		q.mu.Unlock()
		r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
		advance(150 * time.Millisecond)
		q.mu.Lock()
		n := q.puts
		q.mu.Unlock()
		if n != 0 {
			t.Fatal("published transient wait")
		}
		advance(200 * time.Millisecond)
		if q.puts != 1 || q.read(t, time.Now(), "unknown").Snapshot.Reason != "waiting" {
			t.Fatal("persistent wait missing")
		}
	})
}

// Reverse one example mapping in memory. Even an explicit device allow
// rule cannot make a companion event into a command.
func TestPublicationCannotTriggerDevice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		const path = "../../docs/freshness-example.json"
		aid, aimc := fixtureSubmodel(t, path, 0), fixtureSubmodel(t, path, 1)
		get := func(id string) (types.ISubmodel, error) {
			if id == aid.ID() {
				return aid, nil
			}
			if id == qualityID {
				return q.sm, nil
			}
			return nil, errors.New("unexpected model")
		}
		el := aid.SubmodelElements()[0]
		for _, name := range []string{"InteractionMetadata", "properties", "Sample"} {
			el = aasutil.Child(aasutil.Children(el), "", name)
		}
		sample := aasutil.Children(el)
		aasutil.Child(sample, "", "type").(types.IProperty).SetValue(new("string"))
		form := aasutil.Child(sample, "", "forms")
		aasutil.Child(aasutil.Children(form), "", "mqv_controlPacket").(types.IProperty).SetValue(new("publish"))
		el.(types.ISubmodelElementCollection).SetValue(sample[:3]) // drop the object members
		mapping := aasutil.Children(aimc.SubmodelElements()[0])[0]
		first := func(name string) types.IReferenceElement {
			list := aasutil.Child(aasutil.Children(mapping), "", name+"s").(types.ISubmodelElementList)
			list.SetValue(list.Value()[:1])
			return aasutil.Child(aasutil.Children(list.Value()[0]), "", name).(types.IReferenceElement)
		}
		src, sink := first("Source"), first("Sink")
		sink.SetValue(src.Value())
		sink.Value().SetKeys(sink.Value().Keys()[:5]) // write the complete Sample
		keys := []types.IKey{types.NewKey(types.KeyTypesSubmodel, qualityID), types.NewKey(types.KeyTypesSubmodelElementCollection, "Meter"), types.NewKey(types.KeyTypesSubmodelElementCollection, "Snapshot")}
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		devices := &fakeDevices{fakeSinks: newSinks()}
		s.Devices = devices
		for _, n := range []int{2, 3} {
			src.SetValue(types.NewReference(types.ReferenceTypesModelReference, keys[:n]))
			opts := plan.Options{Events: true, Writes: []plan.WriteAllow{{AID: aid.ID(), Interface: "InterfaceMQTT", Origin: "mqtt://broker.invalid:1883", From: []string{qualityID}}}}
			control, err := plan.Compile(aimc, get, opts)
			if err != nil || len(control) != 1 || len(control[0].Findings) > 0 || !control[0].Writes() {
				t.Fatal(err, control)
			}
			opts.Companion.Submodel = qualityID
			blocked, err := plan.Compile(aimc, get, opts)
			if err != nil || len(blocked) != 1 || !strings.Contains(strings.Join(blocked[0].Findings, " "), "reserved dataQuality submodel") {
				t.Fatal(err, blocked)
			}
			s.Apply(t.Context(), []plan.Plan{r.plan, blocked[0]})
			r.send(measurement("Reading", float64(n), "Good", time.Now().UTC()))
			advance(150 * time.Millisecond)
			s.Trigger(qualityID, "snapshot changed")
			advance(time.Second)
			if primed, _, writes := devices.counts(); primed != 0 || writes != 0 || q.read(t, time.Now(), "usableSnapshot").Snapshot.Written.Value != strconv.Itoa(n) {
				t.Fatal(primed, writes)
			}
		}
	})
}

func TestPublicationNormalizesNumericReadback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		r.send(measurement("Reading", 1e6, "Good", time.Now().UTC()))
		advance(6 * time.Second)
		q.mu.Lock()
		record := q.snapshot.Value()[0]
		written := aasutil.Child(aasutil.Children(record), "", "Written")
		value := aasutil.Child(aasutil.Children(written), "", "Value").(types.IProperty)
		if *value.Value() != "1e+06" {
			t.Fatal(*value.Value())
		}
		value.SetValue(new("1000000"))
		prior := q.puts
		q.mu.Unlock()
		advance(61 * time.Second)
		if q.puts != prior {
			t.Fatal("rewrote unchanged observation", q.puts, prior)
		}
		q.mu.Lock()
		value.SetValue(new("1000000.00000000001"))
		q.mu.Unlock()
		advance(31 * time.Second)
		if q.puts != prior+1 {
			t.Fatal("lost numeric precision", q.puts)
		}
	})
}

func TestQueuedRejectionExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := fixture(t)
		s, r := runQuality(t, q, 0)
		defer s.StopAll()
		r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
		advance(150 * time.Millisecond)
		first := q.read(t, time.Now(), "usableSnapshot").Snapshot
		// The previous sample's watch is still live. The failed attempt has
		// spent nearly its entire silence budget in the queue.
		at := time.Now().UTC().Add(-5*time.Second + time.Nanosecond)
		bad := measurement("Reading", 22, "Bad", at)
		bad.meta.ReceivedAt = at
		r.send(bad)
		synctest.Wait()
		pub := r.publications[0]
		if got := pub.snapshot().Current.Freshness; got != "fresh" {
			t.Fatal(got)
		}
		advance(time.Nanosecond)
		if got := pub.snapshot().Current.Freshness; got != "unknown" {
			t.Fatal(got)
		}
		advance(150 * time.Millisecond)
		result := q.read(t, first.Written.ValidUntil, "stale")
		if result.Snapshot.Current.Freshness != "unknown" || result.Snapshot.Reason != "rejectedQuality" || result.Snapshot.Written.ValidUntil != first.Written.ValidUntil {
			t.Fatal(result)
		}
	})
}

func TestRejectedSampleOutlivesReading(t *testing.T) {
	for _, reason := range []string{"rejectedQuality", "sourceFailure", "missingInput"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := fixture(t)
				s, r := runQuality(t, q, 0)
				defer s.StopAll()
				r.send(measurement("Reading", 21.5, "Good", time.Now().UTC()))
				advance(time.Second)
				first := q.read(t, time.Now(), "usableSnapshot").Snapshot
				u := update{source: "Reading"}
				switch reason {
				case "rejectedQuality":
					u = measurement("Reading", 22, "Bad", time.Now().UTC())
				case "sourceFailure":
					u.err = errors.New("offline")
					u.meta.ReceivedAt = time.Now()
				}
				r.send(u)
				advance(4200 * time.Millisecond)
				// The watch expired for 21.5. The attempt is a second newer.
				got := q.read(t, time.Now(), "stale").Snapshot
				if got.Current.Freshness != "unknown" || got.Reason != reason || got.Written.ValidUntil != first.Written.ValidUntil {
					t.Fatalf("watch relabeled the attempt: %+v", got)
				}
			})
		})
	}
}
