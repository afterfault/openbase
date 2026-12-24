// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package desktop

import (
	"runtime"
	"testing"
)

func TestOpenRefusesWhatIsNotAWebLink(t *testing.T) {
	for _, u := range []string{"file:///etc/passwd", "javascript:alert(1)", "chrome://settings", "-a", "--help", "", "http://", "ms-settings:", "\\\\host\\share"} {
		if err := Open(t.Context(), u); err == nil {
			t.Errorf("Open(%q) opened it", u)
		}
	}
}

func TestPresentWithoutDisplay(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		t.Skip("decided by the OS")
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if Present() {
		t.Fatal("a machine without DISPLAY or WAYLAND_DISPLAY has no screen")
	}
	if err := Open(t.Context(), "https://example.com/"); err == nil {
		t.Fatal("opened a link with no screen")
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if !Present() {
		t.Fatal("WAYLAND_DISPLAY means a screen")
	}
}
