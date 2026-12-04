// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestParseMissing(t *testing.T) {
	out := "\tlinux-vdso.so.1 (0x00007ffd)\n" +
		"\tlibatk-1.0.so.0 => not found\n" +
		"\tlibdl.so.2 => /lib/x86_64-linux-gnu/libdl.so.2 (0x0000)\n" +
		"\tlibasound.so.2 => not found\n"
	got := parseMissing(out)
	if want := []string{"libatk-1.0.so.0", "libasound.so.2"}; !slices.Equal(got, want) {
		t.Fatalf("parseMissing = %q, want %q", got, want)
	}
	if got := parseMissing("\tlibc.so.6 => /lib/libc.so.6 (0x1)\n"); got != nil {
		t.Fatalf("nothing missing: got %q", got)
	}
}

func TestLibsHint(t *testing.T) {
	dir := t.TempDir()
	chrome := filepath.Join(dir, "chrome")
	plain := libsHint(chrome, []string{"libatk-1.0.so.0"})
	if !strings.Contains(plain, "libatk-1.0.so.0") || !strings.Contains(plain, "package manager") {
		t.Fatalf("hint without deb.deps: %q", plain)
	}
	if err := os.WriteFile(filepath.Join(dir, "deb.deps"), []byte("libasound2 (>= 1.0.17)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deb := libsHint(chrome, []string{"libasound.so.2"})
	want := "sudo apt-get satisfy -y \"$(paste -sd, '" + filepath.Join(dir, "deb.deps") + "')\""
	if !strings.Contains(deb, want) {
		t.Fatalf("hint with deb.deps: %q, want it to contain %q", deb, want)
	}
}

func TestMissingLibsOfAWorkingProgram(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ldd is Linux only")
	}
	if got := missingLibs(context.Background(), "/bin/sh"); len(got) != 0 {
		t.Fatalf("/bin/sh lacks %q", got)
	}
	err := startFailure(context.Background(), "/bin/sh", errors.New("exit status 1"))
	if !strings.Contains(err.Error(), "exited as it started") {
		t.Fatalf("startFailure for a program with its libraries: %v", err)
	}
}
