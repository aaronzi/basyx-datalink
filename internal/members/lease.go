// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package members

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// leaseFor is how long a replica counts as live after its Lease was
	// last seen to change.
	leaseFor = 15 * time.Second
	// renewEvery is how often a replica renews its Lease and lists the
	// others.
	renewEvery = 5 * time.Second
	// syncFor bounds a sync's requests, so that a replica sees that it
	// must step down well before the others count it as gone.
	syncFor = renewEvery / 2
	// stepDownAfter is how long after its last renewal a replica that can
	// not renew stops counting itself: midway between the ticks of its
	// first and second failed sync, so that timer jitter can not move the
	// step down a tick later. It steps down within 12.5 s of the renewal.
	stepDownAfter = leaseFor - renewEvery - syncFor/2
	// joinAfter is how long a new replica waits before it takes AIMCs.
	// The others see its Lease within a tick and a sync, 7.5 s, and one
	// cut off from the API server steps down within 12.5 s of its last
	// list, which came before the new Lease.
	joinAfter = leaseFor
	// label marks the Leases of DataLink replicas; its value is the group.
	label = "basyx.eclipse.org/datalink"
	// microTime is the format of a Lease's renewTime.
	microTime = "2006-01-02T15:04:05.000000Z07:00"
)

// Lease is the set of replicas that renew a Kubernetes Lease of their group
// in one namespace, each its own. Others count as live while their Lease
// changes, by this replica's clock, so that the clocks of the nodes do not
// matter. This replica counts itself as live only while it can renew and
// list, and steps down before the others would count it as gone.
type Lease struct {
	API       string // such as https://10.96.0.1:443
	Namespace string
	Group     string
	Name      string // this replica's, such as its pod's
	TokenFile string // the service account token, read for each request
	Client    *http.Client
	Log       *slog.Logger

	now     func() time.Time // time.Now if nil
	once    sync.Once
	changed chan struct{}
	mu      sync.Mutex
	live    []string
	joined  time.Time            // the end of the first sync, or of one after renewals a lease apart
	synced  time.Time            // the start of the last sync that listed
	renewed time.Time            // the start of the last sync whose renewal landed
	sent    time.Time            // the start of a sync whose renewal got no answer; its renewTime is this cut to microseconds
	seen    map[string]leaseSeen // by Lease name
}

type leaseSeen struct {
	holder, version string
	at              time.Time // when the version was first seen
}

// leaseObject is the part of a coordination.k8s.io/v1 Lease that DataLink
// reads and writes.
type leaseObject struct {
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Metadata   struct {
		Name            string            `json:"name,omitempty"`
		ResourceVersion string            `json:"resourceVersion,omitempty"`
		Labels          map[string]string `json:"labels,omitempty"`
	} `json:"metadata"`
	Spec struct {
		HolderIdentity       string `json:"holderIdentity"`
		LeaseDurationSeconds int    `json:"leaseDurationSeconds"`
		RenewTime            string `json:"renewTime"`
	} `json:"spec"`
}

func (l *Lease) init() {
	l.once.Do(func() {
		l.changed = make(chan struct{}, 1)
		l.seen = map[string]leaseSeen{}
		if l.now == nil {
			l.now = time.Now
		}
	})
}

// Self gives this replica's name.
func (l *Lease) Self() string { return l.Name }

// Live gives the names of the live replicas.
func (l *Lease) Live() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	live := slices.Clone(l.live)
	// A paused process may resume its writers before its sync goroutine.
	// Its previous membership cannot authorize writes after lease expiry.
	if !l.renewed.IsZero() && l.now().Sub(l.renewed) >= leaseFor {
		return slices.DeleteFunc(live, func(name string) bool { return name == l.Name })
	}
	return live
}

// Changed receives a value when Live changes.
func (l *Lease) Changed() <-chan struct{} {
	l.init()
	return l.changed
}

// Run renews this replica's Lease and follows the others' until ctx is
// done, then deletes its Lease so that the others take its AIMCs at once.
func (l *Lease) Run(ctx context.Context) {
	l.init()
	t := time.NewTicker(renewEvery)
	defer t.Stop()
	for {
		l.sync(ctx)
		select {
		case <-ctx.Done():
			dctx, cancel := context.WithTimeout(context.Background(), renewEvery)
			defer cancel()
			if _, err := l.do(dctx, http.MethodDelete, "/"+l.leaseName(), "", nil, nil); err != nil {
				l.Log.Warn("deleting the replica's Lease failed", "error", err)
			}
			return
		case <-t.C:
		}
	}
}

// sync renews this replica's Lease, lists the group's, deletes those that
// expired, and updates Live.
func (l *Lease) sync(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, syncFor)
	defer cancel()
	start := l.now() // with the monotonic clock, which UTC and Truncate would drop
	items, err, renewErr := l.renewAndList(ctx, start)
	now := l.now() // the requests may have taken seconds
	l.mu.Lock()
	var renewed time.Time
	switch {
	case err != nil:
		l.Log.Warn("listing the replicas' Leases failed", "error", err)
	case renewErr != nil:
		l.Log.Warn("renewing the replica's Lease failed", "error", renewErr)
	default:
		renewed = start
	}
	if err == nil {
		l.synced = start
		present := map[string]bool{}
		for _, it := range items {
			name := it.Metadata.Name
			present[name] = true
			if t, perr := time.Parse(microTime, it.Spec.RenewTime); name == l.leaseName() && perr == nil && t.Equal(l.sent.Truncate(time.Microsecond)) && renewed.IsZero() && l.sent.After(l.renewed) {
				renewed = l.sent // an earlier renewal landed after all
			}
			if s, ok := l.seen[name]; ok && s.version == it.Metadata.ResourceVersion {
				continue
			}
			// From the end of the sync, which the renewal came before; even
			// a Lease seen for the first time, as its renewTime is by
			// another node's clock.
			l.seen[name] = leaseSeen{holder: it.Spec.HolderIdentity, version: it.Metadata.ResourceVersion, at: now}
		}
		for name := range l.seen {
			if !present[name] {
				delete(l.seen, name)
			}
		}
	}
	if err == nil && renewErr != nil {
		l.sent = start // it may have landed, with a late answer
	}
	if !renewed.IsZero() {
		// Renewals a lease apart, the others may have counted it as gone
		// and taken its AIMCs, and stop them only once they see it again.
		if l.renewed.IsZero() || now.Sub(l.renewed) >= leaseFor {
			l.joined = now
		}
		l.renewed = renewed
	}
	// As of the last good sync: after a failed one, the others may have
	// renewed since the last list.
	var live, expired []string
	for name, s := range l.seen {
		switch {
		case name == l.leaseName():
		case l.synced.Sub(s.at) < leaseFor:
			live = append(live, s.holder)
		case err == nil:
			expired = append(expired, name)
		}
	}
	// A renewal follows a good list, so this also steps down a replica
	// that can not list, before a new replica takes AIMCs it would miss.
	if !l.renewed.IsZero() && now.Sub(l.renewed) < stepDownAfter && now.Sub(l.joined) >= joinAfter {
		live = append(live, l.Name)
	}
	slices.Sort(live)
	live = slices.Compact(live)
	versions := map[string]string{}
	for _, name := range expired {
		versions[name] = l.seen[name].version
	}
	moved := !slices.Equal(live, l.live)
	if moved {
		l.live = live
	}
	l.mu.Unlock()
	if moved {
		l.Log.Info("the live replicas changed", "replicas", live)
		select {
		case l.changed <- struct{}{}:
		default: // a change not taken yet covers this one
		}
	}
	for name, version := range versions {
		// Only if it has not been renewed since.
		body := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"resourceVersion": version}}
		if status, err := l.do(ctx, http.MethodDelete, "/"+name, "application/json", body, nil); err != nil && status != http.StatusNotFound && status != http.StatusConflict {
			l.Log.Warn("deleting an expired Lease failed", "lease", name, "error", err)
		}
	}
}

// renewAndList lists the group's Leases and renews this replica's,
// creating it if it is missing. The list comes first: a replica that
// renews but can not list would step down while the others still count it.
func (l *Lease) renewAndList(ctx context.Context, now time.Time) (items []leaseObject, listErr, renewErr error) {
	var list struct {
		Items []leaseObject `json:"items"`
	}
	if _, err := l.do(ctx, http.MethodGet, "?labelSelector="+url.QueryEscape(label+"="+l.Group), "", nil, &list); err != nil {
		return nil, err, nil
	}
	var own leaseObject
	own.Spec.HolderIdentity = l.Name
	own.Spec.LeaseDurationSeconds = int(leaseFor / time.Second)
	own.Spec.RenewTime = now.UTC().Format(microTime)
	patch := map[string]any{"spec": own.Spec}
	status, err := l.do(ctx, http.MethodPatch, "/"+l.leaseName(), "application/merge-patch+json", patch, nil)
	if status == http.StatusNotFound {
		own.APIVersion, own.Kind = "coordination.k8s.io/v1", "Lease"
		own.Metadata.Name = l.leaseName()
		own.Metadata.Labels = map[string]string{label: l.Group}
		_, err = l.do(ctx, http.MethodPost, "", "application/json", own, nil)
	}
	if err != nil {
		return list.Items, nil, fmt.Errorf("%s: %w", l.leaseName(), err)
	}
	return list.Items, nil, nil
}

// leaseName joins with a dot, which a group can not contain, so that two
// groups never share a name.
func (l *Lease) leaseName() string { return l.Group + "." + l.Name }

// do sends a request for the namespace's Leases, path after their
// collection, and decodes the answer into out if it is not nil.
func (l *Lease) do(ctx context.Context, method, path, contentType string, body, out any) (int, error) {
	token, err := os.ReadFile(l.TokenFile)
	if err != nil {
		return 0, err
	}
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		payload = bytes.NewReader(b)
	}
	u := strings.TrimSuffix(l.API, "/") + "/apis/coordination.k8s.io/v1/namespaces/" + url.PathEscape(l.Namespace) + "/leases" + path
	req, err := http.NewRequestWithContext(ctx, method, u, payload)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := l.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode/100 != 2 {
		var status struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &status)
		return resp.StatusCode, fmt.Errorf("status %d %s", resp.StatusCode, status.Message)
	}
	if out != nil {
		return resp.StatusCode, json.Unmarshal(b, out)
	}
	return resp.StatusCode, nil
}
