// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// sharpener decides which frames a live view on a high-density screen gets.
// The screencast copies the browser's surface at the page's own scale, so
// its text is blurred there. While the page moves (sharpMotion frames
// within sharpWindow) the view gets the screencast, for smoothness; any
// other change is answered with a still at twice the scale instead, and so
// is the end of a motion. Guarded by localLive.mu.
type sharpener struct {
	gen    int         // the screencast it follows; a still of an older one is dropped
	recent []time.Time // the latest screencast frames
	base   []byte      // the newest screencast frame
	settle *time.Timer // takes the still once a motion ends
	busy   bool        // a still is being taken, or its own frames may still come
	taken  bool        // the still is taken: only its own frames may still come
	still  int         // counts the stills, for the timer that ends busy
	held   *castFrame  // the newest frame that came while busy
	count  int         // how many did
	moved  bool        // the page moved while busy: the still is out of date
}

type castFrame struct {
	jpeg []byte
	info browser.FrameInfo
}

const (
	sharpWindow = 300 * time.Millisecond
	sharpMotion = 4
	// sharpSettle is how long the page must be still after a motion.
	sharpSettle = 200 * time.Millisecond
	// sharpEcho is how long a still's own screencast frames (at most
	// sharpEchoes of them) may take to arrive on a busy machine. The last
	// one shows the page as it was before the still, and ends the wait.
	sharpEcho   = 250 * time.Millisecond
	sharpEchoes = 2
)

// reset forgets the screencast followed so far and returns the next one's
// generation.
func (s *sharpener) reset() int {
	if s.settle != nil {
		s.settle.Stop()
	}
	*s = sharpener{gen: s.gen + 1}
	return s.gen
}

// wantSharpLocked reports whether someone watches on a screen that shows
// more than the screencast has.
func (v *localLive) wantSharpLocked() bool {
	return v.sharpTo > 0 || (v.pollTo > liveMaxWidth && time.Since(v.polled) < liveIdle)
}

// cast takes a frame of screencast gen. It runs on the browser's event
// loop, so it never waits for the browser.
func (v *localLive) cast(b *browser.Browser, gen int, page string, jpeg []byte, info browser.FrameInfo) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.castLocked(b, gen, page, castFrame{jpeg, info})
}

func (v *localLive) castLocked(b *browser.Browser, gen int, page string, f castFrame) {
	s := &v.sharp
	if gen != s.gen {
		return
	}
	if !v.wantSharpLocked() {
		s.base = f.jpeg
		v.putLocked(page, f.jpeg, f.info)
		return
	}
	if s.busy {
		// Only different pictures count: a screenshot the agent takes makes
		// Chromium send the same one again.
		if !bytes.Equal(f.jpeg, s.base) && (s.held == nil || !bytes.Equal(f.jpeg, s.held.jpeg)) {
			s.count++
		}
		s.held = &f
		if s.count > sharpEchoes {
			s.moved = true
			v.putLocked(page, f.jpeg, f.info)
		}
		if s.taken && (s.moved || bytes.Equal(f.jpeg, s.base)) {
			v.sharpenedLocked(b, gen, page)
		}
		return
	}
	if bytes.Equal(f.jpeg, s.base) {
		return // nothing changed
	}
	s.base = f.jpeg
	now := time.Now()
	s.recent = append(s.recent, now)
	for now.Sub(s.recent[0]) > sharpWindow {
		s.recent = s.recent[1:]
	}
	if len(s.recent) < sharpMotion {
		v.sharpenLocked(b, gen, page, f)
		return
	}
	v.putLocked(page, f.jpeg, f.info)
	if s.settle != nil {
		s.settle.Stop()
	}
	s.settle = time.AfterFunc(sharpSettle, func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if gen == v.sharp.gen && !v.sharp.busy && v.wantSharpLocked() {
			v.sharp.recent = nil
			v.sharpenLocked(b, gen, page, f)
		}
	})
}

// sharpenNowLocked sharpens the picture already shown, for a viewer on a
// high-density screen who joins while the page is still.
func (v *localLive) sharpenNowLocked() {
	if v.b == nil || v.sharp.busy || v.sharp.base == nil || v.page != v.tab {
		return
	}
	v.sharpenLocked(v.b, v.sharp.gen, v.tab, castFrame{v.frame, v.info})
}

// sharpenLocked shows a sharp still of the page in place of f, or f when
// none can be taken.
func (v *localLive) sharpenLocked(b *browser.Browser, gen int, page string, f castFrame) {
	s := &v.sharp
	if s.settle != nil {
		s.settle.Stop()
		s.settle = nil
	}
	s.busy, s.taken, s.held, s.count, s.moved = true, false, nil, 0, false
	s.still++
	n := s.still
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		jpeg, info, err := b.SharpStill(ctx, page, liveSharpWidth)
		cancel()
		if err != nil {
			jpeg, info = f.jpeg, f.info
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		s := &v.sharp
		if gen != s.gen {
			return
		}
		s.taken = true
		if s.moved {
			v.sharpenedLocked(b, gen, page)
			return
		}
		v.putLocked(page, jpeg, info)
		if s.held != nil && bytes.Equal(s.held.jpeg, s.base) {
			v.sharpenedLocked(b, gen, page)
			return
		}
		time.AfterFunc(sharpEcho, func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if s := &v.sharp; gen == s.gen && n == s.still && s.busy {
				v.sharpenedLocked(b, gen, page)
			}
		})
	}()
}

// sharpenedLocked ends the wait for a still's own frames. Its last one shows
// the page as it was before the still; any other is a change that came
// meanwhile.
func (v *localLive) sharpenedLocked(b *browser.Browser, gen int, page string) {
	s := &v.sharp
	held, moved := s.held, s.moved
	s.busy, s.held = false, nil
	if held != nil && (moved || !bytes.Equal(held.jpeg, s.base)) {
		v.castLocked(b, gen, page, *held)
	}
}
