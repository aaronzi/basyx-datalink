// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package members

import (
	"fmt"
	"testing"
)

func TestOwner(t *testing.T) {
	if o := Owner(nil, "urn:aimc:a"); o != "" {
		t.Errorf("no replica: %q", o)
	}
	if o := Owner(Single("a").Live(), "urn:aimc:a"); o != "a" {
		t.Errorf("one replica: %q", o)
	}
	three, two := []string{"a", "b", "c"}, []string{"a", "c"}
	count := map[string]int{}
	for i := range 3000 {
		key := fmt.Sprintf("urn:aimc:%d", i)
		o := Owner(three, key)
		count[o]++
		if again := Owner([]string{"c", "a", "b"}, key); again != o {
			t.Fatalf("%s: %s, and %s in another order", key, o, again)
		}
		// Only b's keys move when b leaves.
		if after := Owner(two, key); o != "b" && after != o {
			t.Fatalf("%s moved from %s to %s", key, o, after)
		}
	}
	for _, m := range three {
		if count[m] < 900 || count[m] > 1100 {
			t.Errorf("%s owns %d of 3000", m, count[m])
		}
	}
}
