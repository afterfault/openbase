// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
)

// noUsableSandbox is how a Chrome that has no sandbox to run in says so on
// stderr, just before it exits. Its sandbox needs a user namespace, and a
// Linux can keep an unprivileged program from creating one.
const noUsableSandbox = "No usable sandbox"

// apparmorName is what AppArmor calls the profile that lets one browser
// create user namespaces, and limits nothing else (it is unconfined);
// apparmorProfile is the file it is written to.
const apparmorName = "openbase-chrome"

var apparmorProfile = "/etc/apparmor.d/" + apparmorName

// sandboxHint says why a browser with all its libraries cannot start its
// sandbox, and how to allow it: for that browser alone, or for every
// program on the machine. OpenBase never runs the browser without its
// sandbox instead.
func sandboxHint(path string) string {
	return "this Linux does not let the browser create user namespaces, which its sandbox needs. " +
		"Ubuntu 23.10 and later have AppArmor keep a program without a profile from doing so: " +
		"allow them for this browser with an AppArmor profile: " + apparmorCommand(path) +
		"; or for the whole machine: sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0"
}

// apparmorCommand is one line, to copy and run as it is: it writes
// apparmorProfile for the browser at path and has AppArmor load it.
func apparmorCommand(path string) string {
	lines := []string{
		"abi <abi/4.0>,",
		"include <tunables/global>",
		"profile " + apparmorName + " " + apparmorAttachment(path) + " flags=(unconfined) {",
		"  userns,",
		"  include if exists <local/" + apparmorName + ">",
		"}",
	}
	args := make([]string, len(lines))
	for i, l := range lines {
		args[i] = shellQuote(l)
	}
	load := "cat > " + apparmorProfile + " && apparmor_parser -r " + apparmorProfile
	return "printf '%s\\n' " + strings.Join(args, " ") + " | sudo sh -c " + shellQuote(load)
}

// apparmorAttachment is path as a profile names the program it is for. A
// path with a space in it has to be in quotes, or AppArmor reads it as two
// words.
func apparmorAttachment(path string) string {
	if !strings.ContainsAny(path, " \t\"") {
		return path
	}
	return `"` + strings.ReplaceAll(path, `"`, `\"`) + `"`
}

// shellQuote is s as one word of a shell command, whatever is in it.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// apparmorUserNS is the kernel setting of the Linux distributions that have
// AppArmor keep programs without a profile from creating user namespaces:
// 1 there (Ubuntu 23.10 and later), 0 or absent everywhere else.
var apparmorUserNS = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"

// apparmorRestricts reports whether this machine is one of them.
func apparmorRestricts() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	b, err := os.ReadFile(apparmorUserNS)
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

// sandboxProbeWait bounds the one start by which openbase browser install
// tells whether the browser it installed can start its sandbox.
var sandboxProbeWait = 15 * time.Second

// lacksSandbox starts the browser once, headless and on a throwaway profile
// it deletes afterwards, and reports whether it exits because this Linux
// gives it no usable sandbox. It is false when the browser starts, and when
// nothing useful could come of asking: only a Linux with AppArmor's
// restriction on is asked, the one case with a fix of its own. It takes at
// most sandboxProbeWait, plus a moment for the browser's helpers to go.
func lacksSandbox(ctx context.Context, path string) bool {
	if !apparmorRestricts() {
		return false
	}
	dir, err := os.MkdirTemp("", "openbase-sandbox-")
	if err != nil {
		return false
	}
	defer func() { _ = os.RemoveAll(dir) }()
	prog, err := safeexec.Abs(path)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, sandboxProbeWait)
	defer cancel()
	// --dump-dom: a browser that starts prints the page and exits by itself.
	cmd := prog.Command(ctx)
	cmd.Args = append(cmd.Args, chromeFlags(dir, false, false)...)
	cmd.Args = append(cmd.Args, "--dump-dom", "about:blank")
	stderr := &startLog{out: io.Discard}
	cmd.Stderr, cmd.WaitDelay = stderr, 2*time.Second
	_ = cmd.Run()
	return strings.Contains(string(stderr.kept), noUsableSandbox)
}
