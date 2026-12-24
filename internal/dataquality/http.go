// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dataquality

import (
	"errors"
	"net/http"
)

// Client confines the standard AAS calls to the configured endpoint and
// bounds each decoded response before the SDK reads the entire model.
func Client(base *http.Client) *http.Client {
	c := *base
	if c.Transport == nil {
		c.Transport = http.DefaultTransport
	}
	c.Transport = limited{c.Transport}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

type limited struct{ http.RoundTripper }

func (l limited) RoundTrip(req *http.Request) (*http.Response, error) {
	// Only update a provisioned Snapshot. A create response indicates a
	// repository that did not enforce the existence precondition.
	if req.Method == http.MethodPut {
		req = req.Clone(req.Context())
		req.Header.Set("If-Match", "*")
	}
	res, err := l.RoundTripper.RoundTrip(req)
	if err == nil && req.Method == http.MethodPut && res.StatusCode != http.StatusNoContent {
		if res.Body != nil {
			_ = res.Body.Close()
		}
		return nil, errors.New("snapshot replacement failed")
	}
	if err == nil && res.Body != nil {
		res.Body = http.MaxBytesReader(nil, res.Body, maxModelBytes)
	}
	return res, err
}
