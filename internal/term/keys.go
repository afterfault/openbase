// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"strings"
	"unicode"
)

type namedKey struct {
	code string
	vk   int
	text string
}

// namedKeys follows the US layout used by Puppeteer's and Playwright's key tables.
var namedKeys = map[string]namedKey{
	"Enter": {"Enter", 13, "\r"}, "Tab": {"Tab", 9, ""}, "Backspace": {"Backspace", 8, ""}, "Escape": {"Escape", 27, ""},
	"ArrowUp": {"ArrowUp", 38, ""}, "ArrowDown": {"ArrowDown", 40, ""}, "ArrowLeft": {"ArrowLeft", 37, ""}, "ArrowRight": {"ArrowRight", 39, ""},
	"Home": {"Home", 36, ""}, "End": {"End", 35, ""}, "PageUp": {"PageUp", 33, ""}, "PageDown": {"PageDown", 34, ""},
	"Insert": {"Insert", 45, ""}, "Delete": {"Delete", 46, ""},
	"F1": {"F1", 112, ""}, "F2": {"F2", 113, ""}, "F3": {"F3", 114, ""}, "F4": {"F4", 115, ""}, "F5": {"F5", 116, ""}, "F6": {"F6", 117, ""},
	"F7": {"F7", 118, ""}, "F8": {"F8", 119, ""}, "F9": {"F9", 120, ""}, "F10": {"F10", 121, ""}, "F11": {"F11", 122, ""}, "F12": {"F12", 123, ""},
}

// punctuation maps US-layout characters to their key code and Windows virtual key.
var punctuation = map[rune]namedKey{
	' ': {"Space", 32, ""}, '-': {"Minus", 189, ""}, '_': {"Minus", 189, ""}, '=': {"Equal", 187, ""}, '+': {"Equal", 187, ""},
	'[': {"BracketLeft", 219, ""}, '{': {"BracketLeft", 219, ""}, ']': {"BracketRight", 221, ""}, '}': {"BracketRight", 221, ""},
	'\\': {"Backslash", 220, ""}, '|': {"Backslash", 220, ""}, ';': {"Semicolon", 186, ""}, ':': {"Semicolon", 186, ""},
	'\'': {"Quote", 222, ""}, '"': {"Quote", 222, ""}, ',': {"Comma", 188, ""}, '<': {"Comma", 188, ""}, '.': {"Period", 190, ""},
	'>': {"Period", 190, ""}, '/': {"Slash", 191, ""}, '?': {"Slash", 191, ""}, '`': {"Backquote", 192, ""}, '~': {"Backquote", 192, ""},
	'!': {"Digit1", 49, ""}, '@': {"Digit2", 50, ""}, '#': {"Digit3", 51, ""}, '$': {"Digit4", 52, ""}, '%': {"Digit5", 53, ""},
	'^': {"Digit6", 54, ""}, '&': {"Digit7", 55, ""}, '*': {"Digit8", 56, ""}, '(': {"Digit9", 57, ""}, ')': {"Digit0", 48, ""},
}

// KeyAction is what one key press becomes in CDP: key events, or text to
// insert when the character has no key on a US keyboard (IME output, emoji,
// accented letters), which Input.insertText delivers like a committed IME
// composition.
type KeyAction struct {
	Events []map[string]any
	Insert string
}

// MapKey converts a decoded key press into CDP Input commands.
func MapKey(ev InputEvent) KeyAction {
	mods := ev.Mods
	if k, ok := namedKeys[ev.Key]; ok {
		return pressRelease(ev.Key, k.code, k.vk, k.text, mods)
	}
	r := ev.Rune
	if r == 0 {
		return KeyAction{}
	}
	if r > unicode.MaxASCII {
		if mods&(ModCtrl|ModAlt|ModMeta) == 0 {
			return KeyAction{Insert: string(r)}
		}
		return KeyAction{}
	}
	var code string
	var vk int
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		up := unicode.ToUpper(r)
		code, vk = "Key"+string(up), int(up)
		if r != up {
			break
		}
		if mods&(ModCtrl|ModAlt|ModMeta) == 0 {
			mods |= ModShift
		}
	case r >= '0' && r <= '9':
		code, vk = "Digit"+string(r), int(r)
	default:
		p, ok := punctuation[r]
		if !ok {
			return KeyAction{}
		}
		code, vk = p.code, p.vk
		if !strings.ContainsRune(" -=[]\\;',./`", r) && mods&(ModCtrl|ModAlt|ModMeta) == 0 {
			mods |= ModShift
		}
	}
	keyName, txt := string(r), string(r)
	if mods&(ModCtrl|ModAlt|ModMeta) != 0 {
		txt = ""
		if mods&ModShift == 0 {
			keyName = strings.ToLower(keyName)
		}
	}
	return pressRelease(keyName, code, vk, txt, mods)
}

func pressRelease(key, code string, vk int, txt string, mods int) KeyAction {
	down := map[string]any{"type": "rawKeyDown", "key": key, "code": code, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk, "modifiers": mods}
	if txt != "" {
		down["type"] = "keyDown"
		down["text"] = txt
		down["unmodifiedText"] = txt
	}
	up := map[string]any{"type": "keyUp", "key": key, "code": code, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk, "modifiers": mods}
	return KeyAction{Events: []map[string]any{down, up}}
}
