// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"context"
	"errors"
	"image"
	"runtime"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/privacy"
	"github.com/afterfault/openbase/internal/safefile"
)

// privacyWorld is the isolated world form fields are measured from, which
// page scripts cannot see or change.
const privacyWorld = "openbase-privacy"

// fields reports the form fields of a tab's main frame; with all, fields
// outside the viewport too. With scan, it first finds the fields in closed
// shadow roots (privacy.ScanClosed); a report without one covers everything
// until a scan ran in the tab's document.
func (b *Browser) fields(ctx context.Context, tab *Tab, all, scan bool) (privacy.Fields, error) {
	world, err := b.privacyWorld(ctx, tab)
	if err != nil {
		return privacy.Fields{}, err
	}
	if scan {
		if err := b.scanClosed(ctx, tab, world); err != nil {
			return privacy.Fields{}, err
		}
	}
	var r struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := b.call(ctx, tab, "Runtime.evaluate", map[string]any{"contextId": world, "expression": privacy.FieldsScript(all), "returnByValue": true, "silent": true}, &r); err != nil {
		return privacy.Fields{}, err
	}
	if r.ExceptionDetails != nil {
		return privacy.Fields{}, errors.New("measuring form fields failed: " + r.ExceptionDetails.Text)
	}
	return privacy.ParseFields(r.Result.Value)
}

// scanClosed hands the fields in the tab's closed shadow roots to the
// privacy world.
func (b *Browser) scanClosed(ctx context.Context, tab *Tab, world int) error {
	return privacy.ScanClosed(ctx, func(ctx context.Context, method string, params map[string]any, out any) error {
		return b.call(ctx, tab, method, params, out)
	}, world)
}

// privacyWorld is the execution context of the privacy world in the tab's
// main frame.
func (b *Browser) privacyWorld(ctx context.Context, tab *Tab) (int, error) {
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := b.call(ctx, tab, "Page.getFrameTree", nil, &tree); err != nil {
		return 0, err
	}
	var world struct {
		ID int `json:"executionContextId"`
	}
	if err := b.call(ctx, tab, "Page.createIsolatedWorld", map[string]any{"frameId": tree.FrameTree.Frame.ID, "worldName": privacyWorld}, &world); err != nil {
		return 0, err
	}
	return world.ID, nil
}

// clipBoxes are the fields of two reports in the coordinates of a clip that
// starts at (x, y) in the document.
func clipBoxes(before, after privacy.Fields, x, y float64) []privacy.Box {
	return append(before.Boxes(before.X-x, before.Y-y), after.Boxes(after.X-x, after.Y-y)...)
}

// whole covers any image: what a frame that cannot be masked is painted.
var whole = []privacy.Box{{X: -1e7, Y: -1e7, W: 2e7, H: 2e7}}

// fieldPoller measures a tab's form fields ten times a second while a
// recording runs, so each frame can be masked with the reports around it.
type fieldPoller struct {
	mu      sync.Mutex
	scan    privacy.Scanner
	reports []privacy.Fields // oldest first
	// cancel stops polling and ends a measurement in flight: a page whose
	// load is held answers none until the hold is decided.
	cancel context.CancelFunc
	done   chan struct{}
}

// maxReports caps the reports a recording keeps; frames older than the
// oldest kept report are painted over entirely.
const maxReports = 20000

func (b *Browser) pollFields(tab *Tab) *fieldPoller {
	ctx, cancel := context.WithCancel(context.Background())
	p := &fieldPoller{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			p.measure(ctx, b, tab)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return p
}

func (p *fieldPoller) measure(parent context.Context, b *Browser, tab *Tab) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	f, err := b.fields(ctx, tab, false, false)
	if err != nil {
		return
	}
	if p.scan.Start(time.Now(), f) {
		go func() {
			start := time.Now()
			// Not ended with polling: a scan reports done when it stops.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
			defer cancel()
			if world, err := b.privacyWorld(ctx, tab); err == nil {
				_ = b.scanClosed(ctx, tab, world)
			}
			p.scan.Done(start, time.Now())
		}()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if n := len(p.reports); n > 0 && f.T < p.reports[n-1].T {
		return
	}
	p.reports = append(p.reports, f)
	if len(p.reports) > maxReports {
		p.reports = p.reports[len(p.reports)-maxReports:]
	}
}

// finish stops polling, ending a measurement in flight; with last, it then
// takes one last report within ctx.
func (p *fieldPoller) finish(ctx context.Context, b *Browser, tab *Tab, last bool) {
	p.cancel()
	<-p.done
	if last {
		p.measure(ctx, b, tab)
	}
}

// boxes are the fields to paint over a frame taken at ts (ms since the
// epoch), shown offsetTop CSS pixels down; ok is false when there is no
// report on each side of it or the page was pinch-zoomed with fields on it.
func (p *fieldPoller) boxes(ts, offsetTop, scale float64) ([]privacy.Box, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// The report after the frame is the first that had a scan of the closed
	// shadow roots, unless none came within two seconds.
	before, after, scanned := privacy.Pick(p.reports, ts, ts)
	if scanned != nil && scanned.T-ts <= 2000 {
		after = scanned
	}
	if before == nil || after == nil {
		return nil, false
	}
	boxes := privacy.Between(*before, *after)
	for i := range boxes {
		boxes[i].Y += offsetTop
	}
	if len(boxes) > 0 && scale != 0 && scale != 1 {
		return nil, false
	}
	return boxes, true
}

// maskFrames paints the form fields over a recording's screencast frames,
// and over the whole of each frame it cannot measure. Frames are decoded
// and encoded again, so they are masked in parallel.
func (p *fieldPoller) maskFrames(frames []Frame, read func(string) ([]byte, error)) error {
	c := &covers{done: map[coverKey][]byte{}}
	next := make(chan Frame)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	for range min(runtime.GOMAXPROCS(0), len(frames)) {
		wg.Go(func() {
			for f := range next {
				if err := p.maskFrame(f, read, c); err != nil {
					mu.Lock()
					if first == nil {
						first = err
					}
					mu.Unlock()
				}
			}
		})
	}
	for _, f := range frames {
		if !f.masked {
			next <- f
		}
	}
	close(next)
	wg.Wait()
	return first
}

func (p *fieldPoller) maskFrame(f Frame, read func(string) ([]byte, error), c *covers) error {
	img, err := read(f.Path)
	if err != nil {
		return err
	}
	var out []byte
	if boxes, ok := p.boxes(f.ts, f.offsetTop, f.scale); ok && f.width > 0 {
		out, err = privacy.Mask(img, f.width, boxes)
	}
	if out == nil || err != nil {
		if out, err = c.cover(img); err != nil {
			return err
		}
	}
	return safefile.WriteAtomic(f.Path, out, 0o600)
}

// coverKey is the size and format of a frame painted over whole.
type coverKey struct {
	w, h   int
	format string
}

// covers are a recording's frames painted over whole. Every such frame of
// one size and format is the same image, so it is encoded once.
type covers struct {
	mu   sync.Mutex
	done map[coverKey][]byte
}

// cover paints over the whole of a frame.
func (c *covers) cover(img []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		return privacy.Mask(img, 1, whole)
	}
	k := coverKey{cfg.Width, cfg.Height, format}
	c.mu.Lock()
	out, ok := c.done[k]
	c.mu.Unlock()
	if ok {
		return out, nil
	}
	if out, err = privacy.Mask(img, 1, whole); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.done[k] = out
	c.mu.Unlock()
	return out, nil
}
