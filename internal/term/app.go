// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package term shows and controls an OpenBase browser session inside a
// terminal. Frames come from the session's live-view screencast and are drawn
// with the best graphics protocol the terminal supports (kitty, iTerm2 inline
// images, sixel, or Unicode half blocks); mouse and keyboard input go back
// through the same relay. Ideas on terminal probing, input modes and
// damage-only redraw follow zenbu-labs/terminal-browser (MIT); no code is
// copied from it.
package term

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Options configure one run of the terminal client.
type Options struct {
	API *API
	// URL is opened in the first tab once the session is ready.
	URL string
	// Session attaches to an existing session instead of creating one.
	Session string
	// BrowserSettings are extra browserSettings for a created session.
	BrowserSettings map[string]any
	Renderer        string
	// ReadOnly starts in watch mode: nothing is sent to the page until the
	// user takes control.
	ReadOnly bool
	// Keep leaves a session this client created running on exit.
	Keep bool
	// FPS caps the frame rate; 0 means 30.
	FPS int
	// Timeout of a created session, in seconds.
	Timeout int
	// Width and Height set a created session's viewport; 0 derives it from
	// the terminal.
	Width, Height int
	// CellW and CellH override the detected cell size in pixels.
	CellW, CellH int
	Env          func(string) string
	// Status receives a line for the user after the terminal is restored.
	Status io.Writer
}

type mode int

const (
	modePage mode = iota
	modeURL
	modeTabs
)

// level is one step of the adaptive quality ladder.
type level struct {
	quality int
	scale   float64
	fps     int
}

var levels = []level{{82, 1, 30}, {70, 0.8, 20}, {55, 0.65, 12}, {40, 0.5, 8}}

type frame struct {
	data      string
	session   int
	devW      float64
	devH      float64
	scrollTop float64
}

type app struct {
	o        Options
	tty      TTY
	out      *bufio.Writer
	caps     Caps
	render   Renderer
	parser   Parser
	input    chan []byte
	inputErr chan error

	session Session
	created bool
	pages   []Page
	page    string
	conn    *Conn

	cols, rows   int
	cellW, cellH int
	place        Placement
	devW, devH   float64
	latest       *frame
	shown        bool
	full         bool
	nextFrame    time.Time
	renderTimer  *time.Timer
	quality      int
	level        int
	slow, fast   int
	frames       int
	bytes        int64
	fps          int
	rate         int64
	statsAt      time.Time
	lastInput    time.Time
	pendingAt    time.Time
	drawn        bool
	pagesAt      time.Time
	readonly     bool
	leader       bool
	mode         mode
	urlText      []rune
	urlCursor    int
	tabCursor    int
	message      string
	messageUntil time.Time
	mouse        mouseState
	quit         bool
	counter      *countingWriter
	chrome       string
}

type mouseState struct {
	buttons    int
	lastMove   time.Time
	lastX      float64
	lastY      float64
	lastPress  time.Time
	pressX     float64
	pressY     float64
	pressBtn   int
	clickCount int
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// Run shows the session in tty until the user quits, the session ends or ctx
// is canceled. It always restores the terminal.
func Run(ctx context.Context, tty TTY, o Options) (err error) {
	if o.Env == nil {
		o.Env = func(string) string { return "" }
	}
	if o.FPS <= 0 {
		o.FPS = 30
	}
	a := &app{o: o, tty: tty, readonly: o.ReadOnly, input: make(chan []byte, 64), inputErr: make(chan error, 1), full: true}
	a.counter = &countingWriter{w: tty}
	a.out = bufio.NewWriterSize(a.counter, 1<<20)
	// Whatever ends Run, a panic included, puts the terminal back, closes the
	// page connection and releases a session this client created. The
	// terminal comes first, so a stalled network never leaves it raw.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error: %v", r)
		}
		if a.drawn {
			a.teardown()
		}
		if rerr := tty.Restore(); err == nil && rerr != nil {
			err = rerr
		}
		if a.conn != nil {
			a.conn.Close()
		}
		a.finish(err)
		if errors.Is(err, errAborted) {
			err = nil
		}
		err = safeError(err)
	}()
	// The reader cannot be interrupted portably while blocked on the
	// terminal; it ends with the process, and nothing reads its channel then.
	go func() {
		for {
			buf := make([]byte, 4096)
			n, err := tty.Read(buf)
			if n > 0 {
				a.input <- buf[:n]
			}
			if err != nil {
				a.inputErr <- err
				return
			}
		}
	}()
	pending := a.probe(ctx)
	a.setup()
	pending, err = a.startWatching(ctx, pending)
	if err != nil {
		return err
	}
	for _, ev := range pending {
		a.onInput(ctx, ev)
	}
	return a.loop(ctx)
}

// errAborted reports that the user quit while the session was starting.
var errAborted = errors.New("aborted")

// startWatching runs start while reading the keyboard, so Ctrl+C or Ctrl+] q
// stop a slow start (raw mode turns Ctrl+C into a plain key). Other keys are
// returned to be handled once the page is connected.
func (a *app) startWatching(ctx context.Context, kept []InputEvent) ([]InputEvent, error) {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.start(sctx) }()
	leader, aborted := false, false
	var readErr error
	abort := func() {
		aborted = true
		cancel()
	}
	for {
		select {
		case err := <-done:
			switch {
			case readErr != nil:
				return nil, fmt.Errorf("reading the terminal: %w", readErr)
			case aborted:
				return nil, errAborted
			}
			return kept, err
		case readErr = <-a.inputErr:
			abort()
		case b := <-a.input:
			for _, ev := range a.parser.Feed(b) {
				if ev.Kind != KeyPress && ev.Kind != Paste {
					continue
				}
				switch {
				case ev.Kind == KeyPress && ev.Rune == 'c' && ev.Mods == ModCtrl:
					abort()
				case leader && ev.Rune == 'q':
					abort()
				case leader:
					leader = false
					kept = append(kept, InputEvent{Kind: KeyPress, Key: "]", Rune: ']', Mods: ModCtrl}, ev)
				case isLeader(ev):
					leader = true
				default:
					kept = append(kept, ev)
				}
			}
		}
	}
}

// probe asks the terminal what it supports and returns any key presses that
// arrived meanwhile.
func (a *app) probe(ctx context.Context) []InputEvent {
	a.caps = envCaps(a.o.Env)
	_, _ = a.tty.Write(probeQueries(a.caps.Tmux))
	deadline := time.NewTimer(probeTimeout)
	defer deadline.Stop()
	var kept []InputEvent
	for {
		select {
		case b := <-a.input:
			for _, ev := range a.parser.Feed(b) {
				if ev.Kind != Reply {
					kept = append(kept, ev)
				} else if a.caps.apply(ev) {
					return kept
				}
			}
		case <-deadline.C:
			return kept
		case <-ctx.Done():
			return kept
		}
	}
}

func (a *app) setup() {
	a.drawn = true
	a.quality = levels[0].quality
	a.render = NewRenderer(a.caps.Choose(a.o.Renderer), a.caps.Tmux, &a.quality)
	a.parser.Pixels = a.caps.MousePixels
	a.resize()
	var b strings.Builder
	b.WriteString("\x1b[?1049h\x1b[?25l\x1b[2J\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h\x1b[?2004h\x1b[?7l")
	if a.caps.MousePixels {
		b.WriteString("\x1b[?1016h")
	}
	if a.caps.KittyKeyboard {
		b.WriteString("\x1b[>1u")
	}
	_, _ = a.out.WriteString(b.String())
	a.message = "Connecting"
	a.drawChrome()
	_ = a.out.Flush()
}

func (a *app) teardown() {
	if a.render != nil {
		_ = a.render.Clear(a.out)
	}
	var b strings.Builder
	if a.caps.KittyKeyboard {
		b.WriteString("\x1b[<u")
	}
	b.WriteString("\x1b[?1016l\x1b[?1006l\x1b[?1003l\x1b[?1002l\x1b[?1000l\x1b[?2004l\x1b[?7h\x1b[0m\x1b[2J\x1b[?25h\x1b[?1049l")
	_, _ = a.out.WriteString(b.String())
	_ = a.out.Flush()
}

func (a *app) finish(err error) {
	if a.created && a.session.ID != "" && !a.o.Keep {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if rerr := a.o.API.Release(ctx, a.session.ID); rerr != nil && !errors.Is(err, ErrEnded) {
			a.say("could not release session %s: %v", a.session.ID, rerr)
		} else {
			a.say("released session %s", a.session.ID)
		}
		return
	}
	if a.session.ID != "" && !errors.Is(err, ErrEnded) {
		a.say("session %s is still running; attach again with: openbase term --session %s", a.session.ID, a.session.ID)
	}
}

// say prints a line for the user. It may carry server text, so it is
// cleaned like page text.
func (a *app) say(format string, args ...any) {
	if a.o.Status != nil {
		_, _ = fmt.Fprintln(a.o.Status, Clean(fmt.Sprintf(format, args...)))
	}
}

// cleanError shows an error with the characters Clean removes replaced; the
// error may carry text from the server.
type cleanError struct{ err error }

func (e cleanError) Error() string { return Clean(e.err.Error()) }
func (e cleanError) Unwrap() error { return e.err }

func safeError(err error) error {
	if err == nil {
		return nil
	}
	return cleanError{err}
}

// resize reads the terminal size and recomputes where the page is drawn.
func (a *app) resize() {
	cols, rows, w, h, err := a.tty.Size()
	if err != nil || cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	a.cols, a.rows = cols, rows
	a.cellW, a.cellH, _ = a.caps.cell(cols, rows, w, h)
	if a.o.CellW > 0 && a.o.CellH > 0 {
		a.cellW, a.cellH = a.o.CellW, a.o.CellH
	}
	a.full = true
	a.layout()
}

// layout fits the page, keeping its aspect ratio, between the toolbar on the
// first row and the status line on the last.
func (a *app) layout() {
	areaCols, areaRows := a.cols, max(1, a.rows-2)
	devW, devH := a.devW, a.devH
	if devW <= 0 || devH <= 0 {
		devW, devH = float64(areaCols*a.cellW), float64(areaRows*a.cellH)
	}
	p := fitPlacement(areaCols, areaRows, a.cellW, a.cellH, devW, devH)
	p.Row++
	if p != a.place {
		a.full = true
	}
	a.place = p
}

func fitPlacement(areaCols, areaRows, cellW, cellH int, devW, devH float64) Placement {
	aw, ah := float64(areaCols*cellW), float64(areaRows*cellH)
	dispW, dispH := aw, ah
	if aw/ah > devW/devH {
		dispW = ah * devW / devH
	} else {
		dispH = aw * devH / devW
	}
	cols := min(areaCols, max(1, int(math.Round(dispW/float64(cellW)))))
	rows := min(areaRows, max(1, int(math.Round(dispH/float64(cellH)))))
	return Placement{Col: (areaCols - cols) / 2, Row: 0, Cols: cols, Rows: rows, CellW: cellW, CellH: cellH}
}

// ToPage maps a mouse position to CSS pixels in the page; ok is false outside it.
func ToPage(ev InputEvent, p Placement, devW, devH float64) (x, y float64, ok bool) {
	var px, py float64
	if ev.Pixels {
		px, py = float64(ev.X-1), float64(ev.Y-1)
	} else {
		px, py = (float64(ev.X)-0.5)*float64(p.CellW), (float64(ev.Y)-0.5)*float64(p.CellH)
	}
	left, top := float64(p.Col*p.CellW), float64(p.Row*p.CellH)
	w, h := float64(p.Cols*p.CellW), float64(p.Rows*p.CellH)
	if px < left || py < top || px >= left+w || py >= top+h || w == 0 || h == 0 {
		return 0, 0, false
	}
	return math.Round((px - left) / w * devW), math.Round((py - top) / h * devH), true
}

func (a *app) call(ctx context.Context, method string, params any, dst any) error {
	if a.conn == nil {
		return errors.New("not connected to the page")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return a.conn.Call(ctx, method, params, dst)
}

func (a *app) send(ctx context.Context, method string, params any) {
	if a.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = a.conn.Send(ctx, method, params)
}

func (a *app) start(ctx context.Context) error {
	api := a.o.API
	var err error
	if a.o.Session != "" {
		if a.session, err = api.Get(ctx, a.o.Session); err != nil {
			return err
		}
		if a.session.Status != "RUNNING" || a.session.SigningKey == "" {
			return fmt.Errorf("session %s is %s, not RUNNING: %w", Clean(a.session.ID), Clean(a.session.Status), ErrEnded)
		}
	} else {
		w, h := a.o.Width, a.o.Height
		if w <= 0 || h <= 0 {
			w, h = viewportFor(a.place.Cols*a.cellW, a.place.Rows*a.cellH, a.cols*a.cellW, max(1, a.rows-2)*a.cellH)
		}
		a.message = fmt.Sprintf("Starting a %dx%d browser", w, h)
		a.drawChrome()
		_ = a.out.Flush()
		if a.session, err = api.Create(ctx, w, h, a.o.Timeout, a.o.BrowserSettings); err != nil {
			return err
		}
		a.created = true
		a.devW, a.devH = float64(w), float64(h)
		a.layout()
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		a.pages, err = api.Pages(ctx, a.session)
		if err != nil && errors.Is(err, ErrEnded) {
			return err
		}
		if len(a.pages) > 0 {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("the session has no open page")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	a.pagesAt = time.Now()
	if err = a.connect(ctx, a.pages[0].ID); err != nil {
		return err
	}
	if a.o.URL != "" {
		a.navigate(ctx, a.o.URL)
	}
	a.message = ""
	return nil
}

// viewportFor picks a created session's viewport: the terminal's page area
// in pixels, scaled into a desktop-sized range.
func viewportFor(_, _, areaW, areaH int) (int, int) {
	w, h := float64(areaW), float64(areaH)
	if w <= 0 || h <= 0 {
		return 1280, 720
	}
	target := math.Min(math.Max(w, 1024), 1920)
	h = math.Round(h * target / w)
	return int(target), int(math.Min(math.Max(h, 300), 4320))
}

func (a *app) connect(ctx context.Context, page string) error {
	if a.conn != nil {
		a.conn.Close()
		a.conn = nil
	}
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	c, err := Dial(dctx, a.o.API.LiveURL(a.session, page))
	if err != nil {
		return err
	}
	a.conn, a.page, a.latest, a.full = c, page, nil, true
	_ = a.render.Clear(a.out)
	_, _ = a.out.WriteString("\x1b[2J")
	a.drawChrome()
	return a.startScreencast(ctx)
}

func (a *app) startScreencast(ctx context.Context) error {
	lv := levels[a.level]
	sw, sh := a.render.Samples(a.place, lv.scale)
	if a.render.Name() == RendererBlocks || a.render.Name() == RendererBlocks256 {
		sw, sh = sw*2, sh*2
	}
	a.quality = lv.quality
	return a.call(ctx, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": lv.quality, "maxWidth": max(sw, 64), "maxHeight": max(sh, 64), "everyNthFrame": 1}, nil)
}

func (a *app) restartScreencast(ctx context.Context) {
	a.send(ctx, "Page.stopScreencast", nil)
	if err := a.startScreencast(ctx); err != nil {
		a.flash("screencast: %v", err)
	}
}

func (a *app) flash(format string, args ...any) {
	a.message = fmt.Sprintf(format, args...)
	a.messageUntil = time.Now().Add(4 * time.Second)
}

func (a *app) loop(ctx context.Context) error {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	a.renderTimer = time.NewTimer(time.Hour)
	defer a.renderTimer.Stop()
	a.statsAt = time.Now()
	for !a.quit {
		var events <-chan Event
		var done <-chan struct{}
		if a.conn != nil {
			events, done = a.conn.Events(), a.conn.Done()
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-a.inputErr:
			return fmt.Errorf("reading the terminal: %w", err)
		case b := <-a.input:
			a.lastInput = time.Now()
			for _, ev := range a.parser.Feed(b) {
				a.onInput(ctx, ev)
			}
			a.notePending()
		case ev := <-events:
			a.onEvent(ctx, ev)
		case <-done:
			if err := a.reconnect(ctx); err != nil {
				return err
			}
		case <-a.tty.Resized():
			a.resize()
			_ = a.render.Clear(a.out)
			_, _ = a.out.WriteString("\x1b[2J")
			a.restartScreencast(ctx)
		case <-a.renderTimer.C:
		case <-tick.C:
			if a.flushDue(time.Now()) {
				for _, ev := range a.parser.Flush() {
					a.onInput(ctx, ev)
				}
				a.notePending()
			}
			if time.Since(a.pagesAt) > 2*time.Second {
				if err := a.refreshPages(ctx); err != nil {
					return err
				}
			}
			if a.message != "" && !a.messageUntil.IsZero() && time.Now().After(a.messageUntil) {
				a.message = ""
			}
			if now := time.Now(); now.Sub(a.statsAt) >= time.Second {
				a.fps, a.rate = a.frames, a.counter.n-a.bytes
				a.frames, a.bytes, a.statsAt = 0, a.counter.n, now
			}
		}
		a.paint(ctx)
	}
	return nil
}

// Input flush timing. A partial sequence is resolved as keys escapeWait after
// it started, not after the last input, so constant mouse motion cannot hold
// it back. A paste whose end marker never comes ends after pasteQuiet without
// input, or pasteMax after it started.
const (
	escapeWait = 40 * time.Millisecond
	pasteQuiet = 500 * time.Millisecond
	pasteMax   = 30 * time.Second
)

// notePending records when the parser started holding unfinished input.
func (a *app) notePending() {
	switch {
	case !a.parser.Pending() && !a.parser.Pasting():
		a.pendingAt = time.Time{}
	case a.pendingAt.IsZero():
		a.pendingAt = time.Now()
	}
}

func (a *app) flushDue(now time.Time) bool {
	switch {
	case a.pendingAt.IsZero():
		return false
	case a.parser.Pasting():
		return now.Sub(a.lastInput) > pasteQuiet || now.Sub(a.pendingAt) > pasteMax
	}
	return a.parser.Pending() && now.Sub(a.pendingAt) > escapeWait
}

func (a *app) reconnect(ctx context.Context) error {
	a.conn.Close()
	a.conn = nil
	for attempt := 0; ; attempt++ {
		a.message = "Reconnecting"
		a.drawChrome()
		_ = a.out.Flush()
		if err := a.refreshPages(ctx); err != nil {
			return err
		}
		page := a.page
		if !a.hasPage(page) && len(a.pages) > 0 {
			page = a.pages[0].ID
		}
		err := a.connect(ctx, page)
		if err == nil {
			a.message = ""
			return nil
		}
		if errors.Is(err, ErrEnded) || attempt >= 20 {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (a *app) hasPage(id string) bool {
	for _, p := range a.pages {
		if p.ID == id {
			return true
		}
	}
	return false
}

func (a *app) refreshPages(ctx context.Context) error {
	a.pagesAt = time.Now()
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pages, err := a.o.API.Pages(rctx, a.session)
	if errors.Is(err, ErrEnded) {
		return err
	}
	if err == nil {
		a.pages = pages
		if !a.hasPage(a.page) && len(pages) > 0 && a.conn != nil {
			if cerr := a.connect(ctx, pages[0].ID); cerr != nil {
				a.flash("switching tab: %v", cerr)
			}
		}
	}
	return nil
}

func (a *app) onEvent(ctx context.Context, ev Event) {
	if ev.Method != "Page.screencastFrame" {
		return
	}
	var p struct {
		Data      string `json:"data"`
		SessionID int    `json:"sessionId"`
		Metadata  struct {
			DeviceWidth  float64 `json:"deviceWidth"`
			DeviceHeight float64 `json:"deviceHeight"`
			OffsetTop    float64 `json:"offsetTop"`
		} `json:"metadata"`
	}
	if json.Unmarshal(ev.Params, &p) != nil {
		return
	}
	if len(p.Data) > maxFrameBase64 {
		a.send(ctx, "Page.screencastFrameAck", map[string]int{"sessionId": p.SessionID})
		return
	}
	if a.latest != nil {
		a.send(ctx, "Page.screencastFrameAck", map[string]int{"sessionId": a.latest.session})
	}
	a.latest = &frame{data: p.Data, session: p.SessionID, devW: p.Metadata.DeviceWidth, devH: p.Metadata.DeviceHeight, scrollTop: p.Metadata.OffsetTop}
}

// paint draws a pending frame when the frame-rate budget allows, then the
// toolbar and status line.
func (a *app) paint(ctx context.Context) {
	if f := a.latest; f != nil {
		now := time.Now()
		if now.Before(a.nextFrame) {
			a.renderTimer.Reset(a.nextFrame.Sub(now))
		} else {
			a.latest = nil
			a.drawFrame(ctx, f)
			a.send(ctx, "Page.screencastFrameAck", map[string]int{"sessionId": f.session})
		}
	}
	a.drawChrome()
	_ = a.out.Flush()
}

func (a *app) drawFrame(ctx context.Context, f *frame) {
	img, err := decodeFrame(f.data)
	if err != nil {
		return
	}
	if f.devW > 0 && f.devH > 0 && (f.devW != a.devW || f.devH != a.devH) {
		a.devW, a.devH = f.devW, f.devH
		old := a.place
		a.layout()
		if old != a.place {
			_ = a.render.Clear(a.out)
			_, _ = a.out.WriteString("\x1b[2J")
			a.restartScreencast(ctx)
		}
	}
	lv := levels[a.level]
	sw, sh := a.render.Samples(a.place, lv.scale)
	pix := Scale(img, sw, sh)
	start := time.Now()
	_, _ = a.out.WriteString("\x1b[?2026h")
	if err := a.render.Draw(a.out, pix, a.place, a.full); err != nil {
		a.flash("drawing: %v", err)
	}
	a.full = false
	_, _ = a.out.WriteString("\x1b[?2026l")
	err = a.out.Flush()
	a.frames++
	a.shown = true
	a.adapt(ctx, time.Since(start), err)
	fps := min(a.o.FPS, lv.fps)
	a.nextFrame = time.Now().Add(time.Second / time.Duration(fps))
}

// Frame limits: no screencast the client asks for comes near them, and they
// keep a hostile or broken server from making the decoder allocate gigabytes.
const (
	maxFrameBase64 = 24 << 20
	maxFrameSide   = 8192
	maxFramePixels = 7680 * 4320
)

// decodeFrame decodes a screencast frame after checking its declared size.
func decodeFrame(b64 string) (image.Image, error) {
	if len(b64) > maxFrameBase64 {
		return nil, errors.New("frame too large")
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("frame: %w", err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("frame: %w", err)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxFrameSide || cfg.Height > maxFrameSide || cfg.Width*cfg.Height > maxFramePixels {
		return nil, fmt.Errorf("frame is %dx%d, larger than any requested", cfg.Width, cfg.Height)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("frame: %w", err)
	}
	return img, nil
}

// adapt moves along the quality ladder: a terminal or link that cannot keep
// up with the frame budget gets smaller, lower-quality frames, less often.
func (a *app) adapt(ctx context.Context, took time.Duration, err error) {
	if err != nil {
		return
	}
	budget := time.Second / time.Duration(min(a.o.FPS, levels[a.level].fps))
	switch {
	case took > budget*6/5:
		a.slow++
		a.fast = 0
	case took < budget*3/10:
		a.fast++
		a.slow = 0
	default:
		a.slow, a.fast = 0, 0
	}
	changed := false
	if a.slow >= 3 && a.level < len(levels)-1 {
		a.level++
		changed = true
	}
	if a.fast >= 40 && a.level > 0 {
		a.level--
		changed = true
	}
	if changed {
		a.slow, a.fast = 0, 0
		a.full = true
		a.restartScreencast(ctx)
	}
}

// Toolbar layout: fixed hit areas on the first row.
const (
	barBack    = 2
	barForward = 5
	barReload  = 8
	barURL     = 11
)

func (a *app) tabLabel() string {
	idx := 0
	for i, p := range a.pages {
		if p.ID == a.page {
			idx = i + 1
		}
	}
	return fmt.Sprintf(" tab %d/%d ", idx, len(a.pages))
}

func (a *app) current() Page {
	for _, p := range a.pages {
		if p.ID == a.page {
			return p
		}
	}
	return Page{}
}

func (a *app) drawChrome() {
	bar, dim, on := "\x1b[0;48;5;236;38;5;252m", "\x1b[0;48;5;236;38;5;245m", "\x1b[0;48;5;239;38;5;255m"
	var b strings.Builder
	b.WriteString("\x1b[1;1H")
	switch a.mode {
	case modeTabs:
		b.WriteString(on + Fit(" Tabs (Enter opens, Esc cancels) ", 34) + bar)
		used := 34
		for i, p := range a.pages {
			label := Fit(fmt.Sprintf(" %d %s ", i+1, firstNonEmpty(p.Title, p.URL, "New tab")), 24)
			if used+24 > a.cols {
				break
			}
			if i == a.tabCursor {
				b.WriteString(on + label + bar)
			} else {
				b.WriteString(label)
			}
			used += 24
		}
		b.WriteString(Fit("", a.cols-used))
	case modeURL:
		width := max(1, a.cols-barURL)
		start := max(0, a.urlCursor-width+2)
		visible := string(a.urlText[start:])
		b.WriteString(bar + Fit(" ←  →  ↻ ", barURL-1) + on + Fit(visible, width+1))
		col := barURL + Width(string(a.urlText[start:a.urlCursor]))
		fmt.Fprintf(&b, "\x1b[1;%dH\x1b[7m%s\x1b[27m", col, Fit(string(a.urlCharAt()), 1))
	default:
		label := a.tabLabel()
		mode := " LIVE "
		if a.readonly {
			mode = " WATCH "
		}
		width := max(1, a.cols-barURL+1-Width(label)-Width(mode))
		p := a.current()
		b.WriteString(bar + Fit(" ←  →  ↻ ", barURL-1) + Fit(firstNonEmpty(p.URL, a.session.ID), width) + dim + label + on + mode)
	}
	fmt.Fprintf(&b, "\x1b[%d;1H%s", a.rows, dim)
	right := fmt.Sprintf(" %s %dfps %dKB/s q%d ", a.render.Name(), a.fps, a.rate/1024, a.level)
	left := " Ctrl+] then  l url  b back  f fwd  r reload  t tabs  c control  q quit"
	if a.leader {
		left = " Ctrl+] … l url · b back · f forward · r reload · t tabs · n/p next/prev tab · 1-9 tab · c take/give control · ] send Ctrl+] · q quit"
	}
	if a.readonly && !a.leader {
		left = " Watching: input is not sent. Ctrl+] c takes control · Ctrl+] q quits"
	}
	if a.message != "" {
		left = " " + a.message
	}
	if !a.shown && a.message == "" {
		left = " Waiting for the browser"
	}
	b.WriteString(Fit(left, max(0, a.cols-Width(right))) + Fit(right, min(a.cols, Width(right))) + "\x1b[0m")
	if s := b.String(); s != a.chrome || a.full {
		a.chrome = s
		_, _ = a.out.WriteString(s)
	}
}

func (a *app) urlCharAt() rune {
	if a.urlCursor < len(a.urlText) {
		return a.urlText[a.urlCursor]
	}
	return ' '
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// NormalizeURL adds a scheme to what the user typed in the URL bar.
func NormalizeURL(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if strings.Contains(s, "://") || strings.HasPrefix(s, "about:") || strings.HasPrefix(s, "data:") || strings.HasPrefix(s, "chrome:") {
		return s
	}
	host := strings.SplitN(s, "/", 2)[0]
	if h := strings.SplitN(host, ":", 2)[0]; h == "localhost" || isIP(h) {
		return "http://" + s
	}
	return "https://" + s
}

func isIP(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		if n, err := strconv.Atoi(p); err != nil || n < 0 || n > 255 {
			return false
		}
	}
	return true
}

func (a *app) navigate(ctx context.Context, raw string) {
	target := NormalizeURL(raw)
	if _, err := url.Parse(target); err != nil || target == "" {
		a.flash("not a URL: %s", Clean(raw))
		return
	}
	var res struct {
		ErrorText string `json:"errorText"`
	}
	if err := a.call(ctx, "Page.navigate", map[string]string{"url": target}, &res); err != nil {
		a.flash("navigate: %v", err)
		return
	}
	if res.ErrorText != "" {
		a.flash("navigate: %s", res.ErrorText)
	}
	a.pagesAt = time.Time{}
}

func (a *app) history(ctx context.Context, delta int) {
	var h struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID int `json:"id"`
		} `json:"entries"`
	}
	if err := a.call(ctx, "Page.getNavigationHistory", nil, &h); err != nil {
		a.flash("history: %v", err)
		return
	}
	i := h.CurrentIndex + delta
	if i < 0 || i >= len(h.Entries) {
		return
	}
	a.send(ctx, "Page.navigateToHistoryEntry", map[string]int{"entryId": h.Entries[i].ID})
	a.pagesAt = time.Time{}
}

func (a *app) switchTab(ctx context.Context, i int) {
	if i < 0 || i >= len(a.pages) {
		return
	}
	if err := a.connect(ctx, a.pages[i].ID); err != nil {
		a.flash("switching tab: %v", err)
	}
}

func (a *app) tabIndex() int {
	for i, p := range a.pages {
		if p.ID == a.page {
			return i
		}
	}
	return 0
}

func isLeader(ev InputEvent) bool { return ev.Kind == KeyPress && ev.Rune == ']' && ev.Mods == ModCtrl }

func (a *app) onInput(ctx context.Context, ev InputEvent) {
	switch ev.Kind {
	case Reply, Focus:
		return
	case Paste:
		switch {
		case a.mode == modeURL:
			a.insertURL([]rune(strings.ReplaceAll(ev.Text, "\n", "")))
		case !a.readonly:
			a.send(ctx, "Input.insertText", map[string]string{"text": ev.Text})
		}
		return
	case Mouse:
		a.onMouse(ctx, ev)
		return
	}
	if a.leader {
		a.leader = false
		a.command(ctx, ev)
		return
	}
	if isLeader(ev) {
		a.leader = true
		return
	}
	switch a.mode {
	case modeURL:
		a.editURL(ctx, ev)
	case modeTabs:
		a.pickTab(ctx, ev)
	default:
		if a.readonly {
			return
		}
		act := MapKey(ev)
		if act.Insert != "" {
			a.send(ctx, "Input.insertText", map[string]string{"text": act.Insert})
		}
		for _, e := range act.Events {
			a.send(ctx, "Input.dispatchKeyEvent", e)
		}
	}
}

func (a *app) command(ctx context.Context, ev InputEvent) {
	switch {
	case isLeader(ev) || ev.Rune == ']':
		if !a.readonly {
			for _, e := range MapKey(InputEvent{Kind: KeyPress, Rune: ']', Key: "]", Mods: ModCtrl}).Events {
				a.send(ctx, "Input.dispatchKeyEvent", e)
			}
		}
	case ev.Rune == 'l':
		a.openURLBar()
	case ev.Rune == 'b':
		a.history(ctx, -1)
	case ev.Rune == 'f':
		a.history(ctx, 1)
	case ev.Rune == 'r':
		a.send(ctx, "Page.reload", nil)
	case ev.Rune == 't':
		a.mode, a.tabCursor = modeTabs, a.tabIndex()
	case ev.Rune == 'n':
		a.switchTab(ctx, (a.tabIndex()+1)%max(1, len(a.pages)))
	case ev.Rune == 'p':
		a.switchTab(ctx, (a.tabIndex()+len(a.pages)-1)%max(1, len(a.pages)))
	case ev.Rune >= '1' && ev.Rune <= '9':
		a.switchTab(ctx, int(ev.Rune-'1'))
	case ev.Rune == 'c':
		a.readonly = !a.readonly
		if a.readonly {
			a.flash("Watching: input is no longer sent to the page")
		} else {
			a.flash("You have control: input goes to the page")
		}
	case ev.Rune == 'q':
		a.quit = true
	}
}

func (a *app) openURLBar() {
	a.mode = modeURL
	a.urlText = []rune(Clean(a.current().URL))
	a.urlCursor = len(a.urlText)
}

func (a *app) insertURL(r []rune) {
	a.urlText = append(a.urlText[:a.urlCursor], append(r, a.urlText[a.urlCursor:]...)...)
	a.urlCursor += len(r)
}

func (a *app) editURL(ctx context.Context, ev InputEvent) {
	switch {
	case ev.Key == "Escape":
		a.mode = modePage
	case ev.Key == "Enter":
		a.mode = modePage
		a.navigate(ctx, string(a.urlText))
	case ev.Key == "Backspace" && a.urlCursor > 0:
		a.urlText = append(a.urlText[:a.urlCursor-1], a.urlText[a.urlCursor:]...)
		a.urlCursor--
	case ev.Key == "Delete" && a.urlCursor < len(a.urlText):
		a.urlText = append(a.urlText[:a.urlCursor], a.urlText[a.urlCursor+1:]...)
	case ev.Key == "ArrowLeft" && a.urlCursor > 0:
		a.urlCursor--
	case ev.Key == "ArrowRight" && a.urlCursor < len(a.urlText):
		a.urlCursor++
	case ev.Key == "Home" || ev.Rune == 'a' && ev.Mods == ModCtrl:
		a.urlCursor = 0
	case ev.Key == "End" || ev.Rune == 'e' && ev.Mods == ModCtrl:
		a.urlCursor = len(a.urlText)
	case ev.Rune == 'u' && ev.Mods == ModCtrl:
		a.urlText, a.urlCursor = a.urlText[a.urlCursor:], 0
	case ev.Rune >= ' ' && ev.Mods&(ModCtrl|ModAlt|ModMeta) == 0:
		a.insertURL([]rune{ev.Rune})
	}
}

func (a *app) pickTab(ctx context.Context, ev InputEvent) {
	switch {
	case ev.Key == "Escape":
		a.mode = modePage
	case ev.Key == "ArrowLeft" || ev.Key == "ArrowUp":
		a.tabCursor = max(0, a.tabCursor-1)
	case ev.Key == "ArrowRight" || ev.Key == "ArrowDown" || ev.Key == "Tab":
		a.tabCursor = min(len(a.pages)-1, a.tabCursor+1)
	case ev.Key == "Enter":
		a.mode = modePage
		a.switchTab(ctx, a.tabCursor)
	case ev.Rune >= '1' && ev.Rune <= '9':
		a.mode = modePage
		a.switchTab(ctx, int(ev.Rune-'1'))
	}
}

var buttonNames = []string{"left", "middle", "right"}

// cdpButtons is CDP's pressed-buttons bitmask for one button.
var cdpButtons = []int{1, 4, 2}

func (a *app) cell(ev InputEvent) (int, int) {
	if ev.Pixels {
		return (ev.X-1)/max(1, a.cellW) + 1, (ev.Y-1)/max(1, a.cellH) + 1
	}
	return ev.X, ev.Y
}

func (a *app) onMouse(ctx context.Context, ev InputEvent) {
	col, row := a.cell(ev)
	if ev.Button >= 8 {
		if ev.Action == Press && a.mode == modePage && !a.readonly && ev.Button <= 9 {
			a.history(ctx, 2*(ev.Button-8)-1)
		}
		return
	}
	if row == 1 && ev.Action == Press && ev.Button == 0 {
		a.onToolbar(ctx, col)
		return
	}
	if a.mode != modePage || a.readonly || a.devW == 0 {
		return
	}
	x, y, ok := ToPage(ev, a.place, a.devW, a.devH)
	if !ok && a.mouse.buttons == 0 {
		return
	}
	if !ok {
		x, y = a.mouse.lastX, a.mouse.lastY
	}
	now := time.Now()
	switch ev.Action {
	case Wheel:
		dx, dy := 0.0, 0.0
		switch ev.Button {
		case 0:
			dy = -100
		case 1:
			dy = 100
		case 2:
			dx = -100
		case 3:
			dx = 100
		}
		if ev.Mods&ModShift != 0 {
			dx, dy = dy, dx
		}
		a.send(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": dx, "deltaY": dy, "modifiers": ev.Mods &^ ModShift})
	case Press:
		if ev.Button > 2 {
			return
		}
		if now.Sub(a.mouse.lastPress) < 500*time.Millisecond && a.mouse.pressBtn == ev.Button && math.Abs(x-a.mouse.pressX) < 5 && math.Abs(y-a.mouse.pressY) < 5 {
			a.mouse.clickCount++
		} else {
			a.mouse.clickCount = 1
		}
		a.mouse.lastPress, a.mouse.pressX, a.mouse.pressY, a.mouse.pressBtn = now, x, y, ev.Button
		a.mouse.buttons |= cdpButtons[ev.Button]
		a.send(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": x, "y": y, "button": buttonNames[ev.Button], "buttons": a.mouse.buttons, "clickCount": a.mouse.clickCount, "modifiers": ev.Mods})
	case Release:
		if ev.Button > 2 {
			return
		}
		a.mouse.buttons &^= cdpButtons[ev.Button]
		a.send(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": x, "y": y, "button": buttonNames[ev.Button], "buttons": a.mouse.buttons, "clickCount": max(1, a.mouse.clickCount), "modifiers": ev.Mods})
	case Move:
		if (x == a.mouse.lastX && y == a.mouse.lastY) || now.Sub(a.mouse.lastMove) < 16*time.Millisecond {
			return
		}
		button := "none"
		if ev.Button >= 0 && ev.Button <= 2 && a.mouse.buttons != 0 {
			button = buttonNames[ev.Button]
		}
		a.mouse.lastMove = now
		a.send(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x, "y": y, "button": button, "buttons": a.mouse.buttons, "modifiers": ev.Mods})
	}
	a.mouse.lastX, a.mouse.lastY = x, y
}

func (a *app) onToolbar(ctx context.Context, col int) {
	if a.mode == modeTabs {
		i := (col - 35) / 24
		if col > 34 && i >= 0 && i < len(a.pages) {
			a.mode = modePage
			a.switchTab(ctx, i)
		} else {
			a.mode = modePage
		}
		return
	}
	switch {
	case col >= barBack && col < barBack+2:
		a.history(ctx, -1)
	case col >= barForward && col < barForward+2:
		a.history(ctx, 1)
	case col >= barReload && col < barReload+2:
		a.send(ctx, "Page.reload", nil)
	case col >= a.cols-Width(a.tabLabel())-6:
		a.mode, a.tabCursor = modeTabs, a.tabIndex()
	case col >= barURL:
		a.openURLBar()
	}
}
