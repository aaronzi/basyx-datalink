// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"os"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
)

// TestMain lets the test binary be a Lua worker, as DataLink itself is.
func TestMain(m *testing.M) {
	luasandbox.ServeWorker()
	os.Exit(m.Run())
}
