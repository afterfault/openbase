// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/privacy"
)

// privacyWorld is the isolated world field reports come from: page scripts
// cannot see it or change what it measures.
const privacyWorld = "openbase-privacy"

// strictPrivacy reports whether a session's privacy setting stores no
// screenshots. A setting this release does not know counts as strict.
func strictPrivacy(setting string) bool {
	l, err := privacy.Parse(setting)
	return err != nil || l == privacy.Strict
}

// pageFieldsOf reports the form fields of a page's main frame. With scan, it
// first finds the fields in closed shadow roots (privacy.ScanClosed).
func pageFieldsOf(ctx context.Context, m *cdpMux, session string, scan bool) (privacy.Fields, error) {
	world, err := worldNamed(ctx, m, session, privacyWorld)
	if err != nil {
		return privacy.Fields{}, err
	}
	if scan {
		if err := privacy.ScanClosed(ctx, muxCaller(m, session), world); err != nil {
			return privacy.Fields{}, err
		}
	}
	var out struct {
		Result           struct{ Value string }
		ExceptionDetails *struct{ Text string }
	}
	if err := m.call(ctx, session, "Runtime.evaluate", map[string]any{"contextId": world, "expression": privacy.FieldsScript(false), "returnByValue": true, "silent": true}, &out); err != nil {
		return privacy.Fields{}, err
	}
	if out.ExceptionDetails != nil {
		return privacy.Fields{}, errors.New("field report failed: " + out.ExceptionDetails.Text)
	}
	return privacy.ParseFields(out.Result.Value)
}

// worldNamed is the execution context of the isolated world name in a
// page's main frame; Chromium creates it the first time.
func worldNamed(ctx context.Context, m *cdpMux, session, name string) (int, error) {
	var tree struct {
		FrameTree struct{ Frame struct{ ID string } }
	}
	if err := m.call(ctx, session, "Page.getFrameTree", map[string]any{}, &tree); err != nil {
		return 0, err
	}
	var world struct{ ExecutionContextID int }
	if err := m.call(ctx, session, "Page.createIsolatedWorld", map[string]any{"frameId": tree.FrameTree.Frame.ID, "worldName": name, "grantUniveralAccess": false}, &world); err != nil {
		return 0, err
	}
	return world.ExecutionContextID, nil
}

func muxCaller(m *cdpMux, session string) privacy.Caller {
	return func(ctx context.Context, method string, params map[string]any, out any) error {
		return m.call(ctx, session, method, params, out)
	}
}

// scanReporter runs a closed shadow root scan for a page whose reporter
// runs in the isolated world name, when its scanner says one is due after
// report f.
func scanReporter(m *cdpMux, session, name string, s *privacy.Scanner, f privacy.Fields) {
	if !s.Start(time.Now(), f) {
		return
	}
	go func() {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if world, err := worldNamed(ctx, m, session, name); err == nil {
			_ = privacy.ScanClosed(ctx, muxCaller(m, session), world)
		}
		s.Done(start, time.Now())
	}()
}

// maskedScreenshot takes a viewport screenshot with the page's form fields
// painted over. It measures the fields before and after the capture and
// masks both positions; it returns an error, and no image, when it cannot
// measure them.
func maskedScreenshot(ctx context.Context, m *cdpMux, session string, params map[string]any) ([]byte, error) {
	before, err := pageFieldsOf(ctx, m, session, true)
	if err != nil {
		return nil, err
	}
	var out struct{ Data string }
	if err := m.call(ctx, session, "Page.captureScreenshot", params, &out); err != nil {
		return nil, err
	}
	after, err := pageFieldsOf(ctx, m, session, false)
	if err != nil {
		return nil, err
	}
	img, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil {
		return nil, err
	}
	return privacy.Mask(img, after.W, privacy.Between(before, after))
}

// fieldsBinding receives the recorder world's field reports.
const fieldsBinding = "__openbaseFields"

// fieldsReporter reports the page's form fields to binding ten times a
// second and on every scroll and resize, from an isolated world.
func fieldsReporter(binding string) string {
	return "const __obf=()=>{try{" + binding + "(" + privacy.FieldsScript(false) + ")}catch(e){}};__obf();setInterval(__obf,100);" +
		"addEventListener('scroll',__obf,{capture:true,passive:true});addEventListener('resize',__obf);"
}

const (
	// fieldReports is how many reports a page keeps: a few seconds' worth.
	fieldReports = 64
	// frameHold is how long a frame waits for the field report after it.
	// One that waits longer is dropped, never stored unmasked.
	frameHold = 2 * time.Second
	// maxHeldFrames caps the frames waiting per page.
	maxHeldFrames = 16
)

// pageFields holds one page's latest field reports and the screencast frames
// waiting for a report taken after them.
type pageFields struct {
	scan    privacy.Scanner
	mu      sync.Mutex
	reports []privacy.Fields // oldest first
	held    []heldFrame
	// stored is the time of the last frame ready returned (ms since the
	// epoch). The replay's frame rate is capped there, not when frames
	// arrive, so a frame dropped for want of a report does not take the
	// place of the next one: a page that stops painting after it loads
	// sends only a couple.
	stored float64
}

// heldFrame is a screencast frame waiting to be masked: its time (ms since
// the epoch), its geometry and what goes with it into the frames stream.
type heldFrame struct {
	ts, offsetTop, pageScale, width float64
	url, data                       string
	at                              time.Time
}

func (p *pageFields) report(f privacy.Fields) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n := len(p.reports); n > 0 && f.T < p.reports[n-1].T {
		return
	}
	p.reports = append(p.reports, f)
	if len(p.reports) > fieldReports {
		p.reports = p.reports[len(p.reports)-fieldReports:]
	}
}

// around returns copies of the reports privacy.Pick picks around t0 and
// t1 (ms since the epoch).
func (p *pageFields) around(t0, t1 float64) (before, next, scanned *privacy.Fields) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := func(f *privacy.Fields) *privacy.Fields {
		if f == nil {
			return nil
		}
		c := *f
		return &c
	}
	b, n, s := privacy.Pick(p.reports, t0, t1)
	return cp(b), cp(n), cp(s)
}

func (p *pageFields) hold(h heldFrame) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held = append(p.held, h)
	if len(p.held) > maxHeldFrames {
		p.held = p.held[len(p.held)-maxHeldFrames:]
	}
}

// ready masks and returns the held frames that now have a report on each
// side, dropping those that cannot be masked: no report from before them,
// none after within frameHold, a pinch-zoomed page, or an image that fails
// to decode, and those less than frameInterval after the last one returned.
// A frame waits up to frameHold for a report after it that had a scan of the
// closed shadow roots.
func (p *pageFields) ready(now time.Time) []heldFrame {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []heldFrame
	for len(p.held) > 0 {
		h := p.held[0]
		before, next, after := privacy.Pick(p.reports, h.ts, h.ts)
		if after == nil {
			if now.Sub(h.at) <= frameHold {
				break
			}
			if after = next; after == nil {
				p.held = p.held[1:]
				continue
			}
		}
		p.held = p.held[1:]
		if before == nil || (p.stored != 0 && h.ts-p.stored < frameInterval) {
			continue
		}
		boxes := privacy.Between(*before, *after)
		for i := range boxes {
			boxes[i].Y += h.offsetTop
		}
		if len(boxes) > 0 && h.pageScale != 0 && h.pageScale != 1 {
			continue
		}
		img, err := base64.StdEncoding.DecodeString(h.data)
		if err != nil {
			continue
		}
		masked, err := privacy.Mask(img, h.width, boxes)
		if err != nil {
			continue
		}
		h.data = base64.StdEncoding.EncodeToString(masked)
		p.stored = h.ts
		out = append(out, h)
	}
	return out
}
