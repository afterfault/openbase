// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeexec"
)

// stealthFlags are the Chromium switches a stealth session adds
// (docs/stealth.md). The agent never passes --enable-automation (which sets
// navigator.webdriver and shows the automation infobar) to any session;
// AutomationControlled is the Blink feature behind navigator.webdriver for
// a browser under remote debugging. The window opens at the display's
// origin, as a maximized desktop window does. Chrome on Windows has the Web
// Share API (navigator.share); Chromium on Linux leaves it out unless asked.
var stealthFlags = []string{"--disable-blink-features=AutomationControlled", "--window-position=0,0", "--enable-blink-features=WebShare"}

// stealthFontConfig is the browser image's font configuration for stealth
// sessions (images/browser/stealth-fonts.conf): the system's, with the
// metric-compatible stand-ins for Calibri and Cambria added and the font
// names a Windows desktop does not have (Liberation, Noto CJK, Noto Color
// Emoji, ...) hidden from pages that ask for them by name. Characters still
// fall back to those fonts.
// stealthFontConfig is the stealth sessions' font configuration in the
// browser image (images/browser/stealth-fonts.conf).
var stealthFontConfig = "/etc/openbase/stealth-fonts.conf"

// stealthEnv is what a stealth session adds to Chromium's environment: the
// stealth font configuration, when the image has it.
func stealthEnv(b contract.SessionConfig) []string {
	if b.Stealth == nil {
		return nil
	}
	if _, err := os.Stat(stealthFontConfig); err != nil {
		return nil
	}
	return []string{"FONTCONFIG_FILE=" + stealthFontConfig}
}

var chromiumVersionLine = regexp.MustCompile(`\b(\d+)\.\d+\.\d+\.\d+\b`)

// stealthUserAgent is the user agent a stealth session's browser starts
// with (--user-agent): Chrome on Windows of the binary's major version, in
// the reduced form Chrome sends ("Chrome/156.0.0.0"). The brander overrides
// pages and dedicated workers, which inherit their page's; shared and
// service workers take the browser's own, so it is set at launch too.
func stealthUserAgent(ctx context.Context, binary string) (string, error) {
	// The image's Chromium, found as start finds it.
	path, err := exec.LookPath(binary)
	if err != nil {
		return "", err
	}
	prog, err := safeexec.Abs(path)
	if err != nil {
		return "", err
	}
	out, err := prog.Command(ctx, "--version").Output()
	if err != nil {
		return "", err
	}
	m := chromiumVersionLine.FindSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("unrecognized browser version %q", bytes.TrimSpace(out))
	}
	return reducedWindowsUserAgent(string(m[1])), nil
}

// reducedWindowsUserAgent is Chrome's reduced user agent on Windows for a
// major version.
func reducedWindowsUserAgent(major string) string {
	return "Mozilla/5.0 (" + windowsUserAgentPlatform + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + major + ".0.0.0 Safari/537.36"
}

// sourceURLKey starts the source URL comment CDP clients append to the
// scripts they run in pages: "//# sourceURL=__playwright_evaluation_script__"
// or "pptr:evaluate". A page that sees one in a stack trace (by throwing from
// a getter the client's script reads) knows an automation library is
// driving it.
var sourceURLKey = []byte("sourceURL=")

// scrubbedFields are the commands whose script a stealth session's CDP
// filter strips of a trailing source URL comment, by the parameter that
// holds the script.
var scrubbedFields = map[string]string{
	"Runtime.evaluate":                      "expression",
	"Runtime.callFunctionOn":                "functionDeclaration",
	"Runtime.compileScript":                 "expression",
	"Page.addScriptToEvaluateOnNewDocument": "source",
}

// trailingSourceURL is a source URL comment on the last line of a script:
// alone on its line, followed only by whitespace. Its URL holds no quote,
// backtick or asterisk, so a line inside a string, template literal or
// block comment that only looks like one is never matched.
var trailingSourceURL = regexp.MustCompile("(^|[\\n\\r\\x{2028}\\x{2029}])[ \\t]*//[#@][ \\t]*sourceURL=[^\\s\\x{2028}\\x{2029}\"'`*]*[\\s\\x{2028}\\x{2029}]*$")

// scrubSourceURL removes a trailing source URL comment
// (trailingSourceURL) from the script of a Runtime.evaluate,
// Runtime.callFunctionOn, Runtime.compileScript or
// Page.addScriptToEvaluateOnNewDocument command (msg, as JSON), so frames
// of a client's scripts read "<anonymous>" as a person's DevTools console
// input does. Only the script parameter changes; a command it cannot read
// is passed on as it is.
func scrubSourceURL(msg []byte) []byte {
	if !bytes.Contains(msg, sourceURLKey) {
		return msg
	}
	field := scrubbedFields[cdpMethod(msg)]
	if field == "" {
		return msg
	}
	var m, params map[string]json.RawMessage
	var script string
	if json.Unmarshal(msg, &m) != nil || json.Unmarshal(m["params"], &params) != nil || json.Unmarshal(params[field], &script) != nil {
		return msg
	}
	clean := trailingSourceURL.ReplaceAllString(script, "${1}")
	if clean == script {
		return msg
	}
	var err error
	if params[field], err = json.Marshal(clean); err != nil {
		return msg
	}
	if m["params"], err = json.Marshal(params); err != nil {
		return msg
	}
	out, err := json.Marshal(m)
	if err != nil {
		return msg
	}
	return out
}

// webmcpFlag turns on Chromium's WebMCP feature (document.modelContext and
// the WebMCP CDP domain) for every page, origin trial or not.
const webmcpFlag = "--enable-features=WebMCP"

// xvfbArgs is the virtual display's command line. An automation browser's
// display is its viewport; a stealth session's is a desktop-sized screen
// the whole window fits on, so screen, window and viewport agree.
// -noreset keeps the server, and the root window properties setWorkArea
// sets, when its last client disconnects: by default Xvfb resets then,
// and setWorkArea's own connection is the last client before Chromium's.
func xvfbArgs(b contract.SessionConfig) []string {
	s := xvfbScreen(b)
	return []string{":99", "-screen", "0", fmt.Sprintf("%dx%dx24", s.Width, s.Height), "-dpi", "96", "-nolisten", "tcp", "-noreset"}
}

// waitWorkArea sets the stealth display's work area (setWorkArea) once
// Xvfb accepts clients, before Chromium starts and reads it.
func waitWorkArea(ctx context.Context, b contract.SessionConfig) error {
	s := xvfbScreen(b)
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := setWorkArea(ctx, 99, s.Width, s.Height, contract.StealthTaskbar)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// xvfbScreen is the virtual display's size for b.
func xvfbScreen(b contract.SessionConfig) contract.Viewport {
	if b.Stealth == nil {
		return b.Viewport
	}
	if s := b.Stealth.Screen; s.Width >= b.Viewport.Width && s.Height >= b.Viewport.Height {
		return s
	}
	return contract.StealthScreen(b.Viewport)
}

// acceptLanguages is the profile's language list for b: its locale, and
// for a stealth session the locale followed by its base language, the list
// Chrome itself keeps for a person who picked one language ("de-DE,de"),
// so Accept-Language and navigator.languages read like a real install.
func acceptLanguages(b contract.SessionConfig) string {
	l := b.Locale
	if b.Stealth == nil || l == "" {
		return l
	}
	if base, _, ok := strings.Cut(l, "-"); ok && base != "" {
		return l + "," + base
	}
	return l
}
