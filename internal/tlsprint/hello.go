// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package tlsprint reads the parts of a TLS ClientHello and an HTTP/2
// connection preface that identify the client: the JA4 fingerprint, the
// full ClientHello field by field, and the HTTP/2 SETTINGS, WINDOW_UPDATE,
// priority and header order. The proxy uses its frame scanner to copy the
// browser's HTTP/2 behaviour; tests use the rest to compare the proxy's
// handshake with Chromium's.
package tlsprint

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
)

// Ext is one ClientHello extension, in wire order.
type Ext struct {
	Type uint16
	Data []byte
}

// Hello is a parsed ClientHello.
type Hello struct {
	LegacyVersion uint16
	SessionIDLen  int
	Ciphers       []uint16
	Compression   []byte
	Extensions    []Ext
	SNI           string
	ALPN          []string
	Versions      []uint16
	SigAlgs       []uint16
}

// IsGREASE reports a GREASE value (RFC 8701).
func IsGREASE(v uint16) bool { return v&0x0f0f == 0x0a0a && v>>8 == v&0xff }

// ReadClientHello reads TLS records from r until it holds a whole
// ClientHello. raw is every byte read, record headers included, so a caller
// can hand the same bytes on; msg is the handshake message, with its
// four-byte header.
func ReadClientHello(r io.Reader) (raw, msg []byte, err error) {
	for {
		var hdr [5]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return raw, nil, err
		}
		if hdr[0] != 0x16 {
			return raw, nil, errors.New("tlsprint: not a TLS handshake record")
		}
		n := int(binary.BigEndian.Uint16(hdr[3:]))
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return raw, nil, err
		}
		raw = append(append(raw, hdr[:]...), body...)
		msg = append(msg, body...)
		if len(msg) >= 4 {
			if msg[0] != 1 {
				return raw, nil, errors.New("tlsprint: first handshake message is not a ClientHello")
			}
			if want := 4 + (int(msg[1])<<16 | int(msg[2])<<8 | int(msg[3])); len(msg) >= want {
				return raw, msg[:want], nil
			}
		}
		if len(raw) > 1<<16 {
			return raw, nil, errors.New("tlsprint: ClientHello too long")
		}
	}
}

// HelloMessage returns the ClientHello handshake message held in raw, a
// run of TLS records, and reports whether raw holds all of it.
func HelloMessage(raw []byte) ([]byte, bool) {
	var msg []byte
	for len(raw) >= 5 && raw[0] == 0x16 {
		n := int(binary.BigEndian.Uint16(raw[3:]))
		if len(raw) < 5+n {
			return nil, false
		}
		msg, raw = append(msg, raw[5:5+n]...), raw[5+n:]
		if len(msg) >= 4 {
			if want := 4 + (int(msg[1])<<16 | int(msg[2])<<8 | int(msg[3])); msg[0] == 1 && len(msg) >= want {
				return msg[:want], true
			}
		}
	}
	return nil, false
}

type reader struct {
	b   []byte
	err bool
}

func (r *reader) n(k int) []byte {
	if r.err || len(r.b) < k {
		r.err = true
		return nil
	}
	v := r.b[:k]
	r.b = r.b[k:]
	return v
}
func (r *reader) u8() int {
	v := r.n(1)
	if v == nil {
		return 0
	}
	return int(v[0])
}
func (r *reader) word() uint16 {
	v := r.n(2)
	if v == nil {
		return 0
	}
	return binary.BigEndian.Uint16(v)
}
func (r *reader) u16() int { return int(r.word()) }
func (r *reader) u24() int {
	v := r.n(3)
	if v == nil {
		return 0
	}
	return int(v[0])<<16 | int(v[1])<<8 | int(v[2])
}
func (r *reader) vec8() *reader  { return &reader{b: r.n(r.u8()), err: r.err} }
func (r *reader) vec16() *reader { return &reader{b: r.n(r.u16()), err: r.err} }
func (r *reader) u16s() []uint16 {
	var out []uint16
	for len(r.b) >= 2 {
		out = append(out, r.word())
	}
	return out
}

// ParseClientHello parses a ClientHello handshake message (with its
// four-byte header).
func ParseClientHello(msg []byte) (*Hello, error) {
	r := &reader{b: msg}
	if r.u8() != 1 {
		return nil, errors.New("tlsprint: not a ClientHello")
	}
	body := &reader{b: r.n(r.u24())}
	h := &Hello{LegacyVersion: body.word()}
	body.n(32)
	h.SessionIDLen = len(body.vec8().b)
	h.Ciphers = body.vec16().u16s()
	h.Compression = slices.Clone(body.vec8().b)
	exts := body.vec16()
	for len(exts.b) > 0 && !exts.err {
		t := exts.word()
		d := exts.vec16()
		if d.err {
			exts.err = true
			break
		}
		h.Extensions = append(h.Extensions, Ext{Type: t, Data: slices.Clone(d.b)})
		switch t {
		case 0: // server_name
			l := (&reader{b: d.b}).vec16()
			if l.u8() == 0 {
				h.SNI = string(l.vec16().b)
			}
		case 16: // ALPN
			l := (&reader{b: d.b}).vec16()
			for len(l.b) > 0 && !l.err {
				h.ALPN = append(h.ALPN, string(l.vec8().b))
			}
		case 43: // supported_versions
			h.Versions = (&reader{b: d.b}).vec8().u16s()
		case 13: // signature_algorithms
			h.SigAlgs = (&reader{b: d.b}).vec16().u16s()
		}
	}
	if r.err || body.err || exts.err {
		return nil, errors.New("tlsprint: malformed ClientHello")
	}
	return h, nil
}

func hex4(v []uint16) []string {
	out := make([]string, 0, len(v))
	for _, x := range v {
		if !IsGREASE(x) {
			out = append(out, fmt.Sprintf("%04x", x))
		}
	}
	return out
}

func hash12(s string) string {
	if s == "" {
		return "000000000000"
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

// JA4 is the hello's JA4 fingerprint (FoxIO, TCP form).
func (h *Hello) JA4() string {
	ver := "00"
	best := uint16(0)
	for _, v := range h.Versions {
		if !IsGREASE(v) && v > best {
			best = v
		}
	}
	if best == 0 {
		best = h.LegacyVersion
	}
	switch best {
	case 0x0304:
		ver = "13"
	case 0x0303:
		ver = "12"
	case 0x0302:
		ver = "11"
	case 0x0301:
		ver = "10"
	}
	sni := "i"
	if h.SNI != "" {
		sni = "d"
	}
	ciphers := hex4(h.Ciphers)
	var types []uint16
	for _, e := range h.Extensions {
		types = append(types, e.Type)
	}
	exts := hex4(types)
	alpn := "00"
	if len(h.ALPN) > 0 && h.ALPN[0] != "" {
		a := h.ALPN[0]
		alpn = string(a[0]) + string(a[len(a)-1])
	}
	a := fmt.Sprintf("t%s%s%02d%02d%s", ver, sni, min(len(ciphers), 99), min(len(exts), 99), alpn)
	sort.Strings(ciphers)
	var rest []string
	for _, e := range exts {
		if e != "0000" && e != "0010" {
			rest = append(rest, e)
		}
	}
	sort.Strings(rest)
	c := strings.Join(rest, ",")
	if s := hex4(h.SigAlgs); len(s) > 0 {
		c += "_" + strings.Join(s, ",")
	}
	return a + "_" + hash12(strings.Join(ciphers, ",")) + "_" + hash12(c)
}

// volatile extensions carry per-connection values (keys, random padding,
// tickets, GREASE ECH payloads); only their presence identifies a client.
var volatile = map[uint16]bool{
	21:     true, // padding: its length follows the SNI length
	35:     true, // session_ticket
	41:     true, // pre_shared_key
	51:     true, // key_share: groups compared separately
	0xfe0d: true, // encrypted_client_hello (GREASE payload is random)
}

// Identity lists every part of the hello that identifies the client, one
// item per line: two hellos from the same client build, to the same host,
// give the same lines. Random values, key material and GREASE code points
// are left out (GREASE positions are kept), and extensions are listed in
// sorted order because Chromium shuffles them on every connection.
func (h *Hello) Identity() []string {
	g := func(v uint16) string {
		if IsGREASE(v) {
			return "GREASE"
		}
		return fmt.Sprintf("%04x", v)
	}
	list := func(v []uint16) string {
		s := make([]string, len(v))
		for i, x := range v {
			s[i] = g(x)
		}
		return strings.Join(s, ",")
	}
	out := []string{
		"ja4 " + h.JA4(),
		fmt.Sprintf("legacy_version %04x", h.LegacyVersion),
		fmt.Sprintf("session_id_len %d", h.SessionIDLen),
		"ciphers " + list(h.Ciphers),
		"compression " + hex.EncodeToString(h.Compression),
		"alpn " + strings.Join(h.ALPN, ","),
	}
	var ext []string
	for _, e := range h.Extensions {
		line := "ext " + g(e.Type)
		switch {
		case IsGREASE(e.Type):
			line += fmt.Sprintf(" len=%d", len(e.Data))
		case e.Type == 51:
			line += " groups=" + list(keyShareGroups(e.Data))
		case volatile[e.Type]:
		default:
			line += " " + normalise(e.Type, e.Data)
		}
		ext = append(ext, line)
	}
	sort.Strings(ext)
	out = append(out, ext...)
	if len(h.Extensions) > 0 && IsGREASE(h.Extensions[0].Type) {
		out = append(out, "ext order: GREASE first")
	}
	return out
}

// normalise replaces GREASE values inside the extensions that carry them.
func normalise(t uint16, d []byte) string {
	switch t {
	case 10, 43, 13, 27: // groups, versions, sigalgs, cert compression
		var v []uint16
		if t == 43 || t == 27 {
			v = (&reader{b: d}).vec8().u16s()
		} else {
			v = (&reader{b: d}).vec16().u16s()
		}
		s := make([]string, len(v))
		for i, x := range v {
			s[i] = fmt.Sprintf("%04x", x)
			if IsGREASE(x) {
				s[i] = "GREASE"
			}
		}
		return strings.Join(s, ",")
	}
	return hex.EncodeToString(d)
}

func keyShareGroups(d []byte) []uint16 {
	r := (&reader{b: d}).vec16()
	var out []uint16
	for len(r.b) > 0 && !r.err {
		out = append(out, r.word())
		r.vec16()
	}
	return out
}
