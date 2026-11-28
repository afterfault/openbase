// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package visual compares screenshots pixel by pixel.
package visual

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
)

// Result is a comparison of two images.
type Result struct {
	Width, Height int     // the compared area: the larger of both sizes
	DiffPixels    int     // pixels that differ by more than the tolerance
	Ratio         float64 // DiffPixels / (Width*Height)
	SizeChanged   bool
	Bounds        image.Rectangle // smallest box holding every differing pixel
}

// Compare diffs a against b. A pixel differs when any channel differs by more
// than tolerance (0-255). Pixels outside one image's bounds always differ. The
// diff image shows b faded to grey with differing pixels in red.
func Compare(a, b image.Image, tolerance uint8) (Result, *image.RGBA) {
	ab, bb := a.Bounds(), b.Bounds()
	w, h := max(ab.Dx(), bb.Dx()), max(ab.Dy(), bb.Dy())
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	res := Result{Width: w, Height: h, SizeChanged: ab.Size() != bb.Size()}
	minX, minY, maxX, maxY := w, h, -1, -1
	tol := uint32(tolerance) * 257
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			inA := x < ab.Dx() && y < ab.Dy()
			inB := x < bb.Dx() && y < bb.Dy()
			var differs bool
			var grey uint8 = 255
			if inB {
				pb := b.At(bb.Min.X+x, bb.Min.Y+y)
				grey = color.GrayModel.Convert(pb).(color.Gray).Y/3 + 170
				r, g, bl, _ := pb.RGBA()
				if inA {
					r2, g2, b2, _ := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
					differs = absDiff(r, r2) > tol || absDiff(g, g2) > tol || absDiff(bl, b2) > tol
				} else {
					differs = true
				}
			} else {
				differs = true
			}
			if differs {
				res.DiffPixels++
				out.SetRGBA(x, y, color.RGBA{230, 30, 40, 255})
				minX, minY, maxX, maxY = min(minX, x), min(minY, y), max(maxX, x), max(maxY, y)
			} else {
				out.SetRGBA(x, y, color.RGBA{grey, grey, grey, 255})
			}
		}
	}
	if w*h > 0 {
		res.Ratio = float64(res.DiffPixels) / float64(w*h)
	}
	if maxX >= 0 {
		res.Bounds = image.Rect(minX, minY, maxX+1, maxY+1)
	}
	return res, out
}

func absDiff(a, b uint32) uint32 {
	if a > b {
		return a - b
	}
	return b - a
}

// ComparePNG decodes two PNGs, compares them and encodes the diff image.
func ComparePNG(baseline, current []byte, tolerance uint8) (Result, []byte, error) {
	a, err := png.Decode(bytes.NewReader(baseline))
	if err != nil {
		return Result{}, nil, fmt.Errorf("decode baseline: %w", err)
	}
	b, err := png.Decode(bytes.NewReader(current))
	if err != nil {
		return Result{}, nil, fmt.Errorf("decode screenshot: %w", err)
	}
	res, diff := Compare(a, b, tolerance)
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, diff); err != nil {
		return res, nil, err
	}
	return res, buf.Bytes(), nil
}

// Size returns a PNG's dimensions without decoding pixels.
func Size(data []byte) (int, int, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	return cfg.Width, cfg.Height, err
}
