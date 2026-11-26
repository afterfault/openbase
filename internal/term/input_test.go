// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// inputCases are byte streams a terminal sends, named for the golden file.
var inputCases = []struct{ name, in string }{
	{"text", "aZ9 é"},
	{"enter-tab-backspace", "\r\t\x7f\x08"},
	{"ctrl-letters", "\x01\x03\x1a\x1d"},
	{"alt-letter", "\x1bx\x1bX"},
	{"arrows", "\x1b[A\x1b[B\x1bOC\x1b[1;5D"},
	{"modified-arrows", "\x1b[1;2A\x1b[1;3B\x1b[1;6C"},
	{"tilde-keys", "\x1b[3~\x1b[5;5~\x1b[15~\x1b[24~"},
	{"shift-tab", "\x1b[Z"},
	{"kitty-keys", "\x1b[97;5u\x1b[13u\x1b[57352;2u\x1b[97;2;65u"},
	{"sgr-mouse", "\x1b[<0;10;5M\x1b[<0;10;5m\x1b[<32;11;5M\x1b[<35;12;6M\x1b[<64;3;3M\x1b[<65;3;3M\x1b[<18;4;4M"},
	{"paste", "\x1b[200~hello\nworld \x1b[A\x1b[201~x"},
	{"focus", "\x1b[I\x1b[O"},
	{"replies", "\x1b[?62;4;22c\x1b[6;18;9t\x1b[?1016;2$y\x1b[?0u\x1bP>|kitty(0.35)\x1b\\\x1b_Gi=31;OK\x1b\\"},
}

func describe(evs []InputEvent) string {
	var b strings.Builder
	for _, e := range evs {
		j, _ := json.Marshal(e)
		fmt.Fprintf(&b, "%s\n", j)
	}
	return b.String()
}

func TestParserMatchesGoldenEvents(t *testing.T) {
	var all strings.Builder
	for _, c := range inputCases {
		var p Parser
		evs := p.Feed([]byte(c.in))
		evs = append(evs, p.Flush()...)
		fmt.Fprintf(&all, "# %s\n%s", c.name, describe(evs))
	}
	golden(t, "input.golden", []byte(all.String()))
}

func TestParserHandlesSplitSequences(t *testing.T) {
	for _, c := range inputCases {
		var whole Parser
		want := describe(append(whole.Feed([]byte(c.in)), whole.Flush()...))
		var p Parser
		var got []InputEvent
		for i := range len(c.in) {
			got = append(got, p.Feed([]byte{c.in[i]})...)
		}
		got = append(got, p.Flush()...)
		if describe(got) != want {
			t.Errorf("%s: byte-at-a-time gives\n%s\nwant\n%s", c.name, describe(got), want)
		}
	}
}

func TestLoneEscapeWaitsForFlush(t *testing.T) {
	var p Parser
	if evs := p.Feed([]byte{0x1b}); len(evs) != 0 || !p.Pending() {
		t.Fatalf("a lone ESC gave %v, pending %v", evs, p.Pending())
	}
	evs := p.Flush()
	if len(evs) != 1 || evs[0].Key != "Escape" || evs[0].Mods != 0 {
		t.Fatalf("flush gave %+v", evs)
	}
}

func TestPixelMouse(t *testing.T) {
	p := Parser{Pixels: true}
	evs := p.Feed([]byte("\x1b[<0;812;333M"))
	if len(evs) != 1 || !evs[0].Pixels || evs[0].X != 812 || evs[0].Y != 333 {
		t.Fatalf("got %+v", evs)
	}
}

func TestMapKeyMatchesGoldenEvents(t *testing.T) {
	presses := []InputEvent{
		text('a', 0), text('A', 0), text('a', ModCtrl), text('c', ModCtrl|ModShift), text('7', 0), text('!', 0), text(' ', 0),
		text('/', 0), text('é', 0), text('日', 0), text('😀', 0), text('é', ModCtrl),
		key("Enter", 0), key("Enter", ModShift), key("Backspace", 0), key("Tab", ModShift), key("ArrowLeft", ModAlt),
		key("Delete", 0), key("F5", 0), key("PageDown", ModCtrl), key("Escape", 0),
	}
	var b strings.Builder
	for _, ev := range presses {
		j, err := json.Marshal(MapKey(ev))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%q mods=%d -> %s\n", ev.Key, ev.Mods, j)
	}
	golden(t, "keys.golden", []byte(b.String()))
}

func TestMapKeySendsTextOnlyWithoutShortcutModifiers(t *testing.T) {
	plain := MapKey(text('q', 0))
	if len(plain.Events) != 2 || plain.Events[0]["type"] != "keyDown" || plain.Events[0]["text"] != "q" || plain.Events[1]["type"] != "keyUp" {
		t.Fatalf("plain q: %+v", plain.Events)
	}
	ctrl := MapKey(text('q', ModCtrl))
	if ctrl.Events[0]["type"] != "rawKeyDown" || ctrl.Events[0]["text"] != nil {
		t.Fatalf("ctrl+q must not type text: %+v", ctrl.Events[0])
	}
	if ime := MapKey(text('ñ', 0)); ime.Insert != "ñ" || len(ime.Events) != 0 {
		t.Fatalf("non-ASCII text goes through insertText: %+v", ime)
	}
}
