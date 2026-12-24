// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
)

// ShotWidth is the widest image a screenshot call hands an agent. A model
// pays for an image by its area, on every turn after it: a 1920 px wide
// viewport costs more than twice what it costs at 1280 px, where its text
// can still be read.
const ShotWidth = 1280

// Shrink scales a JPEG or PNG image down to at most width pixels wide,
// keeping its proportions. A narrower image comes back as it is. quality is
// the JPEG quality (1 to 100).
func Shrink(img []byte, width, quality int) ([]byte, error) {
	c, format, err := image.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		return nil, fmt.Errorf("read screenshot: %w", err)
	}
	if c.Width <= width {
		return img, nil
	}
	src, _, err := image.Decode(bytes.NewReader(img))
	if err != nil {
		return nil, fmt.Errorf("read screenshot: %w", err)
	}
	dst := scaleDown(src, width, max(1, (c.Height*width+c.Width/2)/c.Width))
	var out bytes.Buffer
	if format == "png" {
		err = png.Encode(&out, dst)
	} else {
		err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality})
	}
	if err != nil {
		return nil, fmt.Errorf("write screenshot: %w", err)
	}
	return out.Bytes(), nil
}

// ImageWidth is the width in pixels of a JPEG or PNG image, 0 for anything else.
func ImageWidth(img []byte) int {
	c, _, err := image.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		return 0
	}
	return c.Width
}

// span is the source pixels one output pixel covers along an axis: from
// first on, each with its share. The shares add up to 1.
type span struct {
	first  int
	shares []float32
}

func spans(from, to int) []span {
	out := make([]span, to)
	step := float64(from) / float64(to)
	for i := range out {
		lo, hi := float64(i)*step, float64(i+1)*step
		s := span{first: int(lo)}
		for p := s.first; p < from && float64(p) < hi-1e-9; p++ {
			s.shares = append(s.shares, float32((min(hi, float64(p+1))-max(lo, float64(p)))/step))
		}
		out[i] = s
	}
	return out
}

// scaleDown averages the source pixels under each output pixel, which keeps
// small text legible where picking the nearest pixel breaks it up.
func scaleDown(src image.Image, w, h int) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	cols, rows := spans(b.Dx(), w), spans(b.Dy(), h)
	// Each source row is scaled across once, then added to its output rows.
	row := image.NewRGBA(image.Rect(0, 0, b.Dx(), 1))
	line := make([]float32, 4*w)
	sum := make([]float32, 4*w)
	have := -1
	for y, r := range rows {
		clear(sum)
		for k, share := range r.shares {
			if sy := r.first + k; sy != have {
				scaleRow(src, b.Min.Y+sy, row, cols, line)
				have = sy
			}
			for i, v := range line {
				sum[i] += v * share
			}
		}
		out := dst.Pix[y*dst.Stride:]
		for i, v := range sum {
			out[i] = uint8(min(v+0.5, 255))
		}
	}
	return dst
}

// scaleRow scales one source row across. row is a one-pixel-high buffer as
// wide as the source: image/draw converts a decoded JPEG row into it fast.
func scaleRow(src image.Image, y int, row *image.RGBA, cols []span, line []float32) {
	draw.Draw(row, row.Rect, src, image.Pt(src.Bounds().Min.X, y), draw.Src)
	for i, c := range cols {
		var r, g, b, a float32
		px := row.Pix[4*c.first:]
		for k, share := range c.shares {
			p := px[4*k : 4*k+4 : 4*k+4]
			r += float32(p[0]) * share
			g += float32(p[1]) * share
			b += float32(p[2]) * share
			a += float32(p[3]) * share
		}
		out := line[4*i : 4*i+4 : 4*i+4]
		out[0], out[1], out[2], out[3] = r, g, b, a
	}
}
