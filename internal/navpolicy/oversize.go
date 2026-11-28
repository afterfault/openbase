// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"bytes"
	"unicode/utf8"
)

// maxOversizeDepth matches encoding/json's nesting limit.
const maxOversizeDepth = 10000

var (
	chromeScheme    = []byte("chrome:")
	untrustedScheme = []byte("chrome-untrusted:")
)

// Oversize returns a check for a message too large to parse whole, or nil
// when such a message cannot be allowed (the session has URL rules or blocks
// downloads). The check is fed the message in order, piece by piece, and
// then nil once the message is complete. It returns false, and keeps
// returning false, once the message is not a single valid JSON value in
// UTF-8, once any of its strings (keys included), decoded, contains chrome:
// or chrome-untrusted:, or, at the end, when its decoded top-level method is
// one the filter must read whole (see inspected).
func (f *CDPFilter) Oversize() func(piece []byte) bool {
	if f.full {
		return nil
	}
	s := &streamScanner{}
	return s.feed
}

type scanState uint8

const (
	stValue        scanState = iota // a value is expected
	stValueOrClose                  // just after '[': a value or ']'
	stKeyOrClose                    // just after '{': a key or '}'
	stKey                           // after ',' in an object: a key
	stColon                         // after a key
	stAfter                         // a value has ended
	stString                        // inside a string
	stEscape                        // after a backslash in a string
	stUnicode                       // inside \uXXXX
	stNumber
	stLiteral // true, false or null
)

type numState uint8

const (
	numStart numState = iota
	numMinus
	numZero // terminal
	numInt  // terminal
	numDot
	numFrac // terminal
	numE
	numESign
	numExp // terminal
)

// streamScanner tokenizes one JSON value incrementally. Each string is
// decoded as Chromium's JSON reader would (every escape, \uXXXX included;
// a code point past ASCII, surrogates included, can never be part of a
// scheme) and its text is checked the way a URL parser reads a scheme:
// ASCII case folded, tab, CR and LF removed.
type streamScanner struct {
	state  scanState
	stack  []byte // open '{' and '['
	key    bool   // the current string is an object key
	num    numState
	lit    string
	litN   int
	hexN   int
	hex    uint16
	low    byte // the last two hex digits, the value when hex < 0x80
	utf    [utf8.UTFMax]byte
	utfN   int
	window []byte // the decoded tail of the current string
	bad    bool
	found  bool
	// The decoded text of a top-level string (up to maxName bytes), the last
	// top-level key, and the method, to judge the command by name at the end.
	top       bool
	cur       []byte
	long      bool
	lastKey   string
	method    string
	hasMethod bool
}

// maxName is longer than any method name the filter inspects.
const maxName = 64

func (s *streamScanner) feed(piece []byte) bool {
	if s.bad || s.found {
		return false
	}
	if piece == nil {
		s.finish()
		return !s.bad
	}
	for _, b := range piece {
		s.step(b)
		if s.bad || s.found {
			return false
		}
	}
	return true
}

func (s *streamScanner) finish() {
	switch {
	case len(s.stack) != 0:
		s.bad = true
	case inspected[s.method]:
		s.bad = true // a command the filter must read whole
	case s.state == stAfter:
	case s.state == stNumber && s.numberDone():
	default:
		s.bad = true
	}
}

func (s *streamScanner) step(b byte) {
	switch s.state {
	case stString:
		s.stringByte(b)
		return
	case stEscape:
		s.escape(b)
		return
	case stUnicode:
		s.unicode(b)
		return
	case stLiteral:
		if b != s.lit[s.litN] {
			s.bad = true
			return
		}
		if s.litN++; s.litN == len(s.lit) {
			s.state = stAfter
		}
		return
	case stNumber:
		if s.number(b) || s.bad {
			return
		}
		s.state = stAfter // b ends the number and is read below
	}
	if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
		return
	}
	switch s.state {
	case stValue:
		s.value(b)
	case stValueOrClose:
		if b == ']' {
			s.pop()
		} else {
			s.value(b)
		}
	case stKeyOrClose:
		switch b {
		case '}':
			s.pop()
		case '"':
			s.startString(true)
		default:
			s.bad = true
		}
	case stKey:
		if b != '"' {
			s.bad = true
			return
		}
		s.startString(true)
	case stColon:
		if b != ':' {
			s.bad = true
			return
		}
		s.state = stValue
	case stAfter:
		if len(s.stack) == 0 {
			s.bad = true // data after the value
			return
		}
		top := s.stack[len(s.stack)-1]
		switch {
		case b == ',' && top == '{':
			s.state = stKey
		case b == ',' && top == '[':
			s.state = stValue
		case b == '}' && top == '{', b == ']' && top == '[':
			s.pop()
		default:
			s.bad = true
		}
	default:
		s.bad = true
	}
}

func (s *streamScanner) value(b byte) {
	switch {
	case b == '{' || b == '[':
		if len(s.stack) >= maxOversizeDepth {
			s.bad = true
			return
		}
		s.stack = append(s.stack, b)
		s.state = stKeyOrClose
		if b == '[' {
			s.state = stValueOrClose
		}
	case b == '"':
		s.startString(false)
	case b == '-' || b >= '0' && b <= '9':
		s.state, s.num = stNumber, numStart
		s.number(b)
	case b == 't':
		s.state, s.lit, s.litN = stLiteral, "true", 1
	case b == 'f':
		s.state, s.lit, s.litN = stLiteral, "false", 1
	case b == 'n':
		s.state, s.lit, s.litN = stLiteral, "null", 1
	default:
		s.bad = true
	}
}

func (s *streamScanner) pop() {
	s.stack = s.stack[:len(s.stack)-1]
	s.state = stAfter
}

// number reports whether b continues the number. A byte that cannot ends
// it, which makes the message malformed unless the number is complete.
func (s *streamScanner) number(b byte) bool {
	digit := b >= '0' && b <= '9'
	exp := b == 'e' || b == 'E'
	var next numState
	switch n := s.num; {
	case n == numStart && b == '-':
		next = numMinus
	case (n == numStart || n == numMinus) && b == '0':
		next = numZero
	case (n == numStart || n == numMinus || n == numInt) && digit:
		next = numInt
	case (n == numZero || n == numInt) && b == '.':
		next = numDot
	case (n == numDot || n == numFrac) && digit:
		next = numFrac
	case (n == numZero || n == numInt || n == numFrac) && exp:
		next = numE
	case n == numE && (b == '+' || b == '-'):
		next = numESign
	case (n == numE || n == numESign || n == numExp) && digit:
		next = numExp
	default:
		if !s.numberDone() {
			s.bad = true
		}
		return false
	}
	s.num = next
	return true
}

func (s *streamScanner) numberDone() bool {
	return s.num == numZero || s.num == numInt || s.num == numFrac || s.num == numExp
}

func (s *streamScanner) startString(key bool) {
	s.state, s.key = stString, key
	s.window = s.window[:0]
	s.top = len(s.stack) == 1 && s.stack[0] == '{'
	s.cur, s.long = s.cur[:0], false
}

// endString records top-level keys and the method value.
func (s *streamScanner) endString() {
	if !s.top {
		return
	}
	text := string(s.cur)
	if s.long {
		text = ""
	}
	switch {
	case s.key:
		s.lastKey = text
		if s.long {
			s.lastKey = "\x00" // matches no key
		}
	case s.lastKey == "method":
		if s.hasMethod {
			s.bad = true // duplicate key: Chromium and the filter could disagree
			return
		}
		s.method, s.hasMethod = text, true
	}
}

// capture keeps the exact decoded text of a top-level string; c is 0 for a
// character that is not ASCII, which no method name contains.
func (s *streamScanner) capture(c byte) {
	if !s.top || s.long {
		return
	}
	if len(s.cur) == maxName {
		s.long = true
		return
	}
	s.cur = append(s.cur, c)
}

func (s *streamScanner) stringByte(b byte) {
	if s.utfN > 0 || b >= utf8.RuneSelf {
		s.utf[s.utfN] = b
		s.utfN++
		if !utf8.FullRune(s.utf[:s.utfN]) {
			return
		}
		if !utf8.Valid(s.utf[:s.utfN]) {
			s.bad = true
			return
		}
		s.utfN = 0
		s.emit(0) // not ASCII: never part of a scheme
		return
	}
	switch {
	case b == '"':
		s.endString()
		s.state = stAfter
		if s.key {
			s.state = stColon
		}
	case b == '\\':
		s.state = stEscape
	case b < 0x20:
		s.bad = true
	default:
		s.emit(b)
	}
}

func (s *streamScanner) escape(b byte) {
	s.state = stString
	switch b {
	case '"', '\\', '/':
		s.emit(b)
	case 'b', 'f':
		s.emit(0)
	case 'n', 'r', 't': // a URL parser drops them
		s.capture(0)
	case 'u':
		s.state, s.hexN, s.hex, s.low = stUnicode, 0, 0, 0
	default:
		s.bad = true
	}
}

func (s *streamScanner) unicode(b byte) {
	v, ok := hexValue(b)
	if !ok {
		s.bad = true
		return
	}
	s.hex, s.low = s.hex<<4|uint16(v), s.low<<4|v
	if s.hexN++; s.hexN < 4 {
		return
	}
	s.state = stString
	switch {
	case s.hex == '\t' || s.hex == '\n' || s.hex == '\r':
		s.capture(0)
	case s.hex < 0x20:
		s.emit(0)
	case s.hex < utf8.RuneSelf:
		s.emit(s.low)
	default:
		s.emit(0) // surrogates and everything past ASCII
	}
}

func (s *streamScanner) emit(c byte) {
	s.capture(c)
	if c >= 'A' && c <= 'Z' {
		c += 'a' - 'A'
	}
	if keep := len(untrustedScheme); len(s.window) == keep {
		copy(s.window, s.window[1:])
		s.window = s.window[:keep-1]
	}
	s.window = append(s.window, c)
	if c == ':' && (bytes.HasSuffix(s.window, chromeScheme) || bytes.HasSuffix(s.window, untrustedScheme)) {
		s.found = true
	}
}

func hexValue(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	}
	return 0, false
}
