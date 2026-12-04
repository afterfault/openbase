// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build unix

package local

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// longDir is a directory path of 150 bytes or more under base.
func longDir(base, name string) string {
	return filepath.Join(base, strings.Repeat("a-long-directory-name/", 7), name)
}

// shortRoot points the per-user socket directories at a fresh directory,
// and unsets XDG_RUNTIME_DIR.
func shortRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "obs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	old := tmpRoot
	tmpRoot = root
	t.Cleanup(func() { tmpRoot = old })
	t.Setenv("XDG_RUNTIME_DIR", "")
	return root
}

// Two long directories get two short sockets in a directory only this user
// can open; a path that cleans to the same directory gets the same one.
func TestSocketPathLongDirs(t *testing.T) {
	root := shortRoot(t)
	a, b := longDir("/home/someone", "a"), longDir("/home/someone", "b")
	if len(a) < 150 {
		t.Fatalf("test dir is %d bytes", len(a))
	}
	sa, sb := mustSocket(t, a), mustSocket(t, b)
	if sa == sb {
		t.Fatalf("two directories share the socket %s", sa)
	}
	userDir := filepath.Join(root, fmt.Sprintf("openbase-%d", os.Getuid()))
	for _, s := range []string{sa, sb} {
		if filepath.Dir(s) != userDir || len(s) > maxSocketPath {
			t.Fatalf("socket %s (%d bytes), want one in %s", s, len(s), userDir)
		}
	}
	fi, err := os.Lstat(userDir)
	if err != nil || fi.Mode().Perm() != 0o700 || !fi.IsDir() {
		t.Fatalf("socket directory: %v %v", fi, err)
	}
	if again := mustSocket(t, a+"/./x/.."); again != sa {
		t.Fatalf("the same directory written differently: %s, want %s", again, sa)
	}
	// A directory left with loose permissions is closed again.
	if err := os.Chmod(userDir, 0o755); err != nil { //nolint:gosec // the test opens it on purpose
		t.Fatal(err)
	}
	mustSocket(t, a)
	if fi, _ := os.Lstat(userDir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("socket directory left %v", fi.Mode().Perm())
	}
}

// On Linux a private XDG_RUNTIME_DIR comes first; a symbolic link or a
// directory others can open is passed over.
func TestSocketPathXDG(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("XDG_RUNTIME_DIR is used on Linux")
	}
	root := shortRoot(t)
	xdg := filepath.Join(root, "run")
	if err := os.Mkdir(xdg, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := longDir("/home/someone", "x")
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	paths, err := socketPaths(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || filepath.Dir(paths[0]) != xdg || !strings.HasPrefix(filepath.Base(paths[0]), "openbase-") {
		t.Fatalf("paths %v, want one in %s first", paths, xdg)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(xdg, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", link)
	if s := mustSocket(t, dir); filepath.Dir(s) == xdg || filepath.Dir(s) == link {
		t.Fatalf("used the symbolic link: %s", s)
	}
	open := filepath.Join(root, "open")
	if err := os.Mkdir(open, 0o755); err != nil { //nolint:gosec // the test opens it on purpose
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", open)
	if s := mustSocket(t, dir); filepath.Dir(s) == open {
		t.Fatalf("used a directory others can open: %s", s)
	}
}

// A per-user socket directory another user owns, or a symbolic link in its
// place, is refused, and the error says what to set.
func TestSocketPathRefusals(t *testing.T) {
	dir := longDir("/home/someone", "r")
	t.Run("another user owns it", func(t *testing.T) {
		shortRoot(t)
		other := os.Getuid() + 1
		old := currentUID
		currentUID = func() int { return other }
		t.Cleanup(func() { currentUID = old })
		// The directory for "this" user exists, made by someone else.
		if err := os.Mkdir(filepath.Join(tmpRoot, fmt.Sprintf("openbase-%d", other)), 0o700); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, dir, "another user owns it")
	})
	t.Run("symbolic link", func(t *testing.T) {
		root := shortRoot(t)
		target := filepath.Join(root, "elsewhere")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, fmt.Sprintf("openbase-%d", os.Getuid()))); err != nil {
			t.Fatal(err)
		}
		wantRefused(t, dir, "symbolic link")
	})
}

func wantRefused(t *testing.T, dir, why string) {
	t.Helper()
	_, err := SocketPath(dir)
	if err == nil {
		t.Fatal("got a socket path, want a refusal")
	}
	for _, says := range []string{why, "longer than the", "OPENBASE_LOCAL_DIR"} {
		if !strings.Contains(err.Error(), says) {
			t.Fatalf("error %q does not say %q", err, says)
		}
	}
	// Dial and the daemon refuse the same way, rather than failing with
	// "invalid argument".
	if _, err := Dial(t.Context(), ClientOptions{Dir: dir, NoSpawn: true}); err == nil || !strings.Contains(err.Error(), "OPENBASE_LOCAL_DIR") {
		t.Fatalf("dial: %v", err)
	}
}
