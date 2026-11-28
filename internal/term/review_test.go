// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"strings"
	"testing"
	"time"
)

func TestPasteIsDeliveredInBoundedPieces(t *testing.T) {
	var p Parser
	big := strings.Repeat("é", pasteLimit) // 2 MiB of two-byte characters
	evs := p.Feed([]byte("\x1b[200~" + big))
	if !p.Pasting() {
		t.Fatal("paste ended early")
	}
	evs = append(evs, p.Feed([]byte("\x1b[201~"))...)
	var got strings.Builder
	for _, ev := range evs {
		if ev.Kind != Paste || len(ev.Text) > pasteLimit || !strings.HasPrefix(ev.Text, "é") {
			t.Fatalf("piece of %d bytes, kind %d", len(ev.Text), ev.Kind)
		}
		got.WriteString(ev.Text)
	}
	if got.String() != big || len(evs) < 2 {
		t.Fatalf("got %d bytes in %d pieces", got.Len(), len(evs))
	}
}

func TestLeaderEndsAPasteWithoutEndMarker(t *testing.T) {
	for _, leader := range []string{"\x1d", "\x1b[93;5u"} {
		var p Parser
		evs := p.Feed([]byte("\x1b[200~" + strings.Repeat("x", 4<<20) + leader + "q"))
		if p.Pasting() || len(evs) < 3 {
			t.Fatalf("%q: still pasting, %d events", leader, len(evs))
		}
		last := evs[len(evs)-2:]
		if !isLeader(last[0]) || last[1].Rune != 'q' {
			t.Fatalf("%q: leader and q not decoded: %+v", leader, last)
		}
	}
}

func TestFlushEndsALostPaste(t *testing.T) {
	var p Parser
	p.Feed([]byte("\x1b[200~hello"))
	evs := p.Flush()
	if p.Pasting() || len(evs) != 1 || evs[0].Kind != Paste || evs[0].Text != "hello" {
		t.Fatalf("got %+v", evs)
	}
	if evs = p.Feed([]byte("a")); len(evs) != 1 || evs[0].Rune != 'a' {
		t.Fatalf("typing after the paste: %+v", evs)
	}
}

func TestMouseReportEndsALostPaste(t *testing.T) {
	var p Parser
	evs := p.Feed([]byte("\x1b[200~text\x1b[<35;10;5M"))
	if p.Pasting() || len(evs) != 2 || evs[0].Text != "text" || evs[1].Kind != Mouse {
		t.Fatalf("got %+v", evs)
	}
}

func TestAltKeysThatLookLikeReplies(t *testing.T) {
	for in, want := range map[string]rune{"\x1bPhello": 'P', "\x1b_hello": '_', "\x1b]hello": ']'} {
		var p Parser
		evs := p.Feed([]byte(in))
		if len(evs) != 6 || evs[0].Rune != want || evs[0].Mods != ModAlt || evs[1].Rune != 'h' {
			t.Fatalf("%q gave %+v", in, evs)
		}
	}
	// Alone, they resolve on flush.
	var p Parser
	if evs := p.Feed([]byte("\x1bP")); len(evs) != 0 || !p.Pending() {
		t.Fatalf("ESC P alone gave %+v", evs)
	}
	if evs := p.Flush(); len(evs) != 1 || evs[0].Rune != 'P' || evs[0].Mods != ModAlt {
		t.Fatalf("flush gave %+v", evs)
	}
	// Mouse motion right after it does not hold it back.
	p = Parser{}
	evs := p.Feed([]byte("\x1bP\x1b[<35;1;1M"))
	if len(evs) != 2 || evs[0].Rune != 'P' || evs[1].Kind != Mouse {
		t.Fatalf("got %+v", evs)
	}
	// Real replies still parse.
	p = Parser{}
	evs = p.Feed([]byte("\x1bP>|xterm(390)\x1b\\\x1b_Gi=31;OK\x1b\\\x1b]11;rgb:0/0/0\x07"))
	if len(evs) != 2 || evs[0].Kind != Reply || evs[1].Kind != Reply {
		t.Fatalf("replies gave %+v", evs)
	}
}

func TestFlushTimingIgnoresMouseMotion(t *testing.T) {
	a := &app{}
	start := time.Now()
	a.lastInput = start
	a.parser.Feed([]byte("\x1b"))
	a.notePending()
	a.pendingAt = start
	for i := range 10 {
		a.lastInput = start.Add(time.Duration(i*10) * time.Millisecond) // motion every 10 ms
	}
	if !a.flushDue(start.Add(escapeWait + time.Millisecond)) {
		t.Fatal("a lone ESC is not flushed while the mouse moves")
	}
	a = &app{}
	a.parser.Feed([]byte("\x1b[200~abc"))
	a.notePending()
	a.lastInput = a.pendingAt
	if a.flushDue(a.pendingAt.Add(pasteQuiet / 2)) {
		t.Fatal("a paste in progress was ended")
	}
	if !a.flushDue(a.pendingAt.Add(pasteQuiet + time.Millisecond)) {
		t.Fatal("a quiet paste was not ended")
	}
}

func TestBackAndForwardMouseButtons(t *testing.T) {
	var p Parser
	evs := p.Feed([]byte("\x1b[<128;10;5M\x1b[<128;10;5m\x1b[<129;10;5M"))
	if len(evs) != 3 || evs[0].Button != 8 || evs[0].Action != Press || evs[1].Action != Release || evs[2].Button != 9 {
		t.Fatalf("got %+v", evs)
	}
}

func TestDecodeFrameRejectsHugeDimensions(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeFrame(base64.StdEncoding.EncodeToString(buf.Bytes())); err != nil {
		t.Fatalf("a small frame: %v", err)
	}
	b := buf.Bytes()
	sof := bytes.Index(b, []byte{0xff, 0xc0})
	if sof < 0 {
		t.Fatal("no SOF0 marker")
	}
	copy(b[sof+5:], []byte{0xff, 0xff, 0xff, 0xff}) // height and width 65535
	start := time.Now()
	if _, err := decodeFrame(base64.StdEncoding.EncodeToString(b)); err == nil {
		t.Fatal("a 65535x65535 frame was decoded")
	}
	if time.Since(start) > time.Second {
		t.Fatal("rejecting the frame took too long")
	}
	if _, err := decodeFrame(strings.Repeat("A", maxFrameBase64+4)); err == nil {
		t.Fatal("an oversized frame was accepted")
	}
}

func TestSafeErrorCleansServerText(t *testing.T) {
	err := safeError(cleanError{err: ErrEnded})
	if got := safeError(&testErr{"bad \x1b]52;c;aGk=\x07 \u202e"}).Error(); strings.ContainsAny(got, "\x1b\x07\u202e") {
		t.Fatalf("got %q", got)
	}
	if err == nil {
		t.Fatal("nil")
	}
}

type testErr struct{ s string }

func (e *testErr) Error() string { return e.s }
