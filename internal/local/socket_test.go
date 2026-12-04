// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"os"
	"path/filepath"
	"testing"
)

func mustSocket(t *testing.T, dir string) string {
	t.Helper()
	p, err := SocketPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A directory short enough keeps its socket in it, as always.
func TestSocketPathShortDir(t *testing.T) {
	dir, err := os.MkdirTemp("", "obl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if got, want := mustSocket(t, dir), filepath.Join(dir, "openbase.sock"); got != want {
		t.Fatalf("socket %s, want %s", got, want)
	}
}
