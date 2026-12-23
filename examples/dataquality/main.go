// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Command dataquality reads a DataQuality entry and an operational Property.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/eclipse-aascw/aas-client3.2-golang/submodelrepository"
	dq "github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
)

func main() {
	base := flag.String("repository", "", "Submodel Repository base URL")
	id := flag.String("companion", "https://example.org/quality", "companion submodel ID")
	entry := flag.String("entry", "Meter", "entry idShort")
	sm := flag.String("target", "https://example.org/data", "expected target submodel ID")
	path := flag.String("path", "Reading", "expected Property path")
	bound := flag.Duration("uncertainty", -1, "combined clock uncertainty, e.g. 10ms (default unknown)")
	flag.Parse()
	if *base == "" {
		flag.Usage()
		os.Exit(2)
	}
	result := read(*base, *id, *entry, dq.Address{Submodel: *sm, Path: *path}, *bound)
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, "cannot encode result")
		os.Exit(1)
	}
}

func read(base, id, name string, addr dq.Address, bound time.Duration) dq.Result {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	server := client.Server{HTTPClient: dq.Client(http.DefaultClient), BaseURL: base}
	unknown := dq.Result{State: "unknown", ScalarIdentity: "unknown"}
	sm, err := submodelrepository.GetSubmodelByID(ctx, server, id, nil)
	if err != nil {
		return unknown
	}
	entries, ok := dq.Entries(sm, id)
	e, found := entries[name]
	if !ok || !found {
		return unknown
	}
	target, err := submodelrepository.GetSubmodelByID(ctx, server, addr.Submodel, nil)
	if err != nil {
		return unknown
	}
	return dq.Read(e, target, addr, time.Now().UTC(), bound)
}
