// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build !linux

package luasandbox

// limitsMemory: other systems have no limit that covers what Go maps.
const limitsMemory = false

func limitMemory(uint64) error { return nil }
