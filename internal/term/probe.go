// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"strconv"
	"strings"
	"time"
)

// Caps is what the terminal reported about itself.
type Caps struct {
	Name           string // from XTVERSION or the environment
	Kitty          bool   // kitty graphics protocol answered
	Sixel          bool   // primary device attributes include 4 (ignored inside tmux)
	ITerm          bool   // iTerm2 inline images (by terminal identity)
	TrueColor      bool
	MousePixels    bool // SGR pixel mouse mode 1016
	KittyKeyboard  bool
	Tmux           bool
	CellW, CellH   int
	WinW, WinH     int
	Answered       bool // the terminal answered device attributes
	SixelRegisters int
}

// Renderer names accepted by --renderer.
const (
	RendererAuto      = "auto"
	RendererKitty     = "kitty"
	RendererITerm     = "iterm"
	RendererSixel     = "sixel"
	RendererBlocks    = "blocks"
	RendererBlocks256 = "blocks256"
)

// Renderers lists the accepted --renderer values.
var Renderers = []string{RendererAuto, RendererKitty, RendererITerm, RendererSixel, RendererBlocks, RendererBlocks256}

// probeQueries asks for everything Caps holds; device attributes come last
// because every terminal answers them, so their reply ends the probe.
func probeQueries(tmux bool) []byte {
	var b strings.Builder
	b.WriteString(passthrough("\x1b[>0q", tmux))
	b.WriteString(passthrough("\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\", tmux))
	b.WriteString("\x1b[?1016$p")
	b.WriteString("\x1b[?u")
	b.WriteString(passthrough("\x1b[16t", tmux))
	b.WriteString(passthrough("\x1b[14t", tmux))
	b.WriteString("\x1b[c")
	return []byte(b.String())
}

// passthrough wraps a sequence so tmux forwards it to the outer terminal
// (needs "set -g allow-passthrough on").
func passthrough(seq string, tmux bool) string {
	if !tmux {
		return seq
	}
	return "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\"
}

// envCaps fills what the environment says before the terminal answers.
func envCaps(env func(string) string) Caps {
	c := Caps{Tmux: env("TMUX") != ""}
	ct := strings.ToLower(env("COLORTERM"))
	c.TrueColor = ct == "truecolor" || ct == "24bit" || env("WT_SESSION") != "" || env("KITTY_WINDOW_ID") != "" || env("WEZTERM_EXECUTABLE") != ""
	switch prog := env("TERM_PROGRAM"); {
	case prog == "iTerm.app" || env("LC_TERMINAL") == "iTerm2":
		c.Name, c.ITerm, c.TrueColor = "iTerm2", true, true
	case prog == "WezTerm":
		c.Name, c.ITerm, c.TrueColor = "WezTerm", true, true
	case prog == "Apple_Terminal":
		c.Name = "Terminal.app"
	case prog == "ghostty" || env("GHOSTTY_RESOURCES_DIR") != "":
		c.Name, c.TrueColor = "ghostty", true
	case env("WT_SESSION") != "":
		c.Name = "Windows Terminal"
	case prog != "" && prog != "tmux":
		c.Name = prog
	}
	// Replies to passthrough queries do not come back through tmux, so
	// inside it the outer terminal is known only from inherited variables.
	if c.Tmux && env("KITTY_WINDOW_ID") != "" {
		c.Name, c.Kitty, c.TrueColor = "kitty", true, true
	}
	if c.Name == "" {
		c.Name = env("TERM")
	}
	return c
}

// apply records one reply from the terminal. It returns true for the device
// attributes reply, which ends probing.
func (c *Caps) apply(ev InputEvent) bool {
	switch ev.ReplyKind {
	case 'c':
		if !strings.HasPrefix(ev.ReplyParams, "?") {
			return false
		}
		for _, p := range strings.Split(strings.TrimPrefix(ev.ReplyParams, "?"), ";") {
			// tmux claims sixel itself whatever the outer terminal supports.
			if p == "4" && !c.Tmux {
				c.Sixel = true
			}
		}
		c.Answered = true
		return true
	case 'G':
		if strings.HasPrefix(ev.ReplyParams, "Gi=31;") && strings.HasSuffix(ev.ReplyParams, ";OK") {
			c.Kitty = true
		}
	case 'P':
		if v, ok := strings.CutPrefix(ev.ReplyParams, ">|"); ok && v != "" {
			c.Name = v
			low := strings.ToLower(v)
			if strings.HasPrefix(low, "iterm2") || strings.HasPrefix(low, "wezterm") {
				c.ITerm, c.TrueColor = true, true
			}
			if strings.HasPrefix(low, "kitty") || strings.HasPrefix(low, "ghostty") || strings.HasPrefix(low, "foot") || strings.HasPrefix(low, "xterm") {
				c.TrueColor = true
			}
		}
	case 'y':
		if v, ok := strings.CutPrefix(ev.ReplyParams, "?1016;"); ok {
			v = strings.TrimSuffix(v, "$")
			c.MousePixels = v == "1" || v == "2" || v == "3"
		}
	case 'u':
		c.KittyKeyboard = strings.HasPrefix(ev.ReplyParams, "?")
	case 't':
		f := strings.Split(ev.ReplyParams, ";")
		if len(f) != 3 {
			return false
		}
		h, e1 := strconv.Atoi(f[1])
		w, e2 := strconv.Atoi(f[2])
		if e1 != nil || e2 != nil || h <= 0 || w <= 0 {
			return false
		}
		switch f[0] {
		case "6":
			c.CellW, c.CellH = w, h
		case "4":
			c.WinW, c.WinH = w, h
		}
	}
	return false
}

// cell returns the cell size in pixels, from the terminal's reports, the
// system's window size or a common default.
func (c Caps) cell(cols, rows, sysW, sysH int) (int, int, bool) {
	switch {
	case c.CellW > 0 && c.CellH > 0:
		return c.CellW, c.CellH, true
	case c.WinW > 0 && c.WinH > 0 && cols > 0 && rows > 0:
		return c.WinW / cols, c.WinH / rows, true
	case sysW > 0 && sysH > 0 && cols > 0 && rows > 0:
		return sysW / cols, sysH / rows, true
	}
	return 9, 18, false
}

// Choose picks the renderer: the override when given, else the best protocol
// the terminal supports.
func (c Caps) Choose(override string) string {
	if override != "" && override != RendererAuto {
		return override
	}
	switch {
	case c.Kitty:
		return RendererKitty
	case c.ITerm:
		return RendererITerm
	case c.Sixel:
		return RendererSixel
	case c.TrueColor || c.Answered && c.Name != "Terminal.app":
		return RendererBlocks
	}
	return RendererBlocks256
}

// probeTimeout bounds how long the client waits for a terminal that does not
// answer device attributes, such as a dumb pipe.
const probeTimeout = 1500 * time.Millisecond
