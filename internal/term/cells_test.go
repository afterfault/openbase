// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"encoding/binary"
	"testing"
)

func TestFitCells(t *testing.T) {
	for _, c := range []struct{ w, h, cols, rows, pw, ph int }{
		{1280, 800, 80, 25, 80, 50},
		{1280, 800, 100, 25, 80, 50},
		{400, 800, 80, 25, 25, 50},
		{10, 10, 4, 1, 2, 2},
		{0, 10, 4, 1, 0, 0},
	} {
		if pw, ph := FitCells(c.w, c.h, c.cols, c.rows); pw != c.pw || ph != c.ph {
			t.Errorf("FitCells(%d, %d, %d, %d) = %d, %d, want %d, %d", c.w, c.h, c.cols, c.rows, pw, ph, c.pw, c.ph)
		}
	}
}

func TestCells(t *testing.T) {
	img := NewRGB(1, 2)
	copy(img.Pix, []byte{0xff, 0, 0, 0, 0, 0xff})
	got := Cells(img, 3, 1)
	if len(got) != 3*12 {
		t.Fatalf("%d bytes", len(got))
	}
	word := func(cell, i int) uint32 { return binary.LittleEndian.Uint32(got[cell*12+i*4:]) }
	if word(1, 0) != halfBlock || word(1, 1) != 0xff0000 || word(1, 2) != 0x0000ff {
		t.Errorf("middle cell %x %x %x", word(1, 0), word(1, 1), word(1, 2))
	}
	for _, c := range []int{0, 2} {
		if word(c, 0) != ' ' || word(c, 1) != DefaultColor || word(c, 2) != DefaultColor {
			t.Errorf("cell %d is not blank: %x %x %x", c, word(c, 0), word(c, 1), word(c, 2))
		}
	}
}

func TestGraphics(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"TERM": "xterm-kitty", "KITTY_WINDOW_ID": "1"}, "kitty"},
		{map[string]string{"TERM_PROGRAM": "ghostty"}, "kitty"},
		{map[string]string{"TERM_PROGRAM": "iTerm.app"}, "iterm"},
		{map[string]string{"TERM_PROGRAM": "iTerm.app", "TMUX": "/tmp/tmux-0/default,1,0"}, ""},
		{map[string]string{"TERM": "xterm-256color"}, ""},
	} {
		if got := Graphics(env(c.env)); got != c.want {
			t.Errorf("Graphics(%v) = %q, want %q", c.env, got, c.want)
		}
	}
}
