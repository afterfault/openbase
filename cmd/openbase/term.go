// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/term"
)

const termUsage = `usage: openbase term [flags] [url]

Shows an OpenBase browser session in this terminal and forwards mouse and
keyboard input to it. Without --session it creates a session and releases it
on exit. Needs OPENBASE_API_KEY (or BROWSERBASE_API_KEY) and OPENBASE_BASE_URL
(or OPENBASE_URL, or BROWSERBASE_BASE_URL; default http://localhost:8080).

Keys: Ctrl+] then l (URL bar), b/f (back/forward), r (reload), t (tabs),
n/p (next/previous tab), 1-9 (tab), c (take or give control), q (quit).
While the session starts, Ctrl+C also quits.

flags:
`

// termCommand runs openbase term.
func termCommand(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("term", flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() {
		_, _ = io.WriteString(out, termUsage)
		f.PrintDefaults()
	}
	session := f.String("session", "", "attach to this running session instead of creating one")
	renderer := f.String("renderer", term.RendererAuto, "graphics protocol: "+strings.Join(term.Renderers, ", "))
	readonly := f.Bool("readonly", false, "watch only; Ctrl+] c takes control")
	keep := f.Bool("keep", false, "leave a created session running on exit")
	fps := f.Int("fps", 30, "maximum frames per second (1-60)")
	timeout := f.Int("timeout", 3600, "timeout of a created session in seconds (60-21600)")
	viewport := f.String("viewport", "", "viewport of a created session as WIDTHxHEIGHT (default: fits the terminal)")
	cell := f.String("cell-size", "", "cell size in pixels as WIDTHxHEIGHT when the terminal does not report it")
	var obs observeFlags
	obs.register(f)
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() > 1 {
		return errors.New("openbase term takes at most one URL")
	}
	if !slices.Contains(term.Renderers, *renderer) {
		return fmt.Errorf("--renderer must be one of %s", strings.Join(term.Renderers, ", "))
	}
	if *fps < 1 || *fps > 60 {
		return errors.New("--fps must be between 1 and 60")
	}
	if *timeout < 60 || *timeout > 21600 {
		return errors.New("--timeout must be between 60 and 21600 seconds")
	}
	o := term.Options{Session: *session, Renderer: *renderer, ReadOnly: *readonly, Keep: *keep, FPS: *fps, Timeout: *timeout, URL: f.Arg(0), Env: config.TerminalHint, Status: os.Stderr}
	var err error
	if o.BrowserSettings, err = obs.settings(); err != nil {
		return err
	}
	if *session != "" && len(o.BrowserSettings) > 0 {
		return errors.New("--resource-map, --wire-timing, --stats and --safe-actions apply to a created session, not --session")
	}
	if *viewport != "" {
		if o.Width, o.Height, err = size(*viewport); err != nil || o.Width < 100 || o.Height < 100 || o.Width > 7680 || o.Height > 4320 {
			return errors.New("--viewport must be WIDTHxHEIGHT between 100x100 and 7680x4320")
		}
	}
	if *cell != "" {
		if o.CellW, o.CellH, err = size(*cell); err != nil || o.CellW < 1 || o.CellH < 1 || o.CellW > 200 || o.CellH > 400 {
			return errors.New("--cell-size must be WIDTHxHEIGHT in pixels")
		}
	}
	settings, err := config.TermSettings()
	if err != nil {
		return err
	}
	o.API = &term.API{Base: settings.BaseURL, Key: settings.APIKey}
	tty, err := term.Open()
	if err != nil {
		return err
	}
	return term.Run(ctx, tty, o)
}

func size(s string) (int, int, error) {
	w, h, ok := strings.Cut(strings.ToLower(s), "x")
	if !ok {
		return 0, 0, errors.New("want WIDTHxHEIGHT")
	}
	x, err := strconv.Atoi(w)
	if err != nil {
		return 0, 0, err
	}
	y, err := strconv.Atoi(h)
	return x, y, err
}
