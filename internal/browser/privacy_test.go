// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/privacy"
)

func testJPEG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Frames with no field report around them are painted over whole, the same
// as masking each one on its own; a frame masked when taken is kept.
func TestMaskFramesCoversUnmeasured(t *testing.T) {
	dir := t.TempDir()
	imgs := [][]byte{
		testJPEG(t, 64, 40, color.RGBA{200, 10, 10, 255}),
		testJPEG(t, 64, 40, color.RGBA{10, 200, 10, 255}),
		testJPEG(t, 32, 20, color.RGBA{10, 10, 200, 255}),
		testJPEG(t, 64, 40, color.RGBA{90, 90, 90, 255}),
	}
	frames := make([]Frame, len(imgs))
	for i, b := range imgs {
		p := filepath.Join(dir, string(rune('a'+i))+".jpg")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		frames[i] = Frame{Path: p, ts: float64(i), width: 64, scale: 1, masked: i == 3}
	}
	p := &fieldPoller{}
	if err := p.maskFrames(frames, readFrame); err != nil {
		t.Fatal(err)
	}
	for i, f := range frames {
		got, err := os.ReadFile(f.Path)
		if err != nil {
			t.Fatal(err)
		}
		want := imgs[i]
		if !f.masked {
			if want, err = privacy.Mask(imgs[i], 1, whole); err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(got, want) {
			t.Errorf("frame %d: not painted over as masking it alone does", i)
		}
	}
}

// finish ends a measurement in flight rather than waiting it out, and takes
// no last one when told not to (a page whose load is held answers none).
func TestFieldPollerFinishCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &fieldPoller{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		select { // a measurement the page never answers
		case <-ctx.Done():
		case <-time.After(time.Minute):
		}
	}()
	start := time.Now()
	p.finish(context.Background(), nil, nil, false) // a nil browser: measuring would panic
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("finish waited %s for a measurement in flight", took)
	}
}
