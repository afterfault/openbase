// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"strings"
	"unicode"
)

// runeWidth is the number of cells a character takes in a terminal.
func runeWidth(r rune) int {
	switch {
	case r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == 0x200b || r == 0x200d:
		return 0
	case r >= 0x1100 && r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf, r >= 0xac00 && r <= 0xd7a3, r >= 0xf900 && r <= 0xfaff,
		r >= 0xfe30 && r <= 0xfe4f, r >= 0xff00 && r <= 0xff60, r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1faff,
		r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

// Clean removes characters a terminal would interpret, so page titles and
// URLs can never inject escape sequences into the user's terminal. Format
// characters (Unicode Cf: bidi overrides and isolates, direction marks, zero
// width characters, BOM, soft hyphen) become U+FFFD: they can reorder or hide
// text on bidi-aware terminals and take no cell, which would spoof a URL or
// shift the layout.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || (r >= 0x7f && r < 0xa0) || r == 0x2028 || r == 0x2029:
			return ' '
		case unicode.Is(unicode.Cf, r):
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

// Fit truncates (with an ellipsis) or pads s to exactly width cells.
func Fit(s string, width int) string {
	s = Clean(s)
	var b strings.Builder
	used := 0
	if Width(s) > width {
		for _, r := range s {
			w := runeWidth(r)
			if used+w > width-1 {
				break
			}
			b.WriteRune(r)
			used += w
		}
		if width > 0 {
			b.WriteRune('…')
			used++
		}
	} else {
		b.WriteString(s)
		used = Width(s)
	}
	for used < width {
		b.WriteByte(' ')
		used++
	}
	return b.String()
}

// Width returns the number of cells s takes.
func Width(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}
