// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package events follows the CloudEvents that BaSyx Go publishes when a
// submodel is created, updated or deleted, from its event feed or from an
// MQTT, AMQP or Kafka broker.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The event types DataLink follows.
const (
	SubmodelCreated = "io.admin-shell.submodel.created.v1"
	SubmodelUpdated = "io.admin-shell.submodel.updated.v1"
	SubmodelDeleted = "io.admin-shell.submodel.deleted.v1"
)

// Event is a change of a submodel.
type Event struct {
	ID         string
	Type       string
	Subject    string    // the submodel ID
	SemanticID string    // the last key of the submodel's semantic ID, as BaSyx Go sends it, or ""
	Time       time.Time // when BaSyx Go made the change, or zero
}

// Feed polls the event feed of BaSyx Go (GET /events).
type Feed struct {
	URL      string // the API base, without /events
	Interval time.Duration
	Client   *http.Client
	Log      *slog.Logger
}

// overlap is how far before its start the feed is read, since a transaction
// that commits late can carry an older timestamp.
const overlap = time.Minute

// maxPages is how many pages one poll reads at most. With the default page
// size of 100 that is 10,000 events.
const maxPages = 100

// Run delivers the events from one minute before start on, until ctx is
// done. An event can be delivered twice. lost is called when the feed can
// not continue where it was, such as after its checkpoint expired, so that
// events in between may be missing.
func (f *Feed) Run(ctx context.Context, start time.Time, deliver func(Event), lost func()) {
	since := start.Add(-overlap)
	lastID, cursor := "", ""
	failing := ""
	pages := 0 // followed in this poll
	for {
		page, err := f.read(ctx, since, lastID, cursor)
		if ctx.Err() != nil {
			return
		}
		var status *statusError
		switch {
		case errors.As(err, &status) && status.code == http.StatusBadRequest && lastID != "" && cursor == "":
			// The checkpoint is unknown or expired: start again from now and
			// let a full discovery cover what is missing. A rejected cursor
			// is only dropped below; lastID still holds the position.
			f.Log.Warn("event feed lost its position; running a full discovery", "error", err)
			since, lastID, cursor = time.Now().Add(-overlap), "", ""
			lost()
			continue
		case err != nil:
			// Warn once per kind of failure: error bodies of BaSyx Go carry
			// a timestamp, so their text differs on every poll.
			kind := err.Error()
			if status != nil {
				kind = fmt.Sprint("status ", status.code)
			}
			if kind != failing {
				failing = kind
				f.Log.Warn("reading the event feed failed", "url", f.URL, "error", err, "retry", f.Interval.String())
			}
			cursor = ""
		default:
			if failing != "" {
				failing = ""
				f.Log.Info("reading the event feed again", "url", f.URL)
			}
			for _, e := range page.Records {
				deliver(e.event())
				lastID = e.ID
			}
			// A cursor is followed at once, but only for so many pages, so
			// that a server that never ends its cursors is not read in a loop.
			if cursor = page.Cursor; cursor != "" && pages < maxPages {
				pages++
				continue
			}
			pages = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(f.Interval):
		}
	}
}

type page struct {
	Records []record `json:"records"`
	Cursor  string   `json:"cursor"`
}

type record struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Subject string `json:"subject"`
	Time    string `json:"time"`
	Data    struct {
		SemanticID struct {
			Keys []struct {
				Value string `json:"value"`
			} `json:"keys"`
		} `json:"semanticId"`
	} `json:"data"`
}

func (r record) event() Event {
	e := Event{ID: r.ID, Type: r.Type, Subject: r.Subject}
	// A time that does not parse costs only the event's lag, not the event.
	e.Time, _ = time.Parse(time.RFC3339Nano, r.Time)
	if keys := r.Data.SemanticID.Keys; len(keys) > 0 {
		e.SemanticID = keys[0].Value
	}
	return e
}

type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("status %d: %s", e.code, e.body)
}

// read gets one page. A cursor carries the filter and the position, so it
// is sent alone.
func (f *Feed) read(ctx context.Context, since time.Time, lastID, cursor string) (*page, error) {
	q := url.Values{}
	switch {
	case cursor != "":
		q.Set("cursor", cursor)
	default:
		q.Set("filter", "rsql:event.type=in=("+SubmodelCreated+","+SubmodelUpdated+","+SubmodelDeleted+")")
		q.Set("presentation", "COMPACT")
		if lastID != "" {
			q.Set("lastEventId", lastID)
		} else {
			q.Set("since", since.UTC().Format(time.RFC3339Nano))
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(f.URL, "/")+"/events?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &statusError{resp.StatusCode, strings.TrimSpace(string(b))}
	}
	var p page
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&p); err != nil {
		return nil, fmt.Errorf("decoding a page of the event feed: %w", err)
	}
	return &p, nil
}
