// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Modifier bits use CDP's encoding so they pass straight to Input.* commands.
const (
	ModAlt   = 1
	ModCtrl  = 2
	ModMeta  = 4
	ModShift = 8
)

// Kind classifies an input event.
type Kind int

// Input event kinds.
const (
	KeyPress Kind = iota + 1
	Paste
	Mouse
	Focus
	Reply
)

// Mouse actions.
const (
	Press = iota + 1
	Release
	Move
	Wheel
)

// InputEvent is one decoded unit of terminal input.
type InputEvent struct {
	Kind Kind
	// Key is a DOM key name ("Enter", "ArrowUp", "F5") for named keys, or the
	// character itself for text keys.
	Key  string
	Rune rune
	Mods int
	// Text carries pasted text, or the raw reply for Kind Reply.
	Text string
	// Mouse: X and Y are 1-based cells, or pixels when Pixels is set.
	X, Y        int
	Button      int // 0 left, 1 middle, 2 right, 8 back, 9 forward; wheel: 0 up, 1 down, 2 left, 3 right
	Action      int
	Pixels      bool
	FocusIn     bool
	ReplyKind   byte // final byte of a CSI reply, 'P' for DCS, 'G' for kitty APC
	ReplyParams string
}

// pasteLimit bounds the bracketed paste buffer: a longer paste is delivered
// in pieces of at most this size.
const pasteLimit = 1 << 20

var pasteEnd = []byte("\x1b[201~")

// pasteBreaks end a bracketed paste early: Ctrl+] (plain or in the kitty
// keyboard protocol) so the leader always works, and a mouse report, which
// only arrives when the terminal has left paste mode and its end marker was
// lost.
var pasteBreaks = [][]byte{{0x1d}, []byte("\x1b[93;5u"), []byte("\x1b[<")}

// Parser decodes terminal input incrementally.
type Parser struct {
	buf    []byte
	paste  *bytes.Buffer
	Pixels bool // mouse reports are in pixels (mode 1016 is on)
}

// Pending reports whether a lone ESC or partial sequence is buffered; call
// Flush after a short quiet period to resolve it as keys.
func (p *Parser) Pending() bool { return len(p.buf) > 0 && p.paste == nil }

// Pasting reports whether a bracketed paste has started and not ended; call
// Flush after a quiet period to end it, in case its end marker was lost.
func (p *Parser) Pasting() bool { return p.paste != nil }

// Flush ends a paste in progress and resolves buffered bytes that never
// completed a sequence.
func (p *Parser) Flush() []InputEvent {
	var out []InputEvent
	if p.paste != nil {
		// What is held back belongs to the paste: its end marker was lost.
		p.paste.Write(p.buf)
		p.buf = nil
		out = p.endPaste(false)
	}
	if len(p.buf) == 0 {
		return out
	}
	b := p.buf
	p.buf = nil
	if b[0] == 0x1b {
		if len(b) == 1 {
			return append(out, InputEvent{Kind: KeyPress, Key: "Escape"})
		}
		if b[1] == 'P' || b[1] == '_' || b[1] == ']' {
			// An Alt key that looked like the start of a terminal reply.
			out = append(out, text(rune(b[1]), ModAlt))
			b = b[2:]
		} else {
			out = append(out, InputEvent{Kind: KeyPress, Key: "Escape"})
			b = b[1:]
		}
	}
	p.buf = append(p.buf[:0], b...)
	return append(out, p.Feed(nil)...)
}

// endPaste delivers the buffered paste and leaves paste mode; an empty paste
// is delivered only when the terminal ended it.
func (p *Parser) endPaste(marked bool) []InputEvent {
	s := p.paste.String()
	p.paste = nil
	if s == "" && !marked {
		return nil
	}
	return []InputEvent{{Kind: Paste, Text: s}}
}

// pastePieces delivers full pieces of a long paste, cut between characters.
func (p *Parser) pastePieces() []InputEvent {
	var out []InputEvent
	for p.paste.Len() > pasteLimit {
		b := p.paste.Bytes()
		i := pasteLimit
		for i > pasteLimit-utf8.UTFMax && !utf8.RuneStart(b[i]) {
			i--
		}
		out = append(out, InputEvent{Kind: Paste, Text: string(b[:i])})
		p.paste.Next(i)
	}
	return out
}

// pasteBreak returns the index of the first pasteBreaks sequence, or -1.
func pasteBreak(b []byte) int {
	at := -1
	for _, s := range pasteBreaks {
		if i := bytes.Index(b, s); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	return at
}

// Feed adds input bytes and returns the complete events they finish.
func (p *Parser) Feed(data []byte) []InputEvent {
	p.buf = append(p.buf, data...)
	var out []InputEvent
	for len(p.buf) > 0 {
		if p.paste != nil {
			end := bytes.Index(p.buf, pasteEnd)
			if brk := pasteBreak(p.buf); brk >= 0 && (end < 0 || brk < end) {
				p.paste.Write(p.buf[:brk])
				out = append(out, p.endPaste(false)...)
				p.buf = p.buf[brk:]
				continue
			}
			if end < 0 {
				// Keep a tail that could be the start of the end marker or a break.
				keep := max(0, len(p.buf)-(len(pasteEnd)+1))
				p.paste.Write(p.buf[:keep])
				p.buf = append(p.buf[:0], p.buf[keep:]...)
				return append(out, p.pastePieces()...)
			}
			p.paste.Write(p.buf[:end])
			out = append(out, p.pastePieces()...)
			out = append(out, p.endPaste(true)...)
			p.buf = p.buf[end+len(pasteEnd):]
			continue
		}
		ev, n := p.next(p.buf)
		if n == 0 {
			return out
		}
		p.buf = p.buf[n:]
		if ev.Kind != 0 {
			out = append(out, ev)
		}
	}
	p.buf = nil
	return out
}

func key(name string, mods int) InputEvent { return InputEvent{Kind: KeyPress, Key: name, Mods: mods} }

func text(r rune, mods int) InputEvent {
	return InputEvent{Kind: KeyPress, Key: string(r), Rune: r, Mods: mods}
}

// control decodes a C0 byte as the key a person pressed.
func control(b byte) InputEvent {
	switch b {
	case 0x0d, 0x0a:
		if b == 0x0a {
			return text('j', ModCtrl)
		}
		return key("Enter", 0)
	case 0x09:
		return key("Tab", 0)
	case 0x7f:
		return key("Backspace", 0)
	case 0x08:
		return key("Backspace", ModCtrl)
	case 0x1b:
		return key("Escape", 0)
	case 0x00:
		return text(' ', ModCtrl)
	}
	if b >= 0x01 && b <= 0x1a {
		return text(rune('a'+b-1), ModCtrl)
	}
	return text(rune("\\]^_"[b-0x1c]), ModCtrl)
}

// next decodes one event from the start of b; n == 0 means b is incomplete.
func (p *Parser) next(b []byte) (InputEvent, int) {
	c := b[0]
	if c != 0x1b {
		if c < 0x20 || c == 0x7f {
			return control(c), 1
		}
		if !utf8.FullRune(b) {
			return InputEvent{}, 0
		}
		r, n := utf8.DecodeRune(b)
		return text(r, 0), n
	}
	if len(b) == 1 {
		return InputEvent{}, 0
	}
	switch b[1] {
	case '[':
		return p.csi(b)
	case 'O':
		if len(b) < 3 {
			return InputEvent{}, 0
		}
		if name := ss3Keys[b[2]]; name != "" {
			return key(name, 0), 3
		}
		return text('O', ModAlt), 2
	case 'P', '_', ']':
		switch replyStart(b) {
		case 0:
			return InputEvent{}, 0
		case 1:
			return stringSeq(b)
		}
		// Otherwise it is Alt+Shift+P, Alt+_ or Alt+], decoded below.
	case 0x1b:
		return key("Escape", ModAlt), 2
	}
	ev, n := p.next(b[1:])
	if n == 0 {
		return ev, 0
	}
	ev.Mods |= ModAlt
	return ev, n + 1
}

var ss3Keys = map[byte]string{'A': "ArrowUp", 'B': "ArrowDown", 'C': "ArrowRight", 'D': "ArrowLeft", 'H': "Home", 'F': "End", 'P': "F1", 'Q': "F2", 'R': "F3", 'S': "F4"}

var tildeKeys = map[int]string{1: "Home", 2: "Insert", 3: "Delete", 4: "End", 5: "PageUp", 6: "PageDown", 7: "Home", 8: "End",
	11: "F1", 12: "F2", 13: "F3", 14: "F4", 15: "F5", 17: "F6", 18: "F7", 19: "F8", 20: "F9", 21: "F10", 23: "F11", 24: "F12"}

// kittyKeys maps kitty keyboard protocol code points to DOM key names.
var kittyKeys = map[int]string{27: "Escape", 13: "Enter", 9: "Tab", 127: "Backspace", 57399: "0", 57414: "Enter",
	2: "Insert", 3: "Delete", 57348: "Insert", 57349: "Delete", 57350: "ArrowLeft", 57351: "ArrowRight", 57352: "ArrowUp", 57353: "ArrowDown",
	57354: "PageUp", 57355: "PageDown", 57356: "Home", 57357: "End"}

// termMods converts the terminal's 1-based modifier parameter.
func termMods(s string) int {
	n, err := strconv.Atoi(strings.SplitN(s, ":", 2)[0])
	if err != nil || n < 2 {
		return 0
	}
	n--
	m := 0
	if n&1 != 0 {
		m |= ModShift
	}
	if n&2 != 0 {
		m |= ModAlt
	}
	if n&4 != 0 {
		m |= ModCtrl
	}
	if n&8 != 0 {
		m |= ModMeta
	}
	return m
}

func (p *Parser) csi(b []byte) (InputEvent, int) {
	end := 2
	for end < len(b) && (b[end] < 0x40 || b[end] > 0x7e) {
		if b[end] < 0x20 && b[end] != 0x1b {
			// A control byte cannot be part of a CSI sequence; drop the prefix.
			return InputEvent{}, end
		}
		if b[end] == 0x1b || end > 64 {
			return InputEvent{}, end
		}
		end++
	}
	if end == len(b) {
		return InputEvent{}, 0
	}
	final, params, n := b[end], string(b[2:end]), end+1
	if strings.HasPrefix(params, "<") && (final == 'M' || final == 'm') {
		return p.mouse(params[1:], final == 'M'), n
	}
	if strings.HasPrefix(params, "?") || strings.HasPrefix(params, ">") || strings.Contains(params, "$") || final == 't' {
		return InputEvent{Kind: Reply, ReplyKind: final, ReplyParams: params, Text: string(b[:n])}, n
	}
	parts := strings.Split(params, ";")
	mods := 0
	if len(parts) > 1 {
		mods = termMods(parts[1])
	}
	switch final {
	case 'A', 'B', 'C', 'D', 'H', 'F', 'P', 'Q', 'R', 'S':
		return key(ss3Keys[final], mods), n
	case 'Z':
		return key("Tab", ModShift), n
	case 'I', 'O':
		if params == "" {
			return InputEvent{Kind: Focus, FocusIn: final == 'I'}, n
		}
	case '~':
		code, _ := strconv.Atoi(parts[0])
		if code == 200 {
			p.paste = &bytes.Buffer{}
			return InputEvent{}, n
		}
		if name := tildeKeys[code]; name != "" {
			return key(name, mods), n
		}
	case 'u':
		code, _ := strconv.Atoi(strings.SplitN(parts[0], ":", 2)[0])
		if name := kittyKeys[code]; name != "" {
			return key(name, mods), n
		}
		if code >= 0x20 && code < 0x10ffff && (code < 57344 || code > 63743) {
			r := rune(code)
			if len(parts) > 2 {
				if t, err := strconv.ParseInt(strings.SplitN(parts[2], ":", 2)[0], 10, 32); err == nil && t > 0 && t < 0x110000 {
					r = rune(t)
				}
			}
			return text(r, mods), n
		}
	}
	return InputEvent{}, n
}

func (p *Parser) mouse(params string, press bool) InputEvent {
	f := strings.Split(params, ";")
	if len(f) != 3 {
		return InputEvent{}
	}
	cb, e1 := strconv.Atoi(f[0])
	x, e2 := strconv.Atoi(f[1])
	y, e3 := strconv.Atoi(f[2])
	if e1 != nil || e2 != nil || e3 != nil {
		return InputEvent{}
	}
	ev := InputEvent{Kind: Mouse, X: x, Y: y, Pixels: p.Pixels, Button: cb & 3}
	if cb&128 != 0 {
		// Buttons 8-11: 8 is back and 9 is forward on most mice.
		ev.Button = 8 + cb&3
	}
	if cb&4 != 0 {
		ev.Mods |= ModShift
	}
	if cb&8 != 0 {
		ev.Mods |= ModAlt
	}
	if cb&16 != 0 {
		ev.Mods |= ModCtrl
	}
	switch {
	case cb&64 != 0:
		ev.Action = Wheel
	case cb&32 != 0:
		ev.Action = Move
		if cb&3 == 3 {
			ev.Button = -1
		}
	case press:
		ev.Action = Press
	default:
		ev.Action = Release
	}
	return ev
}

// replyPrefixes start the DCS and APC replies the client asks for: XTVERSION,
// DECRQSS and XTGETTCAP, and kitty graphics.
var replyPrefixes = map[byte][]string{'P': {">|", "1$r", "0$r", "1+r", "0+r"}, '_': {"G"}}

// replyStart tells whether ESC P, ESC _ or ESC ] at the start of b begins a
// terminal reply (1), is a key press with Alt (-1), or needs more bytes (0).
// OSC replies start with a number.
func replyStart(b []byte) int {
	rest := string(b[2:])
	if b[1] == ']' {
		switch {
		case rest == "":
			return 0
		case rest[0] >= '0' && rest[0] <= '9':
			return 1
		}
		return -1
	}
	wait := false
	for _, pfx := range replyPrefixes[b[1]] {
		if strings.HasPrefix(rest, pfx) {
			return 1
		}
		if strings.HasPrefix(pfx, rest) {
			wait = true
		}
	}
	if wait {
		return 0
	}
	return -1
}

// stringSeq consumes DCS, APC and OSC strings, which end with ST or BEL.
func stringSeq(b []byte) (InputEvent, int) {
	for i := 2; i < len(b); i++ {
		if b[i] == 0x07 || (b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\') {
			n := i + 1
			if b[i] == 0x1b {
				n = i + 2
			}
			body := string(b[2:i])
			switch b[1] {
			case 'P':
				return InputEvent{Kind: Reply, ReplyKind: 'P', ReplyParams: body, Text: string(b[:n])}, n
			case '_':
				return InputEvent{Kind: Reply, ReplyKind: 'G', ReplyParams: body, Text: string(b[:n])}, n
			}
			return InputEvent{}, n
		}
		if b[i] == 0x1b && i+1 == len(b) {
			return InputEvent{}, 0
		}
	}
	if len(b) > 4096 {
		return InputEvent{}, len(b)
	}
	return InputEvent{}, 0
}
