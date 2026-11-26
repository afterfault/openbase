// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"hash/fnv"
	"image"
	"image/draw"
	"io"
	"math"
)

// RGB is a packed 8-bit RGB image.
type RGB struct {
	W, H int
	Pix  []byte
}

// NewRGB allocates a black image.
func NewRGB(w, h int) *RGB { return &RGB{W: w, H: h, Pix: make([]byte, w*h*3)} }

// At returns the pixel at x, y.
func (m *RGB) At(x, y int) (r, g, b byte) {
	i := (y*m.W + x) * 3
	return m.Pix[i], m.Pix[i+1], m.Pix[i+2]
}

// Sub copies rows y0..y1 into a new image.
func (m *RGB) Sub(y0, y1 int) *RGB {
	out := &RGB{W: m.W, H: y1 - y0}
	out.Pix = m.Pix[y0*m.W*3 : y1*m.W*3]
	return out
}

// Image converts to the standard library's RGBA, for encoders.
func (m *RGB) Image() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, m.W, m.H))
	for i, j := 0, 0; i < len(m.Pix); i, j = i+3, j+4 {
		img.Pix[j], img.Pix[j+1], img.Pix[j+2], img.Pix[j+3] = m.Pix[i], m.Pix[i+1], m.Pix[i+2], 255
	}
	return img
}

// Scale resamples src to w x h with an area average, which keeps text legible
// when shrinking and repeats pixels when enlarging.
func Scale(src image.Image, w, h int) *RGB {
	b := src.Bounds()
	rgba, ok := src.(*image.RGBA)
	if !ok || b.Min != (image.Point{}) {
		rgba = image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(rgba, rgba.Bounds(), src, b.Min, draw.Src)
	}
	sw, sh := rgba.Bounds().Dx(), rgba.Bounds().Dy()
	out := NewRGB(w, h)
	if sw == 0 || sh == 0 || w == 0 || h == 0 {
		return out
	}
	xs := make([][2]int, w)
	for x := range w {
		x0 := x * sw / w
		x1 := max((x+1)*sw/w, x0+1)
		xs[x] = [2]int{x0, x1}
	}
	for y := range h {
		y0 := y * sh / h
		y1 := max((y+1)*sh/h, y0+1)
		for x := range w {
			var r, g, bl, n int
			for sy := y0; sy < y1; sy++ {
				row := rgba.Pix[sy*rgba.Stride:]
				for sx := xs[x][0]; sx < xs[x][1]; sx++ {
					p := row[sx*4:]
					r += int(p[0])
					g += int(p[1])
					bl += int(p[2])
					n++
				}
			}
			i := (y*w + x) * 3
			out.Pix[i], out.Pix[i+1], out.Pix[i+2] = byte(r/n), byte(g/n), byte(bl/n) //nolint:gosec // averages of bytes
		}
	}
	return out
}

// Placement is where a frame goes on screen, in cells.
type Placement struct {
	Col, Row   int // 0-based top-left cell of the image
	Cols, Rows int // cells the image covers
	CellW      int // pixels per cell, as the terminal reported them
	CellH      int
}

// Renderer draws frames with one terminal graphics protocol.
type Renderer interface {
	Name() string
	// Samples is the pixel size the renderer wants for a placement at the
	// given resolution scale (1 = the terminal's own pixels).
	Samples(p Placement, scale float64) (w, h int)
	// Draw writes the parts of img that changed since the last call; full
	// forces a complete redraw.
	Draw(w io.Writer, img *RGB, p Placement, full bool) error
	// Clear removes everything the renderer drew.
	Clear(w io.Writer) error
}

// NewRenderer returns the renderer with the given name.
func NewRenderer(name string, tmux bool, quality *int) Renderer {
	switch name {
	case RendererKitty:
		return &stripes{name: name, enc: kittyStrip{tmux: tmux}, aligned: tmux}
	case RendererITerm:
		return &stripes{name: name, enc: itermStrip{tmux: tmux, quality: quality}}
	case RendererSixel:
		return &stripes{name: name, enc: sixelStrip{}, exact: true}
	case RendererBlocks256:
		return &blocks{palette256: true}
	}
	return &blocks{}
}

// stripeRows is the height of one damage stripe in cells. Smaller stripes
// resend less after a small change; larger ones compress better.
const stripeRows = 3

// stripEncoder writes one horizontal stripe at a cell position.
type stripEncoder interface {
	encode(w io.Writer, img *RGB, index, col, row, cols, rows int) error
	clear(w io.Writer, count int) error
}

// stripes splits frames into horizontal stripes and resends only those whose
// pixels changed: damage-only redraw for the image protocols.
type stripes struct {
	name  string
	enc   stripEncoder
	exact bool // the protocol cannot scale, so pixels must match cells
	// aligned gives every cell the same whole number of pixels in the cell's
	// own aspect ratio, for placements the terminal fits rather than stretches.
	aligned bool
	prev    []uint64
	place   Placement
}

func (s *stripes) Name() string { return s.name }

func (s *stripes) Samples(p Placement, scale float64) (int, int) {
	if s.exact || scale <= 0 || scale > 1 {
		scale = 1
	}
	if s.aligned {
		cw, ch := alignedCell(p.CellW, p.CellH, scale)
		return p.Cols * cw, p.Rows * ch
	}
	return max(1, int(float64(p.Cols*p.CellW)*scale)), max(1, int(float64(p.Rows*p.CellH)*scale))
}

// alignedCell scales a cell to whole pixels while keeping its exact aspect
// ratio: a multiple of the cell's reduced width:height.
func alignedCell(w, h int, scale float64) (int, int) {
	w, h = max(1, w), max(1, h)
	g := gcd(w, h)
	k := max(1, int(math.Round(scale*float64(g))))
	return k * w / g, k * h / g
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func (s *stripes) Draw(w io.Writer, img *RGB, p Placement, full bool) error {
	n := (p.Rows + stripeRows - 1) / stripeRows
	if full || p != s.place || len(s.prev) != n {
		if len(s.prev) > n {
			if err := s.enc.clear(w, len(s.prev)); err != nil {
				return err
			}
		}
		s.prev = make([]uint64, n)
		s.place = p
	}
	for i := range n {
		r0 := i * stripeRows
		rows := min(stripeRows, p.Rows-r0)
		y0 := r0 * img.H / p.Rows
		y1 := (r0 + rows) * img.H / p.Rows
		if y1 <= y0 {
			continue
		}
		part := img.Sub(y0, y1)
		h := fnv.New64a()
		_, _ = h.Write(part.Pix)
		sum := h.Sum64() | 1
		if s.prev[i] == sum {
			continue
		}
		s.prev[i] = sum
		if err := s.enc.encode(w, part, i, p.Col, p.Row+r0, p.Cols, rows); err != nil {
			return err
		}
	}
	return nil
}

func (s *stripes) Clear(w io.Writer) error {
	n := len(s.prev)
	s.prev = nil
	return s.enc.clear(w, n)
}
