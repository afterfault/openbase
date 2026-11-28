// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package visual

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func encode(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompareIdentical(t *testing.T) {
	a := solid(10, 10, color.RGBA{10, 20, 30, 255})
	res, diff := Compare(a, a, 0)
	if res.DiffPixels != 0 || res.Ratio != 0 || res.SizeChanged || !res.Bounds.Empty() {
		t.Fatalf("identical images differ: %+v", res)
	}
	if diff.Bounds().Dx() != 10 {
		t.Fatal("diff image size")
	}
}

func TestCompareTolerance(t *testing.T) {
	a := solid(4, 4, color.RGBA{100, 100, 100, 255})
	b := solid(4, 4, color.RGBA{108, 100, 100, 255})
	if res, _ := Compare(a, b, 10); res.DiffPixels != 0 {
		t.Fatalf("within tolerance: %+v", res)
	}
	if res, _ := Compare(a, b, 5); res.DiffPixels != 16 {
		t.Fatalf("beyond tolerance: %+v", res)
	}
}

func TestCompareRegionAndDiffImage(t *testing.T) {
	a := solid(20, 10, color.RGBA{255, 255, 255, 255})
	b := solid(20, 10, color.RGBA{255, 255, 255, 255})
	for y := 2; y < 4; y++ {
		for x := 5; x < 8; x++ {
			b.SetRGBA(x, y, color.RGBA{0, 0, 0, 255})
		}
	}
	res, diff := Compare(a, b, 0)
	if res.DiffPixels != 6 || res.Bounds != image.Rect(5, 2, 8, 4) {
		t.Fatalf("got %+v", res)
	}
	if got := diff.RGBAAt(6, 3); got.R != 230 || got.G != 30 {
		t.Fatalf("diff pixel not red: %v", got)
	}
	if got := diff.RGBAAt(0, 0); got.R != got.G || got.R == 230 {
		t.Fatalf("unchanged pixel not grey: %v", got)
	}
}

func TestCompareSizeChange(t *testing.T) {
	a := solid(10, 10, color.RGBA{0, 0, 0, 255})
	b := solid(10, 12, color.RGBA{0, 0, 0, 255})
	res, _ := Compare(a, b, 0)
	if !res.SizeChanged || res.DiffPixels != 20 || res.Height != 12 {
		t.Fatalf("got %+v", res)
	}
}

func TestComparePNG(t *testing.T) {
	a := encode(t, solid(3, 3, color.RGBA{1, 2, 3, 255}))
	b := encode(t, solid(3, 3, color.RGBA{200, 2, 3, 255}))
	res, out, err := ComparePNG(a, b, 0)
	if err != nil || res.DiffPixels != 9 {
		t.Fatalf("got %+v %v", res, err)
	}
	if w, h, err := Size(out); err != nil || w != 3 || h != 3 {
		t.Fatalf("diff png %dx%d %v", w, h, err)
	}
	if _, _, err := ComparePNG([]byte("nope"), b, 0); err == nil {
		t.Fatal("bad baseline accepted")
	}
}
