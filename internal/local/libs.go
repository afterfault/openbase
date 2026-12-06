// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
)

// missingLibs lists the shared libraries the browser at path needs and this
// machine lacks. A Chrome for Testing download brings none of the system
// libraries it links against, so on a fresh Linux server it exits at once
// (status 127). Linux only; nil when nothing is missing or ldd cannot tell.
func missingLibs(ctx context.Context, path string) []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	ldd, err := safeexec.Fixed("ldd")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, _ := ldd.Command(ctx, path).Output() // it lists what it found even when it fails
	return parseMissing(string(out))
}

// parseMissing reads ldd's "libfoo.so.1 => not found" lines.
func parseMissing(out string) []string {
	var libs []string
	for line := range strings.Lines(out) {
		name, rest, ok := strings.Cut(strings.TrimSpace(line), " => ")
		if ok && strings.TrimSpace(rest) == "not found" && name != "" {
			libs = append(libs, name)
		}
	}
	return libs
}

// libsHint names the missing libraries and how to install them. Chrome for
// Testing lists its Debian dependencies in deb.deps; apt-get satisfy reads
// that list as it is, so renamed packages (libasound2 is libasound2t64 on
// Ubuntu 24.04) still resolve.
func libsHint(path string, libs []string) string {
	s := fmt.Sprintf("it needs system libraries this machine lacks (%s)", strings.Join(libs, ", "))
	deps := filepath.Join(filepath.Dir(path), "deb.deps")
	if _, err := os.Stat(deps); err == nil && !strings.ContainsRune(deps, '\'') {
		return s + fmt.Sprintf(". On Debian or Ubuntu, install them with: sudo apt-get satisfy -y \"$(paste -sd, '%s')\"", deps)
	}
	return s + "; install them with your package manager, or install Google Chrome, whose package brings them"
}

// warnLibs tells the person who just installed a browser that it cannot
// start yet, and how to fix that: libraries this machine lacks, or a sandbox
// this Linux does not let it start.
func warnLibs(ctx context.Context, out io.Writer, path string) {
	if libs := missingLibs(ctx, path); len(libs) > 0 {
		_, _ = fmt.Fprintf(out, "This browser cannot start yet: %s\n", libsHint(path, libs))
		return
	}
	if lacksSandbox(ctx, path) {
		_, _ = fmt.Fprintf(out, "This browser cannot start yet: %s\n", sandboxHint(path))
	}
}

// startFailure explains a browser that exited as it started, from what it
// wrote to stderr first.
func startFailure(ctx context.Context, path, stderr string, err error) error {
	return explainStart(path, stderr, missingLibs(context.WithoutCancel(ctx), path), err)
}

// explainStart is startFailure with what ldd found known: missing libraries
// come first (a browser that lacks them never gets as far as its sandbox),
// then the sandbox it says it cannot start, and otherwise what holds for
// any browser that exits at once.
func explainStart(path, stderr string, libs []string, err error) error {
	if len(libs) > 0 {
		return fmt.Errorf("%s cannot start (%w): %s", path, err, libsHint(path, libs))
	}
	if strings.Contains(stderr, noUsableSandbox) {
		return fmt.Errorf("%s cannot start its sandbox (%w): %s", path, err, sandboxHint(path))
	}
	return fmt.Errorf("%s exited as it started (%w); a profile in use by another browser, or missing system libraries, can cause this: see the daemon log", path, err)
}
