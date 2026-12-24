// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/safefile"
)

// readFrame reads a frame this package wrote.
func readFrame(p string) ([]byte, error) { return os.ReadFile(p) } // #nosec G304 -- a frame path from the sink

// Frame is one screencast image written to disk.
type Frame struct {
	Path string
	At   time.Time
	// For masking: the screencast's timestamp (ms since the epoch), the
	// frame's geometry, and whether it was masked when taken.
	ts, offsetTop, scale, width float64
	masked                      bool
}

// frameMeta is a screencast frame's metadata.
type frameMeta struct {
	Timestamp       float64 `json:"timestamp"`
	OffsetTop       float64 `json:"offsetTop"`
	PageScaleFactor float64 `json:"pageScaleFactor"`
	DeviceWidth     float64 `json:"deviceWidth"`
	DeviceHeight    float64 `json:"deviceHeight"`
}

type frameSink struct {
	mu     sync.Mutex
	dir    string
	frames []Frame
	max    int
	err    error
}

func (s *frameSink) add(jpeg []byte, m frameMeta, masked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil || len(s.frames) >= s.max {
		return
	}
	at := time.Now()
	if m.Timestamp > 0 {
		at = time.Unix(0, int64(m.Timestamp*1e9))
	}
	p := filepath.Join(s.dir, fmt.Sprintf("f%06d.jpg", len(s.frames)))
	if err := safefile.Create(p, jpeg, 0o600); err != nil {
		s.err = err
		return
	}
	s.frames = append(s.frames, Frame{Path: p, At: at, ts: m.Timestamp * 1000, offsetTop: m.OffsetTop, scale: m.PageScaleFactor, width: m.DeviceWidth, masked: masked})
}

// Recording captures a tab's screencast frames into a directory.
type Recording struct {
	b      *Browser
	tab    *Tab
	sink   *frameSink
	fields *fieldPoller // nil when frames are not masked
}

// StartRecording streams the tab's frames (JPEG, at most maxWidth wide) into
// dir until Stop. At most maxFrames are kept. With mask, the page's form
// fields are painted over on every frame.
func (b *Browser) StartRecording(ctx context.Context, tabID, dir string, maxWidth, maxFrames int, mask bool) (*Recording, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	sink := &frameSink{dir: dir, max: maxFrames}
	b.mu.Lock()
	if tab.frames != nil || tab.live != nil {
		b.mu.Unlock()
		return nil, fmt.Errorf("tab %s is already being recorded or watched", tab.ID)
	}
	tab.frames = sink
	b.mu.Unlock()
	if err := b.call(ctx, tab, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 70, "maxWidth": maxWidth, "maxHeight": maxWidth, "everyNthFrame": 1}, nil); err != nil {
		b.mu.Lock()
		tab.frames = nil
		b.mu.Unlock()
		return nil, err
	}
	r := &Recording{b: b, tab: tab, sink: sink}
	if mask {
		r.fields = b.pollFields(tab)
	}
	return r, nil
}

// Stop ends the screencast and returns the frames in order.
func (r *Recording) Stop(ctx context.Context) ([]Frame, error) { return r.stop(ctx, true) }

// StopUnresponsive is Stop for a page that answers no commands Chromium
// routes to its renderer, such as one whose page load is held: it takes no
// last measurement of the form fields, which would only wait out its
// timeout, so frames after the last measurement are painted over whole.
func (r *Recording) StopUnresponsive(ctx context.Context) ([]Frame, error) {
	return r.stop(ctx, false)
}

func (r *Recording) stop(ctx context.Context, measure bool) ([]Frame, error) {
	_ = r.b.call(ctx, r.tab, "Page.stopScreencast", nil, nil)
	r.b.mu.Lock()
	r.tab.frames = nil
	r.b.mu.Unlock()
	r.sink.mu.Lock()
	frames, err := append([]Frame(nil), r.sink.frames...), r.sink.err
	r.sink.mu.Unlock()
	if r.fields != nil {
		r.fields.finish(ctx, r.b, r.tab, measure)
		if merr := r.fields.maskFrames(frames, readFrame); merr != nil {
			return nil, merr
		}
	}
	return frames, err
}

// Mark adds a frame with the tab's current look: the screencast only sends
// frames when something changes, so a still page would otherwise have none.
func (r *Recording) Mark(ctx context.Context) error {
	img, err := r.b.screenshot(ctx, r.tab, ScreenshotOptions{Format: "jpeg", Quality: 70, Mask: r.fields != nil})
	if err != nil {
		return err
	}
	r.sink.add(img, frameMeta{}, true)
	return nil
}
