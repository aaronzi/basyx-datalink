// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import "testing"

func TestOffsetsSkipped(t *testing.T) {
	o := offsets{}
	for i, c := range []struct {
		partition int32
		offset    int64
		skipped   bool
	}{
		{0, 40, false}, // the first record of a partition
		{0, 41, false},
		{1, 7, false},
		{0, 45, true}, // 42 to 44 were deleted
		{0, 46, false},
		{1, 8, false},
		{0, 46, false}, // a record read twice
	} {
		if _, got := o.skipped(c.partition, c.offset); got != c.skipped {
			t.Errorf("record %d: skipped %v", i, got)
		}
	}
	if from, _ := (offsets{2: 10}).skipped(2, 12); from != 10 {
		t.Errorf("skipped from %d", from)
	}
}
