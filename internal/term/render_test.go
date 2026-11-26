// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

// testImage is a deterministic pattern: a gradient with a solid block.
func testImage(w, h int) *RGB {
	m := NewRGB(w, h)
	for y := range h {
		for x := range w {
			i := (y*w + x) * 3
			m.Pix[i], m.Pix[i+1], m.Pix[i+2] = byte(x*255/max(1, w-1)), byte(y*255/max(1, h-1)), 128
			if x >= w/4 && x < w/2 && y >= h/4 && y < h/2 {
				m.Pix[i], m.Pix[i+1], m.Pix[i+2] = 220, 30, 30
			}
		}
	}
	return m
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the golden file (%d bytes, want %d); run go test ./internal/term -update after checking the change", name, len(got), len(want))
	}
}

func TestRenderersMatchGoldenOutput(t *testing.T) {
	p := Placement{Col: 2, Row: 1, Cols: 4, Rows: 4, CellW: 4, CellH: 6}
	for _, name := range []string{RendererKitty, RendererITerm, RendererSixel, RendererBlocks, RendererBlocks256} {
		t.Run(name, func(t *testing.T) {
			q := 80
			r := NewRenderer(name, false, &q)
			w, h := r.Samples(p, 1)
			var out bytes.Buffer
			if err := r.Draw(&out, testImage(w, h), p, true); err != nil {
				t.Fatal(err)
			}
			golden(t, name+".golden", out.Bytes())
		})
	}
}

func TestKittyOutputDecodesToTheFrame(t *testing.T) {
	p := Placement{Col: 3, Row: 1, Cols: 10, Rows: 7, CellW: 8, CellH: 16}
	r := NewRenderer(RendererKitty, false, nil)
	w, h := r.Samples(p, 1)
	img := testImage(w, h)
	var out bytes.Buffer
	if err := r.Draw(&out, img, p, true); err != nil {
		t.Fatal(err)
	}
	images, err := decodeKitty(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 3 {
		t.Fatalf("got %d stripes, want 3 for 7 rows in stripes of %d", len(images), stripeRows)
	}
	var rebuilt []byte
	rows := 0
	for i := range 3 {
		s := images[kittyImageBase+i]
		if s.Col != p.Col || s.Row != p.Row+i*stripeRows || s.Cols != p.Cols {
			t.Fatalf("stripe %d placed at %d,%d over %d cols", i, s.Col, s.Row, s.Cols)
		}
		rebuilt = append(rebuilt, s.Pix...)
		rows += s.Rows
	}
	if rows != p.Rows || !bytes.Equal(rebuilt, img.Pix) {
		t.Fatal("decoded stripes do not reassemble the frame")
	}
}

func TestStripesRedrawOnlyDamage(t *testing.T) {
	p := Placement{Col: 0, Row: 1, Cols: 10, Rows: 9, CellW: 8, CellH: 16}
	r := NewRenderer(RendererKitty, false, nil)
	w, h := r.Samples(p, 1)
	img := testImage(w, h)
	var out bytes.Buffer
	if err := r.Draw(&out, img, p, true); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := r.Draw(&out, img, p, false); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("an unchanged frame wrote %d bytes", out.Len())
	}
	changed := &RGB{W: img.W, H: img.H, Pix: append([]byte(nil), img.Pix...)}
	y := 5 * p.CellH // inside the second stripe (rows 3-5)
	changed.Pix[(y*img.W+3)*3] ^= 0xff
	if err := r.Draw(&out, changed, p, false); err != nil {
		t.Fatal(err)
	}
	images, err := decodeKitty(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || images[kittyImageBase+1].Pix == nil {
		t.Fatalf("redrew stripes %v, want only stripe 1", keys(images))
	}
	out.Reset()
	if err := r.Clear(&out); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "a=d,d=I"); n != 3 {
		t.Fatalf("clear deleted %d images, want 3", n)
	}
}

func TestKittyInTmuxUsesPlaceholders(t *testing.T) {
	p := Placement{Col: 2, Row: 1, Cols: 5, Rows: 3, CellW: 8, CellH: 16}
	r := NewRenderer(RendererKitty, true, nil)
	w, h := r.Samples(p, 1)
	var out bytes.Buffer
	if err := r.Draw(&out, testImage(w, h), p, true); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "\x1bPtmux;\x1b\x1b_Ga=T,U=1,") || strings.Contains(s, "p=1") {
		t.Fatalf("not a virtual placement through passthrough: %q", s[:80])
	}
	id := kittyImageBase
	if !strings.Contains(s, fmt.Sprintf("\x1b[38;2;0;%d;%dm", id>>8, id&0xff)) {
		t.Fatal("placeholder color does not carry the image id")
	}
	if n := strings.Count(s, placeholder); n != p.Cols*p.Rows {
		t.Fatalf("%d placeholder cells, want %d", n, p.Cols*p.Rows)
	}
	if !strings.Contains(s, "\x1b[4;3H"+placeholder+rowDiacritics[2]+rowDiacritics[0]) {
		t.Fatal("third row does not start with its row diacritic")
	}
}

func TestAlignedCellKeepsAspect(t *testing.T) {
	for _, c := range []struct {
		w, h   int
		scale  float64
		cw, ch int
	}{{10, 20, 0.8, 8, 16}, {9, 18, 0.65, 6, 12}, {8, 17, 0.5, 8, 17}, {12, 24, 1, 12, 24}} {
		if cw, ch := alignedCell(c.w, c.h, c.scale); cw != c.cw || ch != c.ch || cw*c.h != ch*c.w {
			t.Errorf("alignedCell(%d,%d,%v) = %d,%d, want %d,%d", c.w, c.h, c.scale, cw, ch, c.cw, c.ch)
		}
	}
}

func keys(m map[int]kittyImage) []int {
	var k []int
	for id := range m {
		k = append(k, id)
	}
	return k
}

func TestSixelDecodesToTheQuantizedFrame(t *testing.T) {
	img := testImage(37, 23) // height not a multiple of 6
	w, h, pix, err := decodeSixel(EncodeSixel(img))
	if err != nil {
		t.Fatal(err)
	}
	if w != img.W || h != img.H {
		t.Fatalf("size %dx%d, want %dx%d", w, h, img.W, img.H)
	}
	for y := range h {
		for x := range w {
			r, g, b := img.At(x, y)
			wr, wg, wb := sixelRGB(sixelIndex(r, g, b, x, y))
			if got := pix[y*w+x]; got != [3]int{wr, wg, wb} {
				t.Fatalf("pixel %d,%d is %v, want %v", x, y, got, [3]int{wr, wg, wb})
			}
		}
	}
	// A solid block quantizes close to its color: dithering stays within a step.
	r, g, b := sixelRGB(sixelIndex(220, 30, 30, 0, 0))
	if r < 70 || g > 30 || b > 30 {
		t.Fatalf("red maps to %d,%d,%d percent", r, g, b)
	}
}

func TestBlocksRedrawOnlyChangedCells(t *testing.T) {
	p := Placement{Col: 1, Row: 1, Cols: 6, Rows: 3, CellW: 8, CellH: 16}
	r := NewRenderer(RendererBlocks, false, nil)
	w, h := r.Samples(p, 1)
	if w != 6 || h != 6 {
		t.Fatalf("blocks sample %dx%d, want two pixels per cell", w, h)
	}
	img := testImage(w, h)
	var out bytes.Buffer
	if err := r.Draw(&out, img, p, true); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "\u2580") + strings.Count(out.String(), " "); n != 18 {
		t.Fatalf("drew %d cells, want 18", n)
	}
	out.Reset()
	img.Pix[((2*w)+4)*3+1] ^= 0xff // row 1, column 4: one cell
	if err := r.Draw(&out, img, p, false); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "\x1b[3;6H") || strings.Count(out.String(), "H") != 1 {
		t.Fatalf("damage redraw %q, want a single cell at row 3, column 6", out.String())
	}
}

func TestScaleAveragesAndRepeats(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for x := range 4 {
		for y := range 2 {
			v := uint8(0)
			if x%2 == 1 {
				v = 200
			}
			src.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	down := Scale(src, 2, 1)
	if r, _, _ := down.At(0, 0); r != 100 {
		t.Fatalf("average of 0 and 200 is %d", r)
	}
	up := Scale(src, 8, 4)
	if r, _, _ := up.At(2, 3); r != 200 {
		t.Fatalf("enlarged pixel is %d, want 200", r)
	}
}

func TestXterm256(t *testing.T) {
	for _, c := range []struct {
		r, g, b byte
		want    int
	}{{0, 0, 0, 16}, {255, 255, 255, 231}, {255, 0, 0, 196}, {128, 128, 128, 244}} {
		if got := xterm256(c.r, c.g, c.b); got != c.want {
			t.Errorf("xterm256(%d,%d,%d) = %d, want %d", c.r, c.g, c.b, got, c.want)
		}
	}
}
