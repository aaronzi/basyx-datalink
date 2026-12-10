// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package pm

import (
	"strings"
	"testing"
)

func TestBudget(t *testing.T) {
	p, err := Compile("a*a*a*b")
	if err != nil {
		t.Fatal(err)
	}
	src := []byte(strings.Repeat("a", 5000))
	if _, err := p.Find(src, 0, 1, &Budget{Steps: 1000}); err == nil || !strings.Contains(err.Error(), "too many steps") {
		t.Fatalf("got %v", err)
	}
	done := make(chan struct{})
	close(done) // the caller's time limit has passed
	if _, err := p.Find(src, 0, 1, &Budget{Steps: 1 << 60, Done: done}); err == nil || !strings.Contains(err.Error(), "time limit") {
		t.Fatalf("got %v", err)
	}
}
