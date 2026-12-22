// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"fmt"
	"os"
	"syscall"
)

const limitsMemory = true

// limitMemory bounds the memory this process can map for data in addition to
// what it has mapped: Go maps some 80 MiB at its start and uses a third.
func limitMemory(bytes uint64) error {
	// If the container runs out of memory, the kernel is to end this process
	// rather than DataLink. Best effort: not every sandbox allows it.
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return err
	}
	var size, resident, shared, text, lib, data uint64 // in pages
	if _, err := fmt.Sscan(string(b), &size, &resident, &shared, &text, &lib, &data); err != nil {
		return fmt.Errorf("/proc/self/statm: %w", err)
	}
	bytes += data * uint64(os.Getpagesize())
	return syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: bytes, Max: bytes})
}
