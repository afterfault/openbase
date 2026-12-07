// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package cookies

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// A browser that runs holds its cookie database open with no sharing, as
// Chrome, Edge and Brave do on Windows: reading the site list then fails
// with ErrLocked, which setup and cookie import turn into "quit the
// browser", and nothing is read.
func TestCensusReportsALockedCookieFile(t *testing.T) {
	profile := t.TempDir()
	db := filepath.Join(profile, "Network", "Cookies")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, []byte("SQLite format 3\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(db)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Census(t.Context(), profile, nil); !errors.Is(err, ErrLocked) {
		_ = windows.CloseHandle(h)
		t.Fatalf("a locked cookie file: %v, want ErrLocked", err)
	}
	if err := windows.CloseHandle(h); err != nil {
		t.Fatal(err)
	}
	// Once the browser quits, the same file is read (it is no cookie
	// database, so the read fails another way).
	if _, err := Census(t.Context(), profile, nil); errors.Is(err, ErrLocked) {
		t.Fatalf("an unlocked cookie file still reads as locked: %v", err)
	}
}
