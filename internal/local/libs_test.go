// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bytes"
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
	err := startFailure(context.Background(), "/bin/sh", "", errors.New("exit status 1"))
	if !strings.Contains(err.Error(), "exited as it started") {
		t.Fatalf("startFailure for a program with its libraries: %v", err)
	}
	if err := startFailure(context.Background(), "/bin/sh", fatalNoSandbox, errors.New("signal: aborted (core dumped)")); !strings.Contains(err.Error(), "cannot start its sandbox") {
		t.Fatalf("startFailure for a program that says it has no usable sandbox: %v", err)
	}
}

// fatalNoSandbox is what Chrome writes to stderr, and exits on, when this
// Linux gives it no usable sandbox.
const fatalNoSandbox = "[1:1:0612/120000.000000:FATAL:content/browser/zygote_host/zygote_host_impl_linux.cc:144] No usable sandbox! If you are running on Ubuntu 23.10+ or another Linux distro that has disabled unprivileged user namespaces with AppArmor, see https://chromium.googlesource.com/chromium/src/+/main/docs/linux/suid_sandbox_development.md for a possible solution."

// A browser that exits as it starts is explained by what it wrote to stderr
// first: the sandbox it says it cannot start, else the libraries it lacks,
// else as before.
func TestExplainStart(t *testing.T) {
	path := "/home/me/.openbase/browsers/131.0.6778.264/chrome-linux64/chrome"
	exit := errors.New("signal: aborted (core dumped)")
	trace := "\nCaught signal 6 (Aborted)\n#0 0x7f2c4c1b3d67 base::debug::CollectStackTrace()\n"
	libs := []string{"libatk-1.0.so.0"}
	unknown := path + " exited as it started (signal: aborted (core dumped)); a profile in use by another browser, or missing system libraries, can cause this: see the daemon log"

	for _, c := range []struct {
		name   string
		stderr string
		libs   []string
		want   string // the whole message
	}{
		{"sandbox", fatalNoSandbox + trace, nil, path + " cannot start its sandbox (signal: aborted (core dumped)): " + sandboxHint(path)},
		{"sandbox after other output", "[0612/120000.000000:ERROR:dbus/bus.cc(352)] Failed to connect to the bus\n" + fatalNoSandbox, nil,
			path + " cannot start its sandbox (signal: aborted (core dumped)): " + sandboxHint(path)},
		{"missing libraries", "/bin/sh: error while loading shared libraries: libatk-1.0.so.0: cannot open shared object file", libs,
			path + " cannot start (signal: aborted (core dumped)): " + libsHint(path, libs)},
		{"missing libraries come first", fatalNoSandbox, libs, path + " cannot start (signal: aborted (core dumped)): " + libsHint(path, libs)},
		{"unknown", "[0612/120000.000000:ERROR:device_event_log_impl.cc(201)] Overflow: rc=1\n", nil, unknown},
		{"nothing on stderr", "", nil, unknown},
	} {
		got := explainStart(path, c.stderr, c.libs, exit).Error()
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		if strings.Contains(got, "\n") || strings.Contains(got, "--no-sandbox") {
			t.Errorf("%s: the message has a newline or offers to run without the sandbox: %q", c.name, got)
		}
	}
}

// warnLibs, which openbase browser install runs on the browser it
// installed, prints the same guidance when the browser cannot start its
// sandbox, and nothing when it starts.
func TestWarnLibsSaysTheSandboxHint(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("AppArmor is Linux only")
	}
	restrictUserNS(t)
	path := stubBrowser(t, "echo "+shellQuote(fatalNoSandbox)+" >&2; kill -ABRT $$")

	var out bytes.Buffer
	warnLibs(context.Background(), &out, path)
	if want := "This browser cannot start yet: " + sandboxHint(path) + "\n"; out.String() != want {
		t.Fatalf("warnLibs printed %q, want %q", out.String(), want)
	}

	path = stubBrowser(t, "echo '<html><head></head><body></body></html>'")
	out.Reset()
	warnLibs(context.Background(), &out, path)
	if out.Len() != 0 {
		t.Fatalf("warnLibs printed %q for a browser that starts", out.String())
	}
}
