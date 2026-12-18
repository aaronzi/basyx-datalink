// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package iolinksim is a minimal IO-Link master for the tests: the process
// data and parameter resources of the REST API of JSON Integration for
// IO-Link (10.222), version 1, with format=byteArray, and its error bodies.
package iolinksim

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync"
	"testing"
)

// Master serves the devices' process data and parameters by device alias.
type Master struct {
	URL string // http://127.0.0.1:port

	mu     sync.Mutex
	input  map[string][]byte // by alias
	output map[string][]byte
	params map[string][]byte // by alias and parameter path, such as d/16 or d/60/subindices/2
	valid  bool
}

var resource = regexp.MustCompile(`^/iolink/v1/devices/([^/]+)/(processdata/getdata/value|processdata/value|parameters/(.+)/value)$`)

// New starts a master until the test ends. With a user, requests need it
// and the password with basic authentication.
func New(t testing.TB, user, password string) *Master {
	t.Helper()
	m := &Master{input: map[string][]byte{}, output: map[string][]byte{}, params: map[string][]byte{}, valid: true}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); user != "" && (u != user || p != password) {
			fail(w, http.StatusForbidden, 150, "Permission denied")
			return
		}
		m.serve(w, r)
	}))
	t.Cleanup(s.Close)
	m.URL = s.URL
	return m
}

func (m *Master) serve(w http.ResponseWriter, r *http.Request) {
	match := resource.FindStringSubmatch(r.URL.Path)
	if match == nil {
		fail(w, http.StatusNotFound, 301, "Resource not found")
		return
	}
	if f := r.URL.Query().Get("format"); f != "" && f != "byteArray" {
		fail(w, http.StatusBadRequest, 305, "Query parameter value invalid")
		return
	}
	alias, what := match[1], match[2]
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.input[alias]; !ok {
		fail(w, http.StatusNotFound, 304, "DeviceAlias not found")
		return
	}
	var store map[string][]byte
	key := alias
	switch {
	case match[3] != "":
		store, key = m.params, alias+"/"+match[3]
		if _, ok := store[key]; !ok {
			fail(w, http.StatusNotFound, 309, "Parameter not found")
			return
		}
	case what == "processdata/getdata/value" && r.Method == http.MethodGet:
		// Version 1.0.0 of the API's schema: under getData, as ioLink.
		reply(w, map[string]any{"getData": map[string]any{"ioLink": map[string]any{"valid": m.valid, "value": numbers(m.input[alias])}}})
		return
	case what == "processdata/value" && r.Method == http.MethodPost:
		store = m.output
	default:
		fail(w, http.StatusMethodNotAllowed, 103, "Operation not supported")
		return
	}
	switch r.Method {
	case http.MethodGet:
		reply(w, map[string]any{"value": numbers(store[key])})
	case http.MethodPost:
		var body struct {
			Value  []int `json:"value"`
			IOLink *struct {
				Valid bool  `json:"valid"`
				Value []int `json:"value"`
			} `json:"iolink"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			fail(w, http.StatusBadRequest, 201, "JSON parsing failed")
			return
		}
		values := body.Value
		if match[3] == "" {
			if body.IOLink == nil {
				fail(w, http.StatusBadRequest, 202, "JSON data value invalid")
				return
			}
			values = body.IOLink.Value
		}
		b := make([]byte, len(values))
		for i, v := range values {
			if v < 0 || v > 255 {
				fail(w, http.StatusBadRequest, 204, "JSON data type invalid")
				return
			}
			b[i] = byte(v)
		}
		if old := store[key]; old != nil && len(old) != len(b) {
			fail(w, http.StatusBadRequest, 206, "JSON data value out of range")
			return
		}
		store[key] = b
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(w, http.StatusMethodNotAllowed, 103, "Operation not supported")
	}
}

// numbers makes a JSON array of numbers rather than base64 of bytes.
func numbers(b []byte) []int {
	n := make([]int, len(b))
	for i, c := range b {
		n[i] = int(c)
	}
	return n
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message})
}

// SetInput sets a device's input process data, adding the device.
func (m *Master) SetInput(alias string, b ...byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.input[alias] = slices.Clone(b)
}

// SetValid sets whether input process data is valid.
func (m *Master) SetValid(valid bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.valid = valid
}

// Output gives the output process data last written to a device.
func (m *Master) Output(alias string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.output[alias])
}

// SetParameter sets a parameter, by index or index/subindices/subindex.
func (m *Master) SetParameter(alias, parameter string, b ...byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.params[alias+"/"+parameter] = slices.Clone(b)
}

// Parameter gives a parameter.
func (m *Master) Parameter(alias, parameter string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.params[alias+"/"+parameter])
}
