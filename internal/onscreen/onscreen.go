// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package onscreen shows a person a browser window from local mode: a
// handoff, where the person takes over an agent's session (to sign in or
// pass a check) and hands it back, and the consent page cookie import asks
// them on. The window belongs to the profile's on-screen browser, a headed
// browser the local daemon runs beside the headless one; each window is a
// browser context of its own, so nothing in it reaches other sessions.
package onscreen

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/local"
)

// Window is a window on the person's screen in a browser context of its own.
type Window struct {
	c       *local.Client
	profile string
	b       *browser.Browser
	tab     string
}

// Open leases the profile's on-screen browser from the daemon c talks to
// and opens a window in a new browser context.
func Open(ctx context.Context, c *local.Client, profile, browserPath string, logger *slog.Logger) (*Window, error) {
	return open(ctx, c, profile, browserPath, logger, false)
}

// OpenConsent opens the window for a consent page: only when no other
// on-screen window is open, and while it is, no other opens or comes to the
// front.
func OpenConsent(ctx context.Context, c *local.Client, profile, browserPath string, logger *slog.Logger) (*Window, error) {
	return open(ctx, c, profile, browserPath, logger, true)
}

func open(ctx context.Context, c *local.Client, profile, browserPath string, logger *slog.Logger, consent bool) (*Window, error) {
	if profile == "" {
		profile = local.DefaultProfile
	}
	lease := c.LeaseWindow
	if consent {
		lease = c.LeaseConsentWindow
	}
	rep, err := lease(ctx, profile, browserPath)
	if err != nil {
		return nil, fmt.Errorf("open a window on the screen: %w", err)
	}
	b, err := browser.ConnectContext(ctx, "onscreen", rep.Endpoint, logger)
	if err != nil {
		_ = c.ReleaseWindow(context.WithoutCancel(ctx), profile)
		return nil, fmt.Errorf("open a window on the screen: %w", err)
	}
	_, tab := b.Tabs()
	return &Window{c: c, profile: profile, b: b, tab: tab}, nil
}

// Close closes the window (its browser context goes with it) and ends the
// lease; the on-screen browser quits a little after its last window.
func (w *Window) Close(ctx context.Context) {
	w.b.Close()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = w.c.ReleaseWindow(rctx, w.profile)
}

// Browser is the window's connection, for tests.
func (w *Window) Browser() *browser.Browser { return w.b }

// HandoffOptions configure a handoff.
type HandoffOptions struct {
	// URL is the page the window opens on.
	URL string
	// State is the session's cookies and storage, copied into the window.
	State browser.State
	// Timeout ends the handoff when the person has not handed back.
	Timeout time.Duration
	// Handback ends it from the agent's side (openbase b handback).
	Handback <-chan struct{}
	// TestClick "done" clicks the window's Done button once it shows.
	TestClick string
}

// HandoffResult is how a handoff ended and what the window held then.
type HandoffResult struct {
	// How is "done" (the person clicked Done), "handback" (the agent
	// ended it), "closed" (the person closed the window's tabs) or
	// "timeout".
	How    string
	URL    string
	State  browser.State
	Waited time.Duration
}

// handoffWorld is the isolated world the Done control runs in: the page's
// own scripts cannot see it or call its function.
const handoffWorld = "openbase-handoff"

// doneJS draws the Done control: a fixed button in the top right corner of
// each page, in a closed shadow root so the page's styles do not reach it.
// Only a trusted click (a person's, or one sent through the input
// pipeline) counts.
const doneJS = `(() => {
  if (window.top !== window) return;
  const draw = () => {
    if (document.querySelector("openbase-handoff")) return;
    const host = document.createElement("openbase-handoff");
    host.style.cssText = "all: initial; position: fixed; top: 12px; right: 12px; z-index: 2147483647;";
    const root = host.attachShadow({mode: "closed"});
    root.innerHTML = '<style>button{all:initial;box-sizing:border-box;display:block;width:180px;height:36px;border-radius:6px;background:#1f4fd1;color:#fff;font:600 14px/36px system-ui,-apple-system,"Segoe UI",sans-serif;text-align:center;cursor:pointer}button:hover{background:#1a43b3}</style><button type="button" title="OpenBase: give this window back to the agent">Done, hand back</button>';
    root.querySelector("button").addEventListener("click", e => { if (e.isTrusted) __openbaseHandoff("done"); });
    (document.body || document.documentElement).appendChild(host);
  };
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", draw); else draw();
})()`

// Handoff copies o.State into the window, opens o.URL with a Done control
// on every page, brings the window to the front, and waits for the person
// to click Done, close the window's tabs, for o.Handback, or o.Timeout. It
// returns the window's cookies, storage and page then, for the session to
// take back.
func (w *Window) Handoff(ctx context.Context, o HandoffOptions) (HandoffResult, error) {
	start := time.Now()
	res := HandoffResult{}
	if err := w.b.SetStateCookies(ctx, o.State.Cookies, false); err != nil {
		return res, err
	}
	if err := w.b.RestoreLocalStorage(ctx, w.tab, o.State.Origins); err != nil {
		return res, err
	}
	calls := make(chan string, 4)
	off, err := w.b.Expose(ctx, w.tab, "__openbaseHandoff", handoffWorld, calls)
	if err != nil {
		return res, err
	}
	defer off()
	if err := w.b.AddInitScript(ctx, w.tab, doneJS, handoffWorld); err != nil {
		return res, err
	}
	if _, err := w.b.Navigate(ctx, w.tab, o.URL, 30*time.Second); err != nil {
		return res, fmt.Errorf("open %s in the window: %w", o.URL, err)
	}
	_ = w.b.BringToFront(ctx, w.tab)
	if click, delay := testClick(o.TestClick); click == "done" {
		go func() {
			if !pause(ctx, delay) {
				return
			}
			if err := w.clickDone(ctx); err != nil {
				select {
				case calls <- "test-click-failed: " + err.Error():
				default:
				}
			}
		}()
	}
	timeout := time.NewTimer(o.Timeout)
	defer timeout.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
wait:
	for {
		select {
		case p := <-calls:
			if p == "done" {
				res.How = "done"
				break wait
			}
			return res, errors.New(p)
		case <-o.Handback:
			res.How = "handback"
			break wait
		case <-timeout.C:
			res.How = "timeout"
			break wait
		case <-ctx.Done():
			return res, ctx.Err()
		case <-tick.C:
			if !w.b.Alive() {
				return res, errors.New("the window's browser quit before the handoff ended: what was done in it is lost")
			}
			if tabs, _ := w.b.Tabs(); len(tabs) == 0 {
				res.How = "closed"
				break wait
			}
		}
	}
	res.Waited = time.Since(start)
	cookies, err := w.b.StateCookies(ctx)
	if err != nil {
		return res, fmt.Errorf("read the window's cookies: %w", err)
	}
	res.State = browser.State{Cookies: cookies, Origins: w.b.LocalStorage(ctx)}
	if _, _, u, _ := w.b.Page(ctx, ""); u != "" {
		res.URL = u
	}
	return res, nil
}

// testClick reads a test click: an action, then optionally :<delay> (as
// in done:5s, at most a minute), so a test can look at the window first.
func testClick(v string) (string, time.Duration) {
	action, after, ok := strings.Cut(v, ":")
	if !ok {
		return v, 0
	}
	d, err := time.ParseDuration(after)
	if err != nil || d < 0 || d > time.Minute {
		return v, 0
	}
	return action, d
}

// pause waits d, or until ctx ends (false).
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

// clickDone waits for the Done control and clicks it where it is drawn,
// through the browser's input pipeline, as a person's click would.
func (w *Window) clickDone(ctx context.Context) error {
	return w.ClickElement(ctx, `document.querySelector("openbase-handoff")`)
}
