// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
// SPDX-License-Identifier: MIT

// The fixture fronts the real BaSyx Go repository. All paths, including
// the direct PATCH control, cross the same observer on the Docker network.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

type write struct {
	At     int64
	Path   string
	Value  string
	Status int
}

type recorder struct {
	sync.Mutex
	writes []write
}

func (r *recorder) proxy(dst *url.URL) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(dst)
	proxy.Transport = &http.Transport{MaxIdleConnsPerHost: 256, ResponseHeaderTimeout: 15 * time.Second}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if (req.Method != "PATCH" && req.Method != "PUT") || !strings.Contains(req.URL.Path, "/submodel-elements/") {
			proxy.ServeHTTP(w, req)
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<20))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(b))
		var value any
		if err := json.Unmarshal(b, &value); err != nil {
			value = nil
		}
		if element, ok := value.(map[string]any); ok {
			value = element["value"]
		}
		reading := fmt.Sprint(value)
		response := &statusWriter{ResponseWriter: w}
		proxy.ServeHTTP(response, req)
		// Collection and timestamp assignment must agree on batch membership.
		r.Lock()
		r.writes = append(r.writes, write{time.Now().UnixNano(), req.URL.Path, reading, response.status})
		r.Unlock()
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (r *recorder) collect(w http.ResponseWriter, _ *http.Request) {
	r.Lock()
	batch := r.writes
	r.writes = nil
	r.Unlock()
	_ = json.NewEncoder(w).Encode(batch)
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	repo, _ := url.Parse("http://repository:8081")
	r := new(recorder)
	http.HandleFunc("POST /collect", r.collect)
	devices()
	http.Handle("/", r.proxy(repo))
	check(http.ListenAndServe(":8081", nil))
}
