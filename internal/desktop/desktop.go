// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package desktop opens links in the default browser of the person at this
// machine, when it has a screen.
package desktop

import (
	"context"
	"errors"
	"net/url"
	"os"
	"runtime"

	"github.com/afterfault/openbase/internal/safeexec"
)

// Present reports a desktop session: Windows and macOS always, Linux and the
// BSDs with an X11 or Wayland display.
func Present() bool {
	switch runtime.GOOS {
	case "windows", "darwin":
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// Open shows an http or https URL in the default browser. The URL is passed
// as one argument to a fixed system program, never through a shell.
func Open(ctx context.Context, u string) error {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return errors.New("only http and https links open in a browser")
	}
	if !Present() {
		return errors.New("no display")
	}
	name, args := "xdg-open", []string{p.String()}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", p.String()}
	}
	opener, err := safeexec.Fixed(name)
	if err != nil {
		return err
	}
	return opener.Command(ctx, args...).Start()
}
