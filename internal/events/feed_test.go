// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// feedServer answers each request with the next of pages and records the
// queries. After the last page it answers empty pages.
type feedServer struct {
	mu      sync.Mutex
	queries []url.Values
	pages   []any // a page, or an int status
}

func (s *feedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path != "/api/events" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	s.queries = append(s.queries, r.URL.Query())
	var next any = map[string]any{"records": []any{}}
	if len(s.pages) > 0 {
		next, s.pages = s.pages[0], s.pages[1:]
	}
	if code, ok := next.(int); ok {
		w.WriteHeader(code)
		return
	}
	_ = json.NewEncoder(w).Encode(next)
}

func (s *feedServer) query(i int) url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.queries) {
		return nil
	}
	return s.queries[i]
}

func rec(id, subject, semanticID string) map[string]any {
	r := map[string]any{"id": id, "type": SubmodelUpdated, "subject": subject, "data": map[string]any{"submodelId": subject}}
	if semanticID != "" {
		r["data"].(map[string]any)["semanticId"] = map[string]any{"type": "ExternalReference",
			"keys": []any{map[string]any{"type": "GlobalReference", "value": semanticID}}}
	}
	return r
}

func run(t *testing.T, s *feedServer, want int) ([]Event, int) {
	t.Helper()
	total := len(s.pages)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var (
		mu    sync.Mutex
		got   []Event
		lost  int
		start = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	)
	f := &Feed{URL: srv.URL + "/api/", Interval: 5 * time.Millisecond, Client: srv.Client(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go f.Run(ctx, start,
		func(e Event) { mu.Lock(); got = append(got, e); mu.Unlock() },
		func() { mu.Lock(); lost++; mu.Unlock() })
	for ctx.Err() == nil {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= want && s.query(total) != nil { // one request after the last page

			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	mu.Lock()
	defer mu.Unlock()
	return got, lost
}

func TestFeedFollowsCursorAndResumes(t *testing.T) {
	s := &feedServer{pages: []any{
		map[string]any{"records": []any{rec("e1", "urn:aimc", "https://aimc"), rec("e2", "urn:aid", "")}, "cursor": "c1"},
		map[string]any{"records": []any{}, "cursor": "c2"}, // an empty page can carry a cursor
		map[string]any{"records": []any{rec("e3", "urn:aimc", "https://aimc")}},
		http.StatusServiceUnavailable,
		map[string]any{"records": []any{rec("e4", "urn:x", "")}},
	}}
	got, lost := run(t, s, 4)
	if len(got) != 4 || lost != 0 {
		t.Fatalf("got %+v, lost %d", got, lost)
	}
	if got[0] != (Event{ID: "e1", Type: SubmodelUpdated, Subject: "urn:aimc", SemanticID: "https://aimc"}) || got[1].SemanticID != "" {
		t.Errorf("events %+v", got[:2])
	}
	first := s.query(0)
	if first.Get("since") != "2026-12-10T11:59:00Z" || first.Get("lastEventId") != "" ||
		first.Get("presentation") != "COMPACT" || first.Get("filter") == "" {
		t.Errorf("first query %v", first)
	}
	if q := s.query(1); q.Get("cursor") != "c1" || len(q) != 1 {
		t.Errorf("second query %v, want only the cursor", q)
	}
	if q := s.query(2); q.Get("cursor") != "c2" {
		t.Errorf("third query %v", q)
	}
	// After the cursors end, the feed resumes after the last event, also
	// after a failed request.
	for i := 3; i <= 4; i++ {
		if q := s.query(i); q.Get("lastEventId") != "e3" || q.Get("since") != "" {
			t.Errorf("query %d: %v, want lastEventId e3 without since", i, q)
		}
	}
}

func TestFeedLosesItsPosition(t *testing.T) {
	s := &feedServer{pages: []any{
		map[string]any{"records": []any{rec("e1", "urn:a", "")}},
		http.StatusBadRequest, // the checkpoint expired
		map[string]any{"records": []any{rec("e2", "urn:a", "")}},
	}}
	got, lost := run(t, s, 2)
	if len(got) != 2 || lost != 1 {
		t.Fatalf("got %+v, lost %d, want 2 events and one loss", got, lost)
	}
	if q := s.query(2); q.Get("since") == "" || q.Get("lastEventId") != "" {
		t.Errorf("query after the loss %v, want since", q)
	}
}

func TestFeedFirstRequestRejected(t *testing.T) {
	// A 400 before any event, such as for a filter the server does not
	// know, is a failure, not a lost position.
	s := &feedServer{pages: []any{
		http.StatusBadRequest,
		map[string]any{"records": []any{rec("e1", "urn:a", "")}},
	}}
	if got, lost := run(t, s, 1); len(got) != 1 || lost != 0 {
		t.Fatalf("got %+v, lost %d, want one event and no loss", got, lost)
	}
}

func TestFeedEndlessCursor(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		_, _ = io.WriteString(w, `{"records":[],"cursor":"same"}`)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	f := &Feed{URL: srv.URL + "/", Interval: 50 * time.Millisecond, Client: srv.Client(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	f.Run(ctx, time.Now(), func(Event) {}, func() {})
	mu.Lock()
	defer mu.Unlock()
	// Each poll reads maxPages+1 pages, and every poll does so again.
	if polls := 400/50 + 1; requests < 2*(maxPages+1) || requests > polls*(maxPages+1) {
		t.Fatalf("%d requests in 400ms, want %d to %d", requests, 2*(maxPages+1), polls*(maxPages+1))
	}
}

func TestFeedCursorRejected(t *testing.T) {
	// A cursor the server rejects is dropped; the feed resumes after the
	// last event without a full discovery.
	s := &feedServer{pages: []any{
		map[string]any{"records": []any{rec("e1", "urn:a", "")}, "cursor": "c1"},
		http.StatusBadRequest,
		map[string]any{"records": []any{rec("e2", "urn:a", "")}},
	}}
	got, lost := run(t, s, 2)
	if len(got) != 2 || lost != 0 {
		t.Fatalf("got %+v, lost %d, want 2 events and no loss", got, lost)
	}
	if q := s.query(2); q.Get("lastEventId") != "e1" || q.Get("cursor") != "" {
		t.Errorf("query after the rejected cursor %v, want lastEventId e1", q)
	}
}

func TestFeedWarnsOncePerFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		// Like BaSyx Go, with a timestamp that differs on every answer.
		_, _ = fmt.Fprintf(w, `{"messages":[{"code":"500","timestamp":"%s"}]}`, time.Now().Format(time.RFC3339Nano))
	}))
	t.Cleanup(srv.Close)
	var out syncBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	f := &Feed{URL: srv.URL + "/", Interval: 10 * time.Millisecond, Client: srv.Client(),
		Log: slog.New(slog.NewTextHandler(&out, nil))}
	f.Run(ctx, time.Now(), func(Event) {}, func() {})
	if n := strings.Count(out.String(), "reading the event feed failed"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, out.String())
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
