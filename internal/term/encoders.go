// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"image/jpeg"
	"io"
	"strconv"
)

// kittyChunk is the protocol's maximum payload per escape sequence.
const kittyChunk = 4096

// kittyImageBase numbers this client's images, one per stripe.
const kittyImageBase = 7300

func moveTo(w io.Writer, col, row int) error {
	_, err := fmt.Fprintf(w, "\x1b[%d;%dH", row+1, col+1)
	return err
}

// kittyStrip sends a stripe as zlib-compressed RGB with the kitty graphics
// protocol, replacing the stripe's previous image in place. The image is
// scaled to its cells by the terminal, so lower resolutions save bandwidth.
//
// Inside tmux the image travels through passthrough, but tmux does not move
// the outer terminal's cursor before it, so a direct placement lands in the
// wrong place. There the stripe uses a virtual placement shown by Unicode
// placeholder cells (U+10EEEE, image id in the foreground color), which tmux
// positions like any text.
type kittyStrip struct{ tmux bool }

// placeholder is kitty's Unicode placeholder for virtual placements.
const placeholder = "\U0010EEEE"

// rowDiacritics number the first rows of a placement (kitty's
// rowcolumn-diacritics table); later cells of a row inherit row and column.
var rowDiacritics = []string{"\u0305", "\u030D", "\u030E", "\u0310", "\u0312", "\u033D"}

func (k kittyStrip) encode(w io.Writer, img *RGB, index, col, row, cols, rows int) error {
	var z bytes.Buffer
	zw, err := zlib.NewWriterLevel(&z, zlib.BestSpeed)
	if err != nil {
		return err
	}
	if _, err = zw.Write(img.Pix); err != nil {
		return err
	}
	if err = zw.Close(); err != nil {
		return err
	}
	payload := base64.StdEncoding.EncodeToString(z.Bytes())
	if err = moveTo(w, col, row); err != nil {
		return err
	}
	for i := 0; i < len(payload) || i == 0; i += kittyChunk {
		end := min(i+kittyChunk, len(payload))
		more := 0
		if end < len(payload) {
			more = 1
		}
		var seq string
		switch {
		case i == 0 && k.tmux:
			seq = fmt.Sprintf("\x1b_Ga=T,U=1,f=24,o=z,s=%d,v=%d,i=%d,c=%d,r=%d,q=2,m=%d;%s\x1b\\", img.W, img.H, kittyImageBase+index, cols, rows, more, payload[i:end])
		case i == 0:
			seq = fmt.Sprintf("\x1b_Ga=T,f=24,o=z,s=%d,v=%d,i=%d,p=1,c=%d,r=%d,C=1,q=2,m=%d;%s\x1b\\", img.W, img.H, kittyImageBase+index, cols, rows, more, payload[i:end])
		default:
			seq = fmt.Sprintf("\x1b_Gm=%d;%s\x1b\\", more, payload[i:end])
		}
		if _, err = io.WriteString(w, passthrough(seq, k.tmux)); err != nil {
			return err
		}
	}
	if k.tmux {
		return placeholders(w, kittyImageBase+index, col, row, cols, rows)
	}
	return nil
}

// placeholders writes the cells that show a virtual placement.
func placeholders(w io.Writer, id, col, row, cols, rows int) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "\x1b[38;2;%d;%d;%dm", id>>16&0xff, id>>8&0xff, id&0xff)
	for r := range min(rows, len(rowDiacritics)) {
		fmt.Fprintf(&b, "\x1b[%d;%dH%s%s%s", row+r+1, col+1, placeholder, rowDiacritics[r], rowDiacritics[0])
		for range cols - 1 {
			b.WriteString(placeholder)
		}
	}
	b.WriteString("\x1b[39m")
	_, err := w.Write(b.Bytes())
	return err
}

func (k kittyStrip) clear(w io.Writer, count int) error {
	for i := range count {
		if _, err := io.WriteString(w, passthrough(fmt.Sprintf("\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", kittyImageBase+i), k.tmux)); err != nil {
			return err
		}
	}
	return nil
}

// itermStrip sends a stripe as a JPEG with iTerm2's inline image protocol,
// which iTerm2 and WezTerm scale to the given cells.
type itermStrip struct {
	tmux    bool
	quality *int
}

func (t itermStrip) encode(w io.Writer, img *RGB, _, col, row, cols, rows int) error {
	q := 85
	if t.quality != nil {
		q = *t.quality
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img.Image(), &jpeg.Options{Quality: q}); err != nil {
		return err
	}
	if err := moveTo(w, col, row); err != nil {
		return err
	}
	seq := "\x1b]1337;File=inline=1;size=" + strconv.Itoa(buf.Len()) + ";width=" + strconv.Itoa(cols) + ";height=" + strconv.Itoa(rows) +
		";preserveAspectRatio=0;doNotMoveCursor=1:" + base64.StdEncoding.EncodeToString(buf.Bytes()) + "\a"
	_, err := io.WriteString(w, passthrough(seq, t.tmux))
	return err
}

func (itermStrip) clear(io.Writer, int) error { return nil }

// Sixel palette: 6 levels of red and blue and 7 of green, 252 registers,
// shared by every stripe so colors never shift between stripes.
const (
	sixelR, sixelG, sixelB = 6, 7, 6
	sixelColors            = sixelR * sixelG * sixelB
)

// bayer4 is a 4x4 ordered-dither matrix; ordered dithering keeps stripes
// stable between frames, unlike error diffusion.
var bayer4 = [16]int{0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5}

func quantLevel(v, levels, threshold int) int {
	// threshold is 0..15; spread it over one quantization step.
	scaled := v*(levels-1)*16 + (threshold-8)*255
	l := (scaled + 255*8) / (255 * 16)
	return min(max(l, 0), levels-1)
}

// sixelIndex quantizes a pixel to the palette with ordered dithering.
func sixelIndex(r, g, b byte, x, y int) int {
	t := bayer4[(y&3)*4+(x&3)]
	return quantLevel(int(r), sixelR, t)*sixelG*sixelB + quantLevel(int(g), sixelG, t)*sixelB + quantLevel(int(b), sixelB, t)
}

func sixelRGB(i int) (int, int, int) {
	r, g, b := i/(sixelG*sixelB), i/sixelB%sixelG, i%sixelB
	return r * 100 / (sixelR - 1), g * 100 / (sixelG - 1), b * 100 / (sixelB - 1)
}

// sixelStrip encodes a stripe as DEC sixel graphics.
type sixelStrip struct{}

func (sixelStrip) encode(w io.Writer, img *RGB, _, col, row, _, _ int) error {
	if err := moveTo(w, col, row); err != nil {
		return err
	}
	_, err := w.Write(EncodeSixel(img))
	return err
}

func (sixelStrip) clear(io.Writer, int) error { return nil }

// EncodeSixel returns img as one sixel image with a transparent background.
func EncodeSixel(img *RGB) []byte {
	var out bytes.Buffer
	idx := make([]int, img.W*img.H)
	var used [sixelColors]bool
	for y := range img.H {
		for x := range img.W {
			r, g, b := img.At(x, y)
			c := sixelIndex(r, g, b, x, y)
			idx[y*img.W+x] = c
			used[c] = true
		}
	}
	fmt.Fprintf(&out, "\x1bP0;1;0q\"1;1;%d;%d", img.W, img.H)
	for c, ok := range used {
		if ok {
			r, g, b := sixelRGB(c)
			fmt.Fprintf(&out, "#%d;2;%d;%d;%d", c, r, g, b)
		}
	}
	bits := make([][]byte, sixelColors)
	maxX := make([]int, sixelColors)
	var order []int
	for y0 := 0; y0 < img.H; y0 += 6 {
		order = order[:0]
		for dy := 0; dy < 6 && y0+dy < img.H; dy++ {
			row := idx[(y0+dy)*img.W:]
			for x := range img.W {
				c := row[x]
				if bits[c] == nil {
					bits[c] = make([]byte, img.W)
				}
				if maxX[c] == 0 {
					order = append(order, c)
				}
				bits[c][x] |= 1 << dy
				maxX[c] = max(maxX[c], x+1)
			}
		}
		for i, c := range order {
			if i > 0 {
				out.WriteByte('$')
			}
			fmt.Fprintf(&out, "#%d", c)
			sixelRun(&out, bits[c][:maxX[c]])
			clear(bits[c][:maxX[c]])
			maxX[c] = 0
		}
		out.WriteByte('-')
	}
	out.WriteString("\x1b\\")
	return out.Bytes()
}

// sixelRun writes one color's sixels for a band, run-length encoded.
func sixelRun(out *bytes.Buffer, bits []byte) {
	for i := 0; i < len(bits); {
		j := i
		for j < len(bits) && bits[j] == bits[i] {
			j++
		}
		ch := 63 + bits[i]
		if n := j - i; n > 3 {
			out.WriteByte('!')
			out.WriteString(strconv.Itoa(n))
			out.WriteByte(ch)
		} else {
			for range n {
				out.WriteByte(ch)
			}
		}
		i = j
	}
}

// blocks draws two pixels per cell with the upper half block and truecolor
// (or 256-color) foreground and background, redrawing only changed cells.
type blocks struct {
	palette256 bool
	prev       []uint64
	place      Placement
}

func (b *blocks) Name() string {
	if b.palette256 {
		return RendererBlocks256
	}
	return RendererBlocks
}

func (b *blocks) Samples(p Placement, _ float64) (int, int) { return p.Cols, p.Rows * 2 }

func (b *blocks) Clear(io.Writer) error {
	b.prev = nil
	return nil
}

// xterm256 maps a color to the nearest entry of the 6x6x6 cube or gray ramp.
func xterm256(r, g, bl byte) int {
	cube := func(v byte) int {
		if v < 48 {
			return 0
		}
		if v < 115 {
			return 1
		}
		return int(v-35) / 40
	}
	ri, gi, bi := cube(r), cube(g), cube(bl)
	if ri == gi && gi == bi {
		avg := (int(r) + int(g) + int(bl)) / 3
		if avg > 8 && avg < 238 {
			return 232 + (avg-8)/10
		}
	}
	return 16 + 36*ri + 6*gi + bi
}

func (b *blocks) Draw(w io.Writer, img *RGB, p Placement, full bool) error {
	if full || p != b.place || len(b.prev) != p.Cols*p.Rows {
		b.prev = make([]uint64, p.Cols*p.Rows)
		b.place = p
	}
	var out bytes.Buffer
	lastFg, lastBg := uint64(1<<40), uint64(1<<40)
	nextCol, nextRow := -1, -1
	color := func(r, g, bl byte) uint64 {
		if b.palette256 {
			return uint64(xterm256(r, g, bl)) | 1<<32 //nolint:gosec // a palette index, 16-255
		}
		return uint64(r)<<16 | uint64(g)<<8 | uint64(bl)
	}
	sgr := func(fg bool, c uint64) {
		kind := "38"
		if !fg {
			kind = "48"
		}
		if c&(1<<32) != 0 {
			fmt.Fprintf(&out, "\x1b[%s;5;%dm", kind, c&0xff)
			return
		}
		fmt.Fprintf(&out, "\x1b[%s;2;%d;%d;%dm", kind, c>>16, c>>8&0xff, c&0xff)
	}
	for row := 0; row < p.Rows && row*2 < img.H; row++ {
		for col := 0; col < p.Cols && col < img.W; col++ {
			top := color(img.At(col, row*2))
			bottom := top
			if row*2+1 < img.H {
				bottom = color(img.At(col, row*2+1))
			}
			key := top<<33 | bottom | 1<<63
			if top&(1<<32) != 0 {
				key = (top&0xff)<<8 | bottom&0xff | 1<<62
			}
			i := row*p.Cols + col
			if b.prev[i] == key {
				continue
			}
			b.prev[i] = key
			if col != nextCol || row != nextRow {
				fmt.Fprintf(&out, "\x1b[%d;%dH", p.Row+row+1, p.Col+col+1)
			}
			if bottom != lastBg {
				sgr(false, bottom)
				lastBg = bottom
			}
			if top == bottom {
				out.WriteByte(' ')
			} else {
				if top != lastFg {
					sgr(true, top)
					lastFg = top
				}
				out.WriteString("\u2580")
			}
			nextCol, nextRow = col+1, row
		}
	}
	if out.Len() > 0 {
		out.WriteString("\x1b[0m")
	}
	_, err := w.Write(out.Bytes())
	return err
}
