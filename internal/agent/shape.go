// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2/hpack"

	"github.com/afterfault/openbase/internal/tlsprint"
)

// When the diet terminates TLS for a host, the proxy's connection to the
// origin copies the handshake of the Chromium in the sandbox image instead
// of showing Go's: it sends the browser's own ClientHello (through uTLS),
// and on HTTP/2 the browser's SETTINGS, connection WINDOW_UPDATE, and for
// each request the browser's header order and HEADERS priority. Nothing is
// taken from a profile of another browser: what the origin sees is what
// this Chromium sent the proxy, so it can only ever claim to be the
// shipped Chromium. A ClientHello uTLS cannot copy is never replaced by
// Go's: the tunnel is relayed untouched instead (passOn).

// chromiumProfileMajor is the Chromium major version the copy was last
// checked against, by the integration test that captures both handshakes
// (TestFingerprintMatchesChromium). TestChromiumProfileMatchesImage fails
// when the browser image pins another major, so a Chromium upgrade reruns
// that check before it ships.
const chromiumProfileMajor = 156

// shapeHeader carries a request's capture from the interceptor's handler to
// the HTTP/2 rewriter, which removes it before the request leaves.
const shapeHeader = "X-Openbase-Shape"

// helloSpec turns the browser's ClientHello, as recorded from the tunnel
// (TLS records), into a uTLS spec. Extensions uTLS does not model are kept
// byte for byte.
func helloSpec(raw []byte) (*utls.ClientHelloSpec, error) {
	msg, ok := tlsprint.HelloMessage(raw)
	if !ok || len(msg) > 0xffff {
		return nil, errors.New("no complete ClientHello recorded")
	}
	rec := make([]byte, 5, 5+len(msg))
	rec[0], rec[1], rec[2] = 0x16, 3, 1
	binary.BigEndian.PutUint16(rec[3:], uint16(len(msg))) //nolint:gosec // checked above: at most 0xffff
	f := &utls.Fingerprinter{AllowBluntMimicry: true}
	return f.FingerprintClientHello(append(rec, msg...))
}

// shapedTLS runs the TLS handshake on raw, an already-checked connection to
// the origin, with a copy of the browser's ClientHello. reshuffle permutes
// the extensions as Chromium does for each new connection.
func (m *mitm) shapedTLS(ctx context.Context, raw net.Conn, host string, hello []byte, insecure, reshuffle bool) (*utls.UConn, error) {
	spec, err := helloSpec(hello)
	if err != nil {
		return nil, err
	}
	if reshuffle {
		spec.Extensions = utls.ShuffleChromeTLSExtensions(spec.Extensions)
	}
	u := utls.UClient(raw, &utls.Config{ServerName: host, RootCAs: m.roots, MinVersion: utls.VersionTLS12,
		InsecureSkipVerify: insecure}, utls.HelloCustom) // #nosec G402 -- only when the session set ignoreCertificateErrors
	if err := u.ApplyPreset(spec); err != nil {
		return nil, err
	}
	if err := u.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return u, nil
}

// shapedConn is an origin connection with the browser's handshake. It
// reports its TLS state the way net/http expects of a *tls.Conn, so the
// transport speaks HTTP/2 over it when the origin chose h2, and then its
// frames pass through h2Rewriter.
type shapedConn struct {
	*utls.UConn
	h2 *h2Rewriter
}

func newShapedConn(u *utls.UConn, conn *mitmConn) *shapedConn {
	c := &shapedConn{UConn: u}
	if u.ConnectionState().NegotiatedProtocol == "h2" && conn != nil && conn.tap != nil {
		c.h2 = newH2Rewriter(u, conn.tap, &conn.shapes)
	}
	return c
}

func (c *shapedConn) ConnectionState() tls.ConnectionState {
	s := c.UConn.ConnectionState()
	return tls.ConnectionState{Version: s.Version, HandshakeComplete: s.HandshakeComplete, DidResume: s.DidResume,
		CipherSuite: s.CipherSuite, NegotiatedProtocol: s.NegotiatedProtocol,
		ServerName: s.ServerName, PeerCertificates: s.PeerCertificates, VerifiedChains: s.VerifiedChains}
}

func (c *shapedConn) Write(p []byte) (int, error) {
	if c.h2 != nil {
		return c.h2.Write(p)
	}
	return c.UConn.Write(p)
}

func (c *shapedConn) Read(p []byte) (int, error) {
	n, err := c.UConn.Read(p)
	if c.h2 != nil && n > 0 {
		c.h2.observe(p[:n])
	}
	return n, err
}

// h2Request is what the browser sent for one request: its header fields
// in order and its HEADERS priority.
type h2Request struct {
	stream uint32
	seq    uint64 // arrival order, for evicting the oldest
	prio   *tlsprint.Priority
	fields []tlsprint.Field
}

// h2Tap reads the browser's HTTP/2 frames as the interceptor's server
// reads them, to learn what the browser would have sent the origin.
type h2Tap struct {
	mu       sync.Mutex
	sc       tlsprint.Scanner
	dec      *hpack.Decoder
	fields   []tlsprint.Field
	block    []byte
	head     tlsprint.Frame
	prio     *tlsprint.Priority
	settings []tlsprint.Setting
	window   uint32
	seen     bool // the first SETTINGS frame
	pending  map[string][]*h2Request
	count    int
	next     uint64
	broken   bool
	// sent reads the server's frames to the browser, for streams it
	// refused or reset before their handler took the capture.
	sent       tlsprint.Scanner
	sentBroken bool
}

// maxPendingCaptures bounds captures no handler took; past it the oldest
// is dropped, never one just captured.
const maxPendingCaptures = 512

// frameRSTStream is HTTP/2's RST_STREAM frame type.
const frameRSTStream = 0x3

func newH2Tap() *h2Tap {
	t := &h2Tap{sc: tlsprint.Scanner{Preface: true}, pending: map[string][]*h2Request{}}
	t.dec = hpack.NewDecoder(1<<16, func(f hpack.HeaderField) { t.fields = append(t.fields, tlsprint.Field{Name: f.Name, Value: f.Value}) })
	return t
}

func (t *h2Tap) feed(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.broken {
		return
	}
	if err := t.sc.Feed(p, t.frame); err != nil {
		t.broken = true
	}
}

func (t *h2Tap) frame(f tlsprint.Frame) error {
	switch f.Type {
	case tlsprint.FrameSettings:
		if f.Flags&tlsprint.FlagAck == 0 && !t.seen {
			t.seen, t.settings = true, tlsprint.ParseSettings(f.Payload)
		}
	case tlsprint.FrameWindowUpdate:
		if f.Stream == 0 && t.window == 0 && len(f.Payload) == 4 {
			t.window = binary.BigEndian.Uint32(f.Payload) & 0x7fffffff
		}
	case frameRSTStream:
		t.drop(f.Stream) // the browser cancelled the request
	case tlsprint.FrameHeaders, tlsprint.FrameContinuation:
		b, prio, err := tlsprint.HeaderBlock(f)
		if err != nil {
			return err
		}
		if f.Type == tlsprint.FrameHeaders {
			t.head, t.prio, t.block = f, prio, t.block[:0]
		}
		t.block = append(t.block, b...)
		if f.Flags&tlsprint.FlagEndHeaders == 0 {
			return nil
		}
		t.fields = nil
		if _, err := t.dec.Write(t.block); err != nil {
			return err
		}
		if err := t.dec.Close(); err != nil {
			return err
		}
		t.add(&h2Request{stream: t.head.Stream, prio: t.prio, fields: t.fields})
	}
	return nil
}

func (t *h2Tap) add(r *h2Request) {
	var method, authority, path string
	for _, f := range r.fields {
		switch f.Name {
		case ":method":
			method = f.Value
		case ":authority":
			authority = f.Value
		case ":path":
			path = f.Value
		}
	}
	if method == "" {
		return // trailers
	}
	if t.count >= maxPendingCaptures {
		t.evictOldest()
	}
	t.next++
	r.seq = t.next
	k := method + " " + authority + " " + path
	t.pending[k] = append(t.pending[k], r)
	t.count++
}

// evictOldest drops the capture that has waited longest.
func (t *h2Tap) evictOldest() {
	var key string
	var at int
	var seq uint64
	for k, q := range t.pending {
		for i, c := range q {
			if seq == 0 || c.seq < seq {
				key, at, seq = k, i, c.seq
			}
		}
	}
	if seq != 0 {
		t.remove(key, at)
	}
}

func (t *h2Tap) remove(k string, i int) {
	q := t.pending[k]
	if len(q) == 1 {
		delete(t.pending, k)
	} else {
		t.pending[k] = slices.Delete(q, i, i+1)
	}
	t.count--
}

// drop forgets the capture of a stream that will never reach a handler.
func (t *h2Tap) drop(stream uint32) {
	for k, q := range t.pending {
		for i, c := range q {
			if c.stream == stream {
				t.remove(k, i)
				return
			}
		}
	}
}

// wrote reads what the server sent the browser: a stream it reset
// (REFUSED_STREAM, before its handler ran) is retried by the browser on a
// new stream, so its capture must not wait for the retry's handler.
func (t *h2Tap) wrote(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sentBroken {
		return
	}
	if err := t.sent.Feed(p, func(f tlsprint.Frame) error {
		if f.Type == frameRSTStream {
			t.drop(f.Stream)
		}
		return nil
	}); err != nil {
		t.sentBroken = true
	}
}

// matchFields are the fields that tell apart two captures of one URL (an
// image and a preload of it, say): the server's request carries them as
// the browser sent them.
var matchFields = []string{"sec-fetch-dest", "sec-fetch-mode", "priority", "accept", "range", "purpose", "sec-purpose"}

// matches reports whether the capture's distinguishing fields have the
// values r arrived with.
func (c *h2Request) matches(r *http.Request) bool {
	for _, name := range matchFields {
		var v []string
		for _, f := range c.fields {
			if f.Name == name {
				v = append(v, f.Value)
			}
		}
		if !slices.Equal(v, r.Header.Values(name)) {
			return false
		}
	}
	return true
}

// take returns the capture of r, the request the server just read: of the
// captures of its URL, the oldest whose distinguishing fields match, or
// else the oldest.
func (t *h2Tap) take(r *http.Request) *h2Request {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := r.Method + " " + r.Host + " " + r.RequestURI
	q := t.pending[k]
	if len(q) == 0 {
		return nil
	}
	i := slices.IndexFunc(q, func(c *h2Request) bool { return c.matches(r) })
	if i < 0 {
		i = 0
	}
	c := q[i]
	t.remove(k, i)
	return c
}

// h2Profile is the browser's connection-level HTTP/2 behaviour.
type h2Profile struct {
	settings []tlsprint.Setting
	window   uint32
}

func (t *h2Tap) profile() (h2Profile, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return h2Profile{settings: t.settings, window: t.window}, t.seen
}

// streamWindow is the per-stream receive window the browser grants.
func (p h2Profile) streamWindow() int64 {
	for _, s := range p.settings {
		if s.ID == 4 {
			return int64(s.Val)
		}
	}
	return 65535
}

// transport sets Go's HTTP/2 client to the receive windows and header
// limits the browser announces, so the rewritten SETTINGS describe what
// the client really accepts.
func (p h2Profile) transport(t *http.Transport) {
	c := &http.HTTP2Config{MaxReceiveBufferPerStream: int(p.streamWindow()), MaxReceiveBufferPerConnection: int(p.window)}
	if p.window == 0 {
		c.MaxReceiveBufferPerConnection = 65535
	}
	for _, s := range p.settings {
		switch s.ID {
		case 1:
			c.MaxDecoderHeaderTableSize = int(s.Val)
		case 6:
			t.MaxResponseHeaderBytes = int64(s.Val)
		}
	}
	t.HTTP2 = c
}

// h2Rewriter sits between Go's HTTP/2 client and an origin. It replaces
// the client's first SETTINGS and connection WINDOW_UPDATE with the
// browser's, and re-encodes each HEADERS frame with the browser's field
// order, values and priority for that request (found by shapeHeader).
// Everything else passes unchanged.
type h2Rewriter struct {
	out    io.Writer
	tap    *h2Tap
	shapes *sync.Map // capture id -> *h2Request

	sc       tlsprint.Scanner
	dec      *hpack.Decoder
	got      []hpack.HeaderField
	head     tlsprint.Frame
	block    []byte
	inBlock  bool
	enc      *hpack.Encoder
	ebuf     bytes.Buffer
	table    uint32
	settings bool
	window   bool
	streams  map[uint32]uint32 // browser stream -> stream on this connection
	wbuf     []byte

	peerTable atomic.Uint32
	peerFrame atomic.Uint32

	// read side, used only by the reading goroutine
	rhdr  [9]byte
	rn    int
	rleft int
	rset  bool
	rbuf  []byte
}

func newH2Rewriter(out io.Writer, tap *h2Tap, shapes *sync.Map) *h2Rewriter {
	r := &h2Rewriter{out: out, tap: tap, shapes: shapes, sc: tlsprint.Scanner{Preface: true}, table: 4096, streams: map[uint32]uint32{}}
	r.dec = hpack.NewDecoder(1<<16, func(f hpack.HeaderField) { r.got = append(r.got, f) })
	r.enc = hpack.NewEncoder(&r.ebuf)
	r.peerTable.Store(4096)
	r.peerFrame.Store(16384)
	return r
}

// Write takes what Go's client writes, in any chunks, and sends whole
// frames, rewritten, to the origin.
func (r *h2Rewriter) Write(p []byte) (int, error) {
	r.wbuf = r.wbuf[:0]
	if err := r.sc.Feed(p, r.frame); err != nil {
		return 0, err
	}
	if len(r.wbuf) > 0 {
		if _, err := r.out.Write(r.wbuf); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (r *h2Rewriter) frame(f tlsprint.Frame) error {
	switch {
	case f.Type == tlsprint.FrameSettings && f.Flags&tlsprint.FlagAck == 0 && !r.settings:
		r.settings = true
		if p, ok := r.tap.profile(); ok {
			payload := make([]byte, 0, 6*len(p.settings))
			for _, s := range p.settings {
				payload = binary.BigEndian.AppendUint16(payload, s.ID)
				payload = binary.BigEndian.AppendUint32(payload, s.Val)
			}
			r.put(tlsprint.FrameSettings, 0, 0, payload)
			return nil
		}
	case f.Type == tlsprint.FrameWindowUpdate && f.Stream == 0 && !r.window:
		r.window = true
		if p, ok := r.tap.profile(); ok {
			if p.window == 0 {
				return nil // the browser sent none
			}
			r.put(tlsprint.FrameWindowUpdate, 0, 0, binary.BigEndian.AppendUint32(nil, p.window))
			return nil
		}
	case f.Type == tlsprint.FrameHeaders:
		b, _, err := tlsprint.HeaderBlock(f)
		if err != nil {
			return err
		}
		r.head, r.block, r.inBlock = f, append(r.block[:0], b...), true
		if f.Flags&tlsprint.FlagEndHeaders != 0 {
			return r.headers()
		}
		return nil
	case f.Type == tlsprint.FrameContinuation && r.inBlock:
		r.block = append(r.block, f.Payload...)
		if f.Flags&tlsprint.FlagEndHeaders != 0 {
			return r.headers()
		}
		return nil
	}
	r.wbuf = append(r.wbuf, f.Raw...)
	return nil
}

func (r *h2Rewriter) put(typ, flags uint8, stream uint32, payload []byte) {
	n := len(payload)
	r.wbuf = append(r.wbuf, byte(n>>16), byte(n>>8), byte(n), typ, flags) //nolint:gosec // n is below the peer's frame size, under 1<<24
	r.wbuf = binary.BigEndian.AppendUint32(r.wbuf, stream)
	r.wbuf = append(r.wbuf, payload...)
}

func (r *h2Rewriter) headers() error {
	r.inBlock = false
	r.got = r.got[:0]
	if _, err := r.dec.Write(r.block); err != nil {
		return err
	}
	if err := r.dec.Close(); err != nil {
		return err
	}
	fields, req := r.order(r.got)
	if size := min(r.peerTable.Load(), 4096); size != r.table {
		r.enc.SetMaxDynamicTableSizeLimit(size)
		r.table = size
	}
	r.ebuf.Reset()
	for _, f := range fields {
		if err := r.enc.WriteField(hpack.HeaderField{Name: f.Name, Value: f.Value}); err != nil {
			return err
		}
	}
	block := r.ebuf.Bytes()
	flags := r.head.Flags & tlsprint.FlagEndStream
	var prio []byte
	if req != nil && req.prio != nil {
		dep := uint32(0)
		if req.prio.Stream != 0 {
			dep = r.streams[req.prio.Stream]
		}
		if req.prio.Exclusive {
			dep |= 1 << 31
		}
		prio = append(binary.BigEndian.AppendUint32(nil, dep), req.prio.Weight)
		flags |= tlsprint.FlagPriority
	}
	if req != nil {
		if len(r.streams) > 4096 {
			clear(r.streams)
		}
		r.streams[req.stream] = r.head.Stream
	}
	maxFrame := int(r.peerFrame.Load())
	k := min(len(block), maxFrame-len(prio))
	first := append(prio, block[:k]...)
	block = block[k:]
	if len(block) == 0 {
		flags |= tlsprint.FlagEndHeaders
	}
	r.put(tlsprint.FrameHeaders, flags, r.head.Stream, first)
	for len(block) > 0 {
		k := min(len(block), maxFrame)
		var fl uint8
		if k == len(block) {
			fl = tlsprint.FlagEndHeaders
		}
		r.put(tlsprint.FrameContinuation, fl, r.head.Stream, block[:k])
		block = block[k:]
	}
	return nil
}

// order picks the fields to send for one request. With the browser's
// capture, the browser's list is sent as it was when it says the same as
// Go's; otherwise Go's fields go in the browser's order, cookie crumbs
// kept, and fields the browser did not send go last.
func (r *h2Rewriter) order(got []hpack.HeaderField) ([]tlsprint.Field, *h2Request) {
	var id string
	goList := make([]tlsprint.Field, 0, len(got))
	for _, f := range got {
		if f.Name == "x-openbase-shape" {
			id = f.Value
			continue
		}
		goList = append(goList, tlsprint.Field{Name: f.Name, Value: f.Value})
	}
	var req *h2Request
	if id != "" {
		if v, ok := r.shapes.LoadAndDelete(id); ok {
			req = v.(*h2Request)
		}
	}
	if req == nil {
		return goList, nil
	}
	if sameFields(req.fields, goList) {
		return req.fields, req
	}
	values := map[string][]string{}
	for _, f := range goList {
		values[f.Name] = append(values[f.Name], f.Value)
	}
	var crumbs []string
	for _, f := range req.fields {
		if f.Name == "cookie" {
			crumbs = append(crumbs, f.Value)
		}
	}
	if v := values["cookie"]; len(v) == 1 && len(crumbs) > 1 && v[0] == joinCookies(crumbs) {
		values["cookie"] = crumbs
	}
	out := make([]tlsprint.Field, 0, len(goList))
	for _, f := range req.fields {
		if v := values[f.Name]; len(v) > 0 {
			out = append(out, tlsprint.Field{Name: f.Name, Value: v[0]})
			values[f.Name] = v[1:]
		}
	}
	for _, f := range goList {
		if v := values[f.Name]; len(v) > 0 {
			out = append(out, tlsprint.Field{Name: f.Name, Value: v[0]})
			values[f.Name] = v[1:]
		}
	}
	return out, req
}

func joinCookies(c []string) string {
	var b bytes.Buffer
	for i, s := range c {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(s)
	}
	return b.String()
}

// sameFields reports whether two header lists carry the same fields, in
// any order, counting cookie crumbs as the one cookie they join to.
func sameFields(a, b []tlsprint.Field) bool {
	key := func(l []tlsprint.Field) map[string]string {
		m := map[string]string{}
		var cookies []string
		for _, f := range l {
			if f.Name == "cookie" {
				cookies = append(cookies, f.Value)
				continue
			}
			m[f.Name] += strconv.Quote(f.Value)
		}
		if cookies != nil {
			m["cookie"] = joinCookies(cookies)
		}
		return m
	}
	ka, kb := key(a), key(b)
	if len(ka) != len(kb) {
		return false
	}
	for k, v := range ka {
		if w, ok := kb[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// observe reads the origin's frames as Go's client reads them, for the two
// settings the rewriter's encoder must follow: the header table size and
// the largest frame.
func (r *h2Rewriter) observe(p []byte) {
	for len(p) > 0 {
		if r.rn < 9 {
			k := copy(r.rhdr[r.rn:], p)
			r.rn += k
			p = p[k:]
			if r.rn < 9 {
				return
			}
			r.rleft = int(r.rhdr[0])<<16 | int(r.rhdr[1])<<8 | int(r.rhdr[2])
			r.rset = r.rhdr[3] == tlsprint.FrameSettings && r.rhdr[4]&tlsprint.FlagAck == 0
			r.rbuf = r.rbuf[:0]
		}
		k := min(len(p), r.rleft)
		if r.rset {
			r.rbuf = append(r.rbuf, p[:k]...)
		}
		p, r.rleft = p[k:], r.rleft-k
		if r.rleft == 0 {
			if r.rset {
				for _, s := range tlsprint.ParseSettings(r.rbuf) {
					switch s.ID {
					case 1:
						r.peerTable.Store(s.Val)
					case 5:
						r.peerFrame.Store(max(16384, min(s.Val, 1<<24-1)))
					}
				}
			}
			r.rn = 0
		}
	}
}

// tapConn is an intercepted browser connection whose HTTP/2 frames feed an
// h2Tap as the server reads them.
type tapConn struct {
	*tls.Conn
	tap *h2Tap
}

func (c *tapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.tap.feed(p[:n])
	}
	return n, err
}

func (c *tapConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.tap.wrote(p[:n])
	}
	return n, err
}
