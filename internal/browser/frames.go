// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/safefile"
)

// Frame is one screencast image written to disk.
type Frame struct {
	Path string
	At   time.Time
}

type frameSink struct {
	mu     sync.Mutex
	dir    string
	frames []Frame
	max    int
	err    error
}

func (s *frameSink) add(jpeg []byte, ts float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil || len(s.frames) >= s.max {
		return
	}
	at := time.Now()
	if ts > 0 {
		at = time.Unix(0, int64(ts*1e9))
	}
	p := filepath.Join(s.dir, fmt.Sprintf("f%06d.jpg", len(s.frames)))
	if err := safefile.Create(p, jpeg, 0o600); err != nil {
		s.err = err
		return
	}
	s.frames = append(s.frames, Frame{p, at})
}

// Recording captures a tab's screencast frames into a directory.
type Recording struct {
	b    *Browser
	tab  *Tab
	sink *frameSink
}

// StartRecording streams the tab's frames (JPEG, at most maxWidth wide) into
// dir until Stop. At most maxFrames are kept.
func (b *Browser) StartRecording(ctx context.Context, tabID, dir string, maxWidth, maxFrames int) (*Recording, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	sink := &frameSink{dir: dir, max: maxFrames}
	b.mu.Lock()
	if tab.frames != nil {
		b.mu.Unlock()
		return nil, fmt.Errorf("tab %s is already being recorded", tab.ID)
	}
	tab.frames = sink
	b.mu.Unlock()
	if err := b.call(ctx, tab, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 70, "maxWidth": maxWidth, "maxHeight": maxWidth, "everyNthFrame": 1}, nil); err != nil {
		b.mu.Lock()
		tab.frames = nil
		b.mu.Unlock()
		return nil, err
	}
	return &Recording{b, tab, sink}, nil
}

// Stop ends the screencast and returns the frames in order.
func (r *Recording) Stop(ctx context.Context) ([]Frame, error) {
	_ = r.b.call(ctx, r.tab, "Page.stopScreencast", nil, nil)
	r.b.mu.Lock()
	r.tab.frames = nil
	r.b.mu.Unlock()
	r.sink.mu.Lock()
	defer r.sink.mu.Unlock()
	return append([]Frame(nil), r.sink.frames...), r.sink.err
}

// Mark adds a frame with the tab's current look: the screencast only sends
// frames when something changes, so a still page would otherwise have none.
func (r *Recording) Mark(ctx context.Context) error {
	img, err := r.b.screenshot(ctx, r.tab, ScreenshotOptions{Format: "jpeg", Quality: 70})
	if err != nil {
		return err
	}
	r.sink.add(img, 0)
	return nil
}
