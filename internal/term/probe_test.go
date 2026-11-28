// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"strings"
	"testing"
)

func probeWith(t *testing.T, env map[string]string, replies string) Caps {
	t.Helper()
	c := envCaps(func(k string) string { return env[k] })
	var p Parser
	done := false
	for _, ev := range p.Feed([]byte(replies)) {
		if ev.Kind != Reply {
			t.Fatalf("reply parsed as %+v", ev)
		}
		done = c.apply(ev) || done
	}
	if replies != "" && !done {
		t.Fatal("device attributes did not end the probe")
	}
	return c
}

func TestChooseRenderer(t *testing.T) {
	for _, c := range []struct {
		name    string
		env     map[string]string
		replies string
		want    string
	}{
		{"kitty answers graphics", nil, "\x1bP>|kitty(0.39.1)\x1b\\\x1b_Gi=31;OK\x1b\\\x1b[?62;c", RendererKitty},
		{"wezterm by name", nil, "\x1bP>|WezTerm 20240203\x1b\\\x1b[?65;4;6c", RendererITerm},
		{"iterm by env", map[string]string{"TERM_PROGRAM": "iTerm.app"}, "\x1b[?62;4c", RendererITerm},
		{"xterm with sixel", nil, "\x1bP>|XTerm(390)\x1b\\\x1b[?63;1;2;4;6;9;15;22c", RendererSixel},
		{"windows terminal", map[string]string{"WT_SESSION": "x"}, "\x1b[?61;6;7;14;21;22;23;24;28;32;42c", RendererBlocks},
		{"windows terminal with sixel", map[string]string{"WT_SESSION": "x"}, "\x1b[?61;4;6;7;14;21;22;23;24;28;32;42c", RendererSixel},
		{"truecolor terminal", map[string]string{"COLORTERM": "truecolor"}, "\x1b[?65;1;9c", RendererBlocks},
		{"no answer, no truecolor", map[string]string{"TERM": "xterm-256color"}, "", RendererBlocks256},
		{"Terminal.app", map[string]string{"TERM_PROGRAM": "Apple_Terminal"}, "\x1b[?1;2c", RendererBlocks256},
		{"tmux claims sixel", map[string]string{"TMUX": "/tmp/t,1,0", "COLORTERM": "truecolor"}, "\x1bP>|tmux 3.4\x1b\\\x1b[?62;4;22c", RendererBlocks},
		{"tmux inside kitty", map[string]string{"TMUX": "/tmp/t,1,0", "KITTY_WINDOW_ID": "1"}, "\x1b[?62;4;22c", RendererKitty},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := probeWith(t, c.env, c.replies).Choose(RendererAuto); got != c.want {
				t.Fatalf("chose %s, want %s", got, c.want)
			}
		})
	}
	if got := (Caps{Kitty: true}).Choose(RendererBlocks); got != RendererBlocks {
		t.Fatalf("override ignored: %s", got)
	}
}

func TestCellSizeSources(t *testing.T) {
	c := probeWith(t, nil, "\x1b[6;20;10t\x1b[4;800;1600t\x1b[?1016;2$y\x1b[?1u\x1b[?62c")
	if w, h, ok := c.cell(80, 24, 0, 0); w != 10 || h != 20 || !ok {
		t.Fatalf("cell %dx%d", w, h)
	}
	if !c.MousePixels || !c.KittyKeyboard {
		t.Fatalf("modes: %+v", c)
	}
	c = Caps{WinW: 1600, WinH: 960}
	if w, h, _ := c.cell(160, 48, 0, 0); w != 10 || h != 20 {
		t.Fatalf("from window: %dx%d", w, h)
	}
	if w, h, _ := (Caps{}).cell(100, 50, 900, 1000); w != 9 || h != 20 {
		t.Fatalf("from system: %dx%d", w, h)
	}
	if w, h, ok := (Caps{}).cell(80, 24, 0, 0); w != 9 || h != 18 || ok {
		t.Fatalf("default: %dx%d %v", w, h, ok)
	}
}

func TestTmuxPassthrough(t *testing.T) {
	q := string(probeQueries(true))
	if !strings.Contains(q, "\x1bPtmux;\x1b\x1b_Gi=31") || !strings.HasSuffix(q, "\x1b[c") {
		t.Fatalf("tmux probe %q", q)
	}
	if got := passthrough("\x1b_Ga=d\x1b\\", true); got != "\x1bPtmux;\x1b\x1b_Ga=d\x1b\x1b\\\x1b\\" {
		t.Fatalf("passthrough %q", got)
	}
}
