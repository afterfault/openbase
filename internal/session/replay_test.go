// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"strings"
	"testing"
)

func TestConcatListHoldsFramesUntilTheNext(t *testing.T) {
	got := concatList([]float64{1000, 1250, 2250})
	want := "ffconcat version 1.0\nfile f000000.jpg\nduration 0.250\nfile f000001.jpg\nduration 1.000\nfile f000002.jpg\nduration 1.000\nfile f000002.jpg\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if !strings.HasSuffix(concatList([]float64{5}), "duration 1.000\nfile f000000.jpg\n") {
		t.Fatal("a single frame is not held")
	}
}

func TestSegmentLineAcceptsOnlyOwnSegments(t *testing.T) {
	for line, ok := range map[string]bool{"seg0000.ts": true, "seg0123.ts": true, "../seg0000.ts": false, "seg0000.ts.bak": false, "/etc/passwd": false} {
		if segmentLine.MatchString(line) != ok {
			t.Errorf("%q: got %v", line, !ok)
		}
	}
}
