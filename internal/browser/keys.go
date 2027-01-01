// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

type keyDef struct {
	key, code, text string
	keyCode         int
	modifiers       int
	commands        []string
}

var namedKeys = map[string]keyDef{
	"Enter": {key: "Enter", code: "Enter", text: "\r", keyCode: 13}, "Tab": {key: "Tab", code: "Tab", keyCode: 9},
	"Escape": {key: "Escape", code: "Escape", keyCode: 27}, "Backspace": {key: "Backspace", code: "Backspace", keyCode: 8},
	"Delete": {key: "Delete", code: "Delete", keyCode: 46}, "Space": {key: " ", code: "Space", text: " ", keyCode: 32},
	"ArrowUp": {key: "ArrowUp", code: "ArrowUp", keyCode: 38}, "ArrowDown": {key: "ArrowDown", code: "ArrowDown", keyCode: 40},
	"ArrowLeft": {key: "ArrowLeft", code: "ArrowLeft", keyCode: 37}, "ArrowRight": {key: "ArrowRight", code: "ArrowRight", keyCode: 39},
	"Home": {key: "Home", code: "Home", keyCode: 36}, "End": {key: "End", code: "End", keyCode: 35},
	"PageUp": {key: "PageUp", code: "PageUp", keyCode: 33}, "PageDown": {key: "PageDown", code: "PageDown", keyCode: 34},
	"Insert": {key: "Insert", code: "Insert", keyCode: 45},
}

var modifierBits = map[string]int{"alt": 1, "control": 2, "ctrl": 2, "meta": 4, "cmd": 4, "command": 4, "shift": 8}

// editing commands Chromium only runs when told to (shortcuts are handled by
// the browser UI, not the page).
var chordCommands = map[string]string{"a": "selectAll", "c": "copy", "x": "cut", "v": "paste", "z": "undo", "y": "redo"}

func parseKey(chord string) (keyDef, error) {
	parts := strings.Split(chord, "+")
	if chord == "+" {
		parts = []string{"+"}
	} else if strings.HasSuffix(chord, "++") {
		parts = append(strings.Split(strings.TrimSuffix(chord, "++"), "+"), "+")
	}
	mods := 0
	for _, m := range parts[:len(parts)-1] {
		bit, ok := modifierBits[strings.ToLower(strings.TrimSpace(m))]
		if !ok {
			return keyDef{}, fmt.Errorf("unknown modifier %q in %q: use Control, Shift, Alt or Meta", m, chord)
		}
		mods |= bit
	}
	name := parts[len(parts)-1]
	k, ok := namedKeys[name]
	if !ok {
		for n, def := range namedKeys {
			if strings.EqualFold(n, name) {
				k, ok = def, true
			}
		}
	}
	if !ok {
		if strings.HasPrefix(name, "F") && len(name) <= 3 {
			var n int
			if _, err := fmt.Sscanf(name, "F%d", &n); err == nil && n >= 1 && n <= 12 {
				return keyDef{key: name, code: name, keyCode: 111 + n, modifiers: mods}, nil
			}
		}
		if utf8.RuneCountInString(name) != 1 {
			return keyDef{}, fmt.Errorf("unknown key %q: use a single character or Enter, Tab, Escape, Backspace, Delete, Space, Arrow keys, Home, End, PageUp, PageDown, F1-F12", name)
		}
		r, _ := utf8.DecodeRuneInString(name)
		k = keyDef{key: name, text: name}
		switch {
		case r >= 'a' && r <= 'z':
			k.code, k.keyCode = "Key"+strings.ToUpper(name), int(r-'a'+'A')
		case r >= 'A' && r <= 'Z':
			k.code, k.keyCode = "Key"+name, int(r)
		case r >= '0' && r <= '9':
			k.code, k.keyCode = "Digit"+name, int(r)
		}
		if mods&(2|4) != 0 {
			if c, ok := chordCommands[strings.ToLower(name)]; ok {
				k.commands = []string{c}
			}
			k.text = ""
		}
	}
	if mods&(1|2|4) != 0 && name != "Enter" {
		k.text = ""
	}
	k.modifiers = mods
	return k, nil
}

// shiftBit is Shift in CDP's modifiers.
const shiftBit = 8

// usKeys are the US keyboard's keys besides letters: what each types alone
// and with Shift, its code and its Windows virtual key code.
var usKeys = []struct {
	plain, shifted rune
	code           string
	keyCode        int
}{
	{' ', ' ', "Space", 32},
	{'1', '!', "Digit1", 49}, {'2', '@', "Digit2", 50}, {'3', '#', "Digit3", 51}, {'4', '$', "Digit4", 52}, {'5', '%', "Digit5", 53},
	{'6', '^', "Digit6", 54}, {'7', '&', "Digit7", 55}, {'8', '*', "Digit8", 56}, {'9', '(', "Digit9", 57}, {'0', ')', "Digit0", 48},
	{'-', '_', "Minus", 189}, {'=', '+', "Equal", 187}, {'[', '{', "BracketLeft", 219}, {']', '}', "BracketRight", 221},
	{'\\', '|', "Backslash", 220}, {';', ':', "Semicolon", 186}, {'\'', '"', "Quote", 222}, {'`', '~', "Backquote", 192},
	{',', '<', "Comma", 188}, {'.', '>', "Period", 190}, {'/', '?', "Slash", 191},
}

// keyFor is the key a US keyboard types ch with, and whether it has one.
func keyFor(ch rune) (keyDef, bool) {
	k := keyDef{key: string(ch), text: string(ch)}
	switch {
	case ch >= 'a' && ch <= 'z':
		k.code, k.keyCode = "Key"+string(ch-'a'+'A'), int(ch-'a'+'A')
		return k, true
	case ch >= 'A' && ch <= 'Z':
		k.code, k.keyCode, k.modifiers = "Key"+string(ch), int(ch), shiftBit
		return k, true
	}
	for _, u := range usKeys {
		if ch == u.plain || ch == u.shifted {
			k.code, k.keyCode = u.code, u.keyCode
			if ch != u.plain {
				k.modifiers = shiftBit
			}
			return k, true
		}
	}
	return keyDef{}, false
}
