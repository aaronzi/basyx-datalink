// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dataquality

import "net/http"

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
	res, err := l.RoundTripper.RoundTrip(req)
	if err == nil && res.Body != nil {
		res.Body = http.MaxBytesReader(nil, res.Body, 4<<20)
	}
	return res, err
}
