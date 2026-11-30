// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"encoding/binary"
	"os"
)

// DefaultColor is the Raster color word for the terminal's own color.
const DefaultColor uint32 = 0x01000000

// halfBlock is the upper half block: its foreground paints the top pixel of
// a cell and its background the bottom one.
const halfBlock = 0x2580

// FitCells returns the pixel size a w x h picture takes inside a box of cols
// x rows half-block cells (two pixels a cell, one across), keeping its shape.
func FitCells(w, h, cols, rows int) (int, int) {
	if w < 1 || h < 1 || cols < 1 || rows < 1 {
		return 0, 0
	}
	pw, ph := cols, rows*2
	if w*ph > h*pw {
		ph = max(1, h*pw/w)
	} else {
		pw = max(1, w*ph/h)
	}
	return pw, ph
}

// Cells lays img out as cols x rows half-block cells, centered, in the form a
// Raster element takes: per cell three little-endian u32 words, code point,
// foreground and background. Cells outside the picture are blank in the
// terminal's own colors.
func Cells(img *RGB, cols, rows int) []byte {
	out := make([]byte, cols*rows*12)
	x0, y0 := (cols-img.W)/2, (rows*2-img.H)/2
	at := func(x, y int) (uint32, bool) {
		x, y = x-x0, y-y0
		if x < 0 || y < 0 || x >= img.W || y >= img.H {
			return DefaultColor, false
		}
		r, g, b := img.At(x, y)
		return uint32(r)<<16 | uint32(g)<<8 | uint32(b), true
	}
	for row := range rows {
		for col := range cols {
			top, okTop := at(col, row*2)
			bottom, okBottom := at(col, row*2+1)
			cp := uint32(halfBlock)
			if !okTop && !okBottom {
				cp = ' '
			}
			i := (row*cols + col) * 12
			binary.LittleEndian.PutUint32(out[i:], cp)
			binary.LittleEndian.PutUint32(out[i+4:], top)
			binary.LittleEndian.PutUint32(out[i+8:], bottom)
		}
	}
	return out
}

// Graphics names the pixel protocol this process's terminal shows pictures
// with, judged from the environment alone: "kitty" (kitty, Ghostty), "iterm"
// (iTerm2), or "" when pictures have to be drawn as cells, as inside tmux.
func Graphics(env func(string) string) string {
	if env == nil {
		env = os.Getenv
	}
	c := envCaps(env)
	switch {
	case c.Tmux:
		return ""
	case env("KITTY_WINDOW_ID") != "" || env("TERM") == "xterm-kitty" || c.Name == "ghostty":
		return "kitty"
	case c.Name == "iTerm2":
		return "iterm"
	}
	return ""
}
