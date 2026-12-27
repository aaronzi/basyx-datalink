// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build !unix

package luasandbox

import "time"

func processCPU() time.Duration { return -1 }
