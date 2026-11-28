// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"os"
	"testing"
	"time"
)

// Chromium is started by bare name ("chromium") from the image's PATH; the
// safeexec migration once refused that and every session failed to start.
func TestStartFindsBareNameOnPath(t *testing.T) {
	p, err := start(os.Environ(), t.TempDir(), "true")
	if err != nil {
		t.Fatalf("start by bare name: %v", err)
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("true did not exit")
	}
}

func TestStartRefusesMissingBinary(t *testing.T) {
	if _, err := start(os.Environ(), t.TempDir(), "openbase-no-such-binary"); err == nil {
		t.Fatal("start ran a binary that is not on PATH")
	}
}
