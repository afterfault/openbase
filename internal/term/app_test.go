// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"strings"
	"testing"
)

func TestToPageMapsCellsAndPixels(t *testing.T) {
	// Page drawn in columns 10-89 and rows 2-41 of 10x20 cells: 800x800 px for a 1600x1600 page.
	p := Placement{Col: 10, Row: 1, Cols: 80, Rows: 40, CellW: 10, CellH: 20}
	for _, c := range []struct {
		ev   InputEvent
		x, y float64
		ok   bool
	}{
		{InputEvent{X: 11, Y: 2}, 10, 20, true},      // first cell, its centre
		{InputEvent{X: 90, Y: 41}, 1590, 1580, true}, // last cell
		{InputEvent{X: 10, Y: 2}, 0, 0, false},       // left margin
		{InputEvent{X: 11, Y: 1}, 0, 0, false},       // toolbar
		{InputEvent{X: 101, Y: 21, Pixels: true}, 0, 0, true},
		{InputEvent{X: 501, Y: 421, Pixels: true}, 800, 800, true},
	} {
		x, y, ok := ToPage(c.ev, p, 1600, 1600)
		if ok != c.ok || ok && (x != c.x || y != c.y) {
			t.Errorf("%+v -> %v,%v %v; want %v,%v %v", c.ev, x, y, ok, c.x, c.y, c.ok)
		}
	}
}

func TestFitPlacementKeepsAspect(t *testing.T) {
	// 100x40 cells of 10x20 px is 1000x800; a 1280x720 page is width-bound.
	p := fitPlacement(100, 40, 10, 20, 1280, 720)
	if p.Cols != 100 || p.Rows != 28 || p.Col != 0 {
		t.Fatalf("got %+v", p)
	}
	// A tall page is height-bound and centred.
	p = fitPlacement(100, 40, 10, 20, 400, 800)
	if p.Rows != 40 || p.Cols != 40 || p.Col != 30 {
		t.Fatalf("got %+v", p)
	}
}

func TestViewportFor(t *testing.T) {
	for _, c := range []struct{ w, h, ww, wh int }{{800, 600, 1024, 768}, {1500, 800, 1500, 800}, {3000, 1000, 1920, 640}, {0, 0, 1280, 720}} {
		if w, h := viewportFor(0, 0, c.w, c.h); w != c.ww || h != c.wh {
			t.Errorf("%dx%d -> %dx%d, want %dx%d", c.w, c.h, w, h, c.ww, c.wh)
		}
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"example.com": "https://example.com", "localhost:3000/x": "http://localhost:3000/x", "10.0.2.2:18480": "http://10.0.2.2:18480",
		"http://a.b": "http://a.b", "about:blank": "about:blank", "  https://x.y  ": "https://x.y", "": "",
	} {
		if got := NormalizeURL(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestCleanAndFit(t *testing.T) {
	if got := Clean("a\x1b]0;evil\x07b\u009bc"); got != "a ]0;evil b c" {
		t.Fatalf("Clean %q", got)
	}
	for _, r := range []rune{0x061c, 0x200b, 0x200d, 0x200e, 0x200f, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2066, 0x2067, 0x2068, 0x2069, 0xfeff, 0x00ad, 0xe0001} {
		in := "https://a" + string(r) + "b/"
		if got := Clean(in); got != "https://a\ufffdb/" {
			t.Errorf("Clean(%q) = %q", in, got)
		}
		if w := Width(Fit(in, 20)); w != 20 {
			t.Errorf("Fit(%q) is %d cells wide", in, w)
		}
	}
	spoof := "https://evil.example/\u202emoc.knab.www//:sptth"
	if got := Fit(spoof, 60); strings.ContainsRune(got, 0x202e) {
		t.Fatalf("bidi override kept: %q", got)
	}
	if got := Fit("hello world", 6); got != "hello…" {
		t.Fatalf("Fit %q", got)
	}
	if got := Fit("日本", 5); got != "日本 " || Width(got) != 5 {
		t.Fatalf("Fit wide %q", got)
	}
	if got := Fit("日本語", 5); Width(got) != 5 {
		t.Fatalf("Fit wide truncation %q width %d", got, Width(got))
	}
}
