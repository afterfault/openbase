// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package tlsprint

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/http2/hpack"
)

// ClientPreface opens every HTTP/2 client connection.
const ClientPreface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

// HTTP/2 frame types and flags used here.
const (
	FrameData         = 0x0
	FrameHeaders      = 0x1
	FramePriority     = 0x2
	FrameSettings     = 0x4
	FrameWindowUpdate = 0x8
	FrameContinuation = 0x9

	FlagEndStream  = 0x1
	FlagAck        = 0x1
	FlagEndHeaders = 0x4
	FlagPadded     = 0x8
	FlagPriority   = 0x20
)

// Frame is one HTTP/2 frame; Raw is its bytes on the wire.
type Frame struct {
	Type, Flags uint8
	Stream      uint32
	Payload     []byte
	Raw         []byte
}

// Scanner splits an HTTP/2 byte stream into frames as bytes arrive. With
// Preface set it first expects (and passes on) the client preface.
type Scanner struct {
	Preface bool
	buf     []byte
	started bool
}

// Feed adds p and calls fn for each frame now complete (and once with a
// zero Frame whose Raw is the preface). Bytes of a partial frame are kept
// for the next call.
func (s *Scanner) Feed(p []byte, fn func(Frame) error) error {
	s.buf = append(s.buf, p...)
	if s.Preface && !s.started {
		if len(s.buf) < len(ClientPreface) {
			return nil
		}
		if string(s.buf[:len(ClientPreface)]) != ClientPreface {
			return errors.New("tlsprint: missing HTTP/2 client preface")
		}
		s.started = true
		raw := s.buf[:len(ClientPreface):len(ClientPreface)]
		s.buf = s.buf[len(ClientPreface):]
		if err := fn(Frame{Type: 0xff, Raw: raw}); err != nil {
			return err
		}
	}
	for len(s.buf) >= 9 {
		n := int(s.buf[0])<<16 | int(s.buf[1])<<8 | int(s.buf[2])
		if len(s.buf) < 9+n {
			break
		}
		raw := s.buf[: 9+n : 9+n]
		f := Frame{Type: raw[3], Flags: raw[4], Stream: binary.BigEndian.Uint32(raw[5:9]) & 0x7fffffff, Payload: raw[9:], Raw: raw}
		s.buf = s.buf[9+n:]
		if err := fn(f); err != nil {
			return err
		}
	}
	if len(s.buf) == 0 {
		s.buf = nil // release a large frame's buffer
	}
	return nil
}

// Priority is the priority section of a HEADERS frame.
type Priority struct {
	Exclusive bool
	Stream    uint32
	Weight    uint8 // as on the wire: weight minus one
}

// HeaderBlock returns a HEADERS frame's header block fragment and its
// priority section, if any, with padding removed.
func HeaderBlock(f Frame) (block []byte, prio *Priority, err error) {
	p := f.Payload
	pad := 0
	if f.Flags&FlagPadded != 0 {
		if len(p) < 1 {
			return nil, nil, errors.New("tlsprint: short HEADERS frame")
		}
		pad, p = int(p[0]), p[1:]
	}
	if f.Type == FrameHeaders && f.Flags&FlagPriority != 0 {
		if len(p) < 5 {
			return nil, nil, errors.New("tlsprint: short HEADERS frame")
		}
		dep := binary.BigEndian.Uint32(p)
		prio = &Priority{Exclusive: dep>>31 == 1, Stream: dep & 0x7fffffff, Weight: p[4]}
		p = p[5:]
	}
	if pad > len(p) {
		return nil, nil, errors.New("tlsprint: bad HEADERS padding")
	}
	return p[:len(p)-pad], prio, nil
}

// Setting is one SETTINGS parameter.
type Setting struct {
	ID  uint16
	Val uint32
}

// ParseSettings reads a SETTINGS payload.
func ParseSettings(p []byte) []Setting {
	var out []Setting
	for ; len(p) >= 6; p = p[6:] {
		out = append(out, Setting{ID: binary.BigEndian.Uint16(p), Val: binary.BigEndian.Uint32(p[2:])})
	}
	return out
}

// Field is one header field.
type Field struct{ Name, Value string }

// Preface is what an HTTP/2 client sends before and with its first request.
type Preface struct {
	Settings     []Setting
	WindowUpdate uint32 // first connection-level WINDOW_UPDATE increment
	// Frames lists the frame types in order, up to the first HEADERS. A
	// SETTINGS acknowledgement is left out: where it falls depends on when
	// the server's SETTINGS arrive, not on the client (Chromium sends its
	// first HEADERS before it on a navigation and after it on a connection
	// it opened ahead of the request).
	Frames   []string
	Priority *Priority
	Headers  []Field
}

// ReadPreface reads the client preface, the frames after it and the first
// request's header block from r.
func ReadPreface(r io.Reader) (*Preface, error) {
	p := &Preface{}
	s := &Scanner{Preface: true}
	dec := hpack.NewDecoder(1<<16, func(f hpack.HeaderField) { p.Headers = append(p.Headers, Field{f.Name, f.Value}) })
	var block bytes.Buffer
	done := errors.New("done")
	inHeaders := false
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			ferr := s.Feed(buf[:n], func(f Frame) error {
				switch f.Type {
				case 0xff:
					return nil
				case FrameSettings:
					if f.Flags&FlagAck == 0 && p.Settings == nil {
						p.Settings = ParseSettings(f.Payload)
						if p.Settings == nil {
							p.Settings = []Setting{}
						}
					}
				case FrameWindowUpdate:
					if f.Stream == 0 && p.WindowUpdate == 0 && len(f.Payload) == 4 {
						p.WindowUpdate = binary.BigEndian.Uint32(f.Payload) & 0x7fffffff
					}
				case FrameHeaders, FrameContinuation:
					b, prio, err := HeaderBlock(f)
					if err != nil {
						return err
					}
					if f.Type == FrameHeaders {
						p.Priority, inHeaders = prio, true
					}
					block.Write(b)
					if f.Flags&FlagEndHeaders != 0 {
						if _, err := dec.Write(block.Bytes()); err != nil {
							return err
						}
						if err := dec.Close(); err != nil {
							return err
						}
						p.Frames = append(p.Frames, FrameName(f.Type))
						return done
					}
				}
				if !inHeaders && (f.Type != FrameSettings || f.Flags&FlagAck == 0) {
					p.Frames = append(p.Frames, FrameName(f.Type))
				}
				return nil
			})
			if errors.Is(ferr, done) {
				return p, nil
			}
			if ferr != nil {
				return p, ferr
			}
		}
		if err != nil {
			return p, err
		}
	}
}

// FrameName names a frame type.
func FrameName(t uint8) string {
	names := map[uint8]string{0: "DATA", 1: "HEADERS", 2: "PRIORITY", 3: "RST_STREAM", 4: "SETTINGS", 5: "PUSH_PROMISE",
		6: "PING", 7: "GOAWAY", 8: "WINDOW_UPDATE", 9: "CONTINUATION"}
	if n, ok := names[t]; ok {
		return n
	}
	return fmt.Sprintf("0x%x", t)
}

// Akamai is the preface's Akamai-style HTTP/2 fingerprint:
// SETTINGS|WINDOW_UPDATE|PRIORITY frames|pseudo-header order.
func (p *Preface) Akamai() string {
	var s []string
	for _, x := range p.Settings {
		s = append(s, fmt.Sprintf("%d:%d", x.ID, x.Val))
	}
	prio := 0
	for _, f := range p.Frames {
		if f == "PRIORITY" {
			prio++
		}
	}
	var pseudo []string
	for _, f := range p.Headers {
		if strings.HasPrefix(f.Name, ":") {
			pseudo = append(pseudo, f.Name[1:2])
		}
	}
	return fmt.Sprintf("%s|%d|%d|%s", strings.Join(s, ";"), p.WindowUpdate, prio, strings.Join(pseudo, ","))
}

// Identity lists every part of the preface that identifies the client,
// one item per line. Header values that depend on the request or the
// session (cookies, the path, the referrer) are left out; header names and
// their order are kept.
func (p *Preface) Identity() []string {
	out := []string{"akamai " + p.Akamai(), "frames " + strings.Join(p.Frames, ",")}
	if p.Priority != nil {
		out = append(out, fmt.Sprintf("priority exclusive=%v stream=%d weight=%d", p.Priority.Exclusive, p.Priority.Stream, int(p.Priority.Weight)+1))
	} else {
		out = append(out, "priority none")
	}
	var names []string
	for _, f := range p.Headers {
		names = append(names, f.Name)
		switch f.Name {
		case ":method", ":scheme", "user-agent", "accept", "accept-encoding", "accept-language", "priority",
			"sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform", "sec-fetch-dest", "sec-fetch-mode", "sec-fetch-site", "upgrade-insecure-requests":
			out = append(out, "header "+f.Name+": "+f.Value)
		}
	}
	return append(out, "header order "+strings.Join(names, ","))
}
