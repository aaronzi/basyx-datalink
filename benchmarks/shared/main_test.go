// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestObserveRepository(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, err := io.ReadAll(req.Body)
		if err != nil || len(data) == 0 {
			t.Error("request body missing")
		}
		if req.Method == "PUT" {
			w.WriteHeader(409)
			return
		}
		w.WriteHeader(204)
	}))
	defer backend.Close()
	dst, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	var r recorder
	proxy := r.proxy(dst)
	const path = "/submodels/eA/submodel-elements/Value"
	proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PATCH", path+"/$value", strings.NewReader(`"42|123|x"`)))
	proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PUT", path, strings.NewReader(`{"value":"43"}`)))
	w := httptest.NewRecorder()
	r.collect(w, nil)
	var got []write
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Status != 204 || got[0].Value != "42|123|x" || got[0].Path != path+"/$value" || got[0].At <= 0 || got[1].Status != 409 || got[1].Value != "43" || len(r.writes) != 0 {
		t.Fatalf("unexpected observations %+v", got)
	}
}
