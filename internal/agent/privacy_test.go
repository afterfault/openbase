// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/privacy"
)

func whiteFrame(t *testing.T, w, h int) string {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range m.Pix {
		m.Pix[i] = 0xff
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func pixelGrey(t *testing.T, data string, x, y int) bool {
	t.Helper()
	b, _ := base64.StdEncoding.DecodeString(data)
	m, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r, _, _, _ := m.At(x, y).RGBA()
	return r>>8 < 0xa0
}

// TestFramesWaitForFieldReports checks that a screencast frame is stored only
// once the page reported its fields before and after it, with the fields
// painted over, and is dropped otherwise.
func TestFramesWaitForFieldReports(t *testing.T) {
	now := time.Now()
	field := privacy.Fields{W: 100, H: 100, C: true, R: [][4]float64{{10, 10, 20, 10}}}
	frame := func(ts float64) heldFrame {
		return heldFrame{ts: ts, width: 100, pageScale: 1, data: whiteFrame(t, 100, 100), at: now}
	}
	t.Run("no report before the frame", func(t *testing.T) {
		var p pageFields
		p.hold(frame(1000))
		f := field
		f.T = 1100
		p.report(f)
		if got := p.ready(now); len(got) != 0 {
			t.Fatal("a frame with no report before it was stored")
		}
	})
	t.Run("masked between two reports", func(t *testing.T) {
		var p pageFields
		f := field
		f.T = 900
		p.report(f)
		p.hold(frame(1000))
		if got := p.ready(now); len(got) != 0 {
			t.Fatal("a frame was stored before the report after it")
		}
		f.T = 1100
		p.report(f)
		got := p.ready(now)
		if len(got) != 1 {
			t.Fatalf("%d frames", len(got))
		}
		if !pixelGrey(t, got[0].data, 20, 15) || pixelGrey(t, got[0].data, 60, 60) {
			t.Fatal("the field is not masked, or more than the field is")
		}
	})
	t.Run("no report after the frame", func(t *testing.T) {
		var p pageFields
		f := field
		f.T = 900
		p.report(f)
		p.hold(frame(1000))
		if got := p.ready(now.Add(frameHold + time.Second)); len(got) != 0 || len(p.held) != 0 {
			t.Fatal("a frame that never got a later report was stored or kept")
		}
	})
	t.Run("pinch zoom", func(t *testing.T) {
		var p pageFields
		f := field
		f.T = 900
		p.report(f)
		h := frame(1000)
		h.pageScale = 2
		p.hold(h)
		f.T = 1100
		p.report(f)
		if got := p.ready(now); len(got) != 0 {
			t.Fatal("a zoomed frame with fields was stored")
		}
	})
	t.Run("held frames are capped", func(t *testing.T) {
		var p pageFields
		for i := range maxHeldFrames * 2 {
			p.hold(frame(float64(i)))
		}
		if len(p.held) != maxHeldFrames {
			t.Fatal(len(p.held))
		}
	})
	if !strictPrivacy("strict") || !strictPrivacy("unknown") || strictPrivacy("") || strictPrivacy("standard") {
		t.Fatal("strictPrivacy")
	}
}
