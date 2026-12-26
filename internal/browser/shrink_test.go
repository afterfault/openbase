// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestShrink(t *testing.T) {
	// Vertical black and white stripes, 1 px each, with a red right half.
	src := image.NewRGBA(image.Rect(0, 0, 1920, 90))
	for y := range 90 {
		for x := range 1920 {
			c := color.RGBA{A: 255}
			switch {
			case x >= 960:
				c.R = 255
			case x%2 == 0:
				c = color.RGBA{R: 255, G: 255, B: 255, A: 255}
			}
			src.SetRGBA(x, y, c)
		}
	}
	var asPNG, asJPEG bytes.Buffer
	if err := png.Encode(&asPNG, src); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&asJPEG, src, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	for format, in := range map[string][]byte{"png": asPNG.Bytes(), "jpeg": asJPEG.Bytes()} {
		out, err := Shrink(in, 960, 90)
		if err != nil {
			t.Fatal(err)
		}
		got, f, err := image.Decode(bytes.NewReader(out))
		if err != nil || f != format {
			t.Fatalf("%s came back as %s, %v", format, f, err)
		}
		if s := got.Bounds().Size(); s != image.Pt(960, 45) {
			t.Fatalf("%s: %v", format, s)
		}
		// Each pair of stripes averages to grey; red stays red.
		near := func(x int, want color.RGBA) {
			t.Helper()
			c := color.RGBAModel.Convert(got.At(x, 20)).(color.RGBA)
			for _, d := range []int{int(c.R) - int(want.R), int(c.G) - int(want.G), int(c.B) - int(want.B)} {
				if d < -12 || d > 12 {
					t.Errorf("%s: pixel %d is %v, want about %v", format, x, c, want)
					return
				}
			}
		}
		near(200, color.RGBA{R: 128, G: 128, B: 128})
		near(800, color.RGBA{R: 255})
		// Narrow enough already: the same bytes.
		if same, err := Shrink(in, 1920, 90); err != nil || !bytes.Equal(same, in) {
			t.Errorf("%s: a narrow image was changed (%v)", format, err)
		}
	}
	if _, err := Shrink([]byte("not an image"), 960, 90); err == nil {
		t.Error("no error for bytes that are no image")
	}
}

// The shares of every output pixel add up to one, for any two sizes.
func TestSpans(t *testing.T) {
	for _, c := range [][2]int{{1920, 1280}, {1281, 1280}, {937, 625}, {7, 3}, {5, 5}, {3000, 1}} {
		for i, s := range spans(c[0], c[1]) {
			var sum float32
			for _, v := range s.shares {
				sum += v
			}
			if sum < 0.999 || sum > 1.001 || s.first+len(s.shares) > c[0] {
				t.Fatalf("%v: pixel %d covers %+v (sum %f)", c, i, s, sum)
			}
		}
	}
}

func BenchmarkShrinkViewport(b *testing.B) {
	var in bytes.Buffer
	if err := jpeg.Encode(&in, image.NewRGBA(image.Rect(0, 0, 1920, 937)), nil); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := Shrink(in.Bytes(), ShotWidth, 70); err != nil {
			b.Fatal(err)
		}
	}
}
