// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/afterfault/openbase/internal/tlsprint"
)

// chromium156Hello is a ClientHello the image's Chromium 156 (headless)
// sent to fp.example.test, as TLS records.
const chromium156Hello = "" +
	"160301077e0100077a03035fa888bb45f23d71a1da5eb8916b146a138ab3e551af8bf267ee63996222b9de2088ff751d" +
	"557100c56eed7450871f0e898adc8d4c28260ec0cd6f670ae191ae0500204a4a130113021303c02bc02fc02cc030cca9" +
	"cca8c013c014009c009d002f0035010007113a3a000000120000002d000201010010000e000c02683208687474702f31" +
	"2e3100000014001200000f66702e6578616d706c652e74657374002b0007064a4a03040303000d001a00186a6a090409" +
	"05090604030804040105030805050108060601001b0003020002000b00020100ca3400ba00b80582df1302010582df13" +
	"02060582df13020d0582df13020e0582df13020f0582df1302120582df1302130582df13021408839a648c9b2d010708" +
	"839a648c9b2d010808839a648c9b2d010908839a648c9b2d010a08839a648c9b2d010b08839a648c9b2d010c08839a64" +
	"8c9b2d010d08839a648c9b2d011208839a648c9b2d011304d679090104d679090404d679090504d679090604d6790907" +
	"04d679090804d679090a04d679090b04d679090c04d679090d04d679090fff01000100fe0d00ba00000100012e002091" +
	"7a6f8a4a74f7f67e037c5ade71c985ec4d7088b79f004a321f5cd8362f47600090ec5485e6d0cfc4900d5331d55f1803" +
	"0be2b4ce40f3e667f2273725e11747c21a858188352035726fd0aa3aca962177b2bfb4bd0d41b17b6a2608009a2a395e" +
	"c4a48115b7207164cdfa9dfdc686eeb4aa74fe49968c46220e9578e72f1410830586861348d488066bc72cb9fadb773b" +
	"c0cbba2e8ecc515b70ccff3c7f98630978964dc61ce472ee8de6e802f598e2e284003304ef04edbaba00010011ec04c0" +
	"e37930a7243f57db0dcdaa06bf57003e5a10312b953c28c36891c49f85cc37c40cf9a415b3745ab2a444f17678d06264" +
	"e91c74e0ebaf71402861420ddbc05d29f37a797773ab705833a5cc6a8b669d1a465e474520307f29c011979a7b96dc41" +
	"8d55a28512144926409a25ceabc756913b494c50608768324b68bccb91822d166248679cba04abce62269d711fbb5084" +
	"12981307a05377777dc428065a999113c3b0170895d850b1cad2b73aa55aedf8a5d524176c99969d08b72a85b9c3947d" +
	"93398ce15626ebdc98d436179fd89364e294eccb72de7bc433972f35f072e165cadb966a80875cfb2ba2371275f816c5" +
	"034727604972ddb089398247f416bc1f9b5dda140384807cd3f939bb0224f8c92ec491bf30e06590b6873877a1f4d477" +
	"a6443ad3671079d762d82586af53b2d79242ec7b68e39a238db68afa144cdf943c347853b3a9c137746b7bc05ebb731d" +
	"9a0602a9b49668b581c71c9a2cb81b98f69008f91e211b81ad5c402625a02228586f5453e0d43af50aa9cf34b676443c" +
	"9f28baeabc9337094f9a889f3703b970f90de73725890c58f42709beac2f3082468793cdf47770a1f482605a3ffb51c0" +
	"8a452625eb8d43f37312723e57e52fc7fa6af211772c299eec39c96443624c741e8245b910986c6a369ccc6c996ca58a" +
	"1e04c386a8a31938c439515bbfc81d9bfc3e66a38b1901710852c24d2a221e428db757b69012c597e3bc60da88aa9a9c" +
	"d620cb957402395563912727f7b8b886032788049460f3215717ae20c71b27d83f9f378339f4494c2c4c76403337687c" +
	"b76b3ab520202c230116027ef81974564343facc0c720b492df10b73f8ce6c61428d6ba89b682474545da4749e240657" +
	"a2e0b97d877e9c5b3e562565c20b6f734b0196a25ef4bcbb7779b2c0c20fce06648e828957504a1da8c2f3e08a702445" +
	"e197afe3c82bc9555217907278ac001811b3df12919503135bbb3db640bd5a812640fc4c90e33eb72b4759ba638612c5" +
	"803646306aa8785cac117bc50fc1b589703949146cd41706fca0a48f282078b52e432b5dfb2b1a9149b6c7094bba73b7" +
	"c995b2d5229a31f549815273ef7608432229c4199b36f86a402a3ae0a9cdd7020615e53a6ef714646cb86c067608776e" +
	"caea0f93184957d89fad897ccb9ca88a17b39e407b1c055fc1b860e65c13627c314e7aa8e9e886fdf550b4398ff7a8ab" +
	"e7c590cddb980ea26280cc8e2c37b8d7c29070b0b9a906395c239d84d5692a7c332c73510d12abd7263a5bc74f82862a" +
	"d3b5a549661df10aca5d8903392a7cbf71b6c2115b8da024d6c7b8f0d762d3825f2ef54602f5cce3c25745521ddb4b7a" +
	"7dda839fa19c9c904a892409691260f3c6441d61859882457a30907a33153fa44f8765500658b64e2ca611a9a089d63c" +
	"cc723ce4cc60f76881717964acec488b195d56041dad92be3d4c694d900465d5456d191636f70a48e89909b52f59579c" +
	"b58c9db26c1274cbc691742a8dea7992399aa7968ce945cd6c366fd9b0b34d151c2b2380a831427b93893852215742ca" +
	"99d73ca1d9709d8645efea836e1c84e308028afb42cd254fbe902a5e52888f7b4a8d91576356ce6b4c013de58c2ae659" +
	"70c077b6cef749d39e7ecbe2d89a0881f5454e675da002793e0b44caa8388cf1cf6da6eabbac4a354a9e7db19169b98a" +
	"432ee9a313a7ec2df261051fe84f8020001d00202f2db961d7b0097490135073296fc3bad3b4df7ebb57f0386c79e317" +
	"35e4ca6d002300000017000044cd00050003026832000a000c000ababa11ec001d001700180005000501000000006a6a" +
	"000100"

func chromeHello(t *testing.T) []byte {
	t.Helper()
	b, err := hex.DecodeString(chromium156Hello)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parseHello(t *testing.T, raw []byte) *tlsprint.Hello {
	t.Helper()
	msg, ok := tlsprint.HelloMessage(raw)
	if !ok {
		t.Fatal("no ClientHello")
	}
	h, err := tlsprint.ParseClientHello(msg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// sentHello is the ClientHello shapedTLS sends for hello.
func sentHello(t *testing.T, hello []byte, host string, reshuffle bool) *tlsprint.Hello {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // test
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return
		}
		defer c.Close() //nolint:errcheck // test
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = (&mitm{}).shapedTLS(ctx, c, host, hello, false, reshuffle)
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // test
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	raw, msg, err := tlsprint.ReadClientHello(c)
	if err != nil {
		t.Fatalf("read the proxy's hello: %v (%d bytes)", err, len(raw))
	}
	h, err := tlsprint.ParseClientHello(msg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The origin sees the browser's ClientHello: every identifying field of
// Chromium 156's hello, the JA4 included, on the first connection and on
// the reshuffled ones after it.
func TestShapedHelloIsChromiums(t *testing.T) {
	want := parseHello(t, chromeHello(t))
	if got := want.JA4(); got != "t13d1517h2_8daaf6152771_cb7bf5808d99" {
		t.Fatalf("fixture JA4 %s", got)
	}
	var orders []string
	for _, reshuffle := range []bool{false, true, true, true} {
		got := sentHello(t, chromeHello(t), "fp.example.test", reshuffle)
		if d := diffLines(want.Identity(), got.Identity()); d != "" {
			t.Fatalf("reshuffle=%v: the proxy's hello differs from Chromium's:\n%s", reshuffle, d)
		}
		var o []string
		for _, e := range got.Extensions {
			o = append(o, strconv.Itoa(int(e.Type)))
		}
		orders = append(orders, strings.Join(o, ","))
	}
	slices.Sort(orders)
	if len(slices.Compact(orders)) < 2 {
		t.Errorf("extension order never changed across connections: %v", orders)
	}
}

// Whatever the browser sends is what goes out: a Go client's hello, with
// and without h2, is copied as well.
func TestShapedHelloCopiesAnyBrowser(t *testing.T) {
	for _, protos := range [][]string{{"http/1.1"}, {"h2", "http/1.1"}} {
		a, b := net.Pipe()
		go func() { _ = tls.Client(a, &tls.Config{ServerName: "fp.example.test", NextProtos: protos}).Handshake() }()
		raw, _, err := tlsprint.ReadClientHello(b)
		_ = a.Close()
		_ = b.Close()
		if err != nil {
			t.Fatal(err)
		}
		want := parseHello(t, raw)
		got := sentHello(t, raw, "fp.example.test", false)
		if d := diffLines(want.Identity(), got.Identity()); d != "" {
			t.Fatalf("%v: differs:\n%s", protos, d)
		}
	}
}

func TestShapedHelloRefusesGarbage(t *testing.T) {
	for _, raw := range [][]byte{nil, {0x16, 3, 1, 0, 4, 1, 0, 0, 9}, []byte("GET / HTTP/1.1\r\n")} {
		if _, err := helloSpec(raw); err == nil {
			t.Errorf("%q: spec built", raw)
		}
	}
}

func diffLines(want, got []string) string {
	var b strings.Builder
	for _, l := range want {
		if !slices.Contains(got, l) {
			b.WriteString("- " + l + "\n")
		}
	}
	for _, l := range got {
		if !slices.Contains(want, l) {
			b.WriteString("+ " + l + "\n")
		}
	}
	return b.String()
}

// chromeFields is the header list Chromium 156 sends for a page.
func chromeFields(path string, cookies ...string) []hpack.HeaderField {
	f := []hpack.HeaderField{{Name: ":method", Value: "GET"}, {Name: ":authority", Value: "fp.example.test"}, {Name: ":scheme", Value: "https"},
		{Name: ":path", Value: path}, {Name: "sec-ch-ua", Value: `"Chromium";v="156", "Not-A.Brand";v="24"`}, {Name: "sec-ch-ua-mobile", Value: "?0"},
		{Name: "sec-ch-ua-platform", Value: `"Linux"`}, {Name: "upgrade-insecure-requests", Value: "1"},
		{Name: "user-agent", Value: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/156.0.0.0 Safari/537.36"},
		{Name: "accept", Value: "text/html"}, {Name: "sec-fetch-site", Value: "none"}, {Name: "sec-fetch-mode", Value: "navigate"},
		{Name: "sec-fetch-dest", Value: "document"}, {Name: "accept-encoding", Value: "gzip, deflate, br, zstd"}}
	for _, c := range cookies {
		f = append(f, hpack.HeaderField{Name: "cookie", Value: c})
	}
	return append(f, hpack.HeaderField{Name: "accept-language", Value: "en-US,en;q=0.9"}, hpack.HeaderField{Name: "priority", Value: "u=0, i"})
}

// h2Writer writes client frames the way a browser or Go's client would.
type h2Writer struct {
	buf bytes.Buffer
	fr  *http2.Framer
	enc *hpack.Encoder
	hb  bytes.Buffer
}

func newH2Writer() *h2Writer {
	w := &h2Writer{}
	w.buf.WriteString(tlsprint.ClientPreface)
	w.fr = http2.NewFramer(&w.buf, nil)
	w.enc = hpack.NewEncoder(&w.hb)
	return w
}

func (w *h2Writer) headers(t *testing.T, stream uint32, fields []hpack.HeaderField, prio http2.PriorityParam) {
	t.Helper()
	w.hb.Reset()
	for _, f := range fields {
		_ = w.enc.WriteField(f)
	}
	block := w.hb.Bytes()
	first := block[:min(len(block), 16000)]
	if err := w.fr.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: first, EndStream: true,
		EndHeaders: len(first) == len(block), Priority: prio}); err != nil {
		t.Fatal(err)
	}
	for block = block[len(first):]; len(block) > 0; {
		k := min(len(block), 16000)
		if err := w.fr.WriteContinuation(stream, k == len(block), block[:k]); err != nil {
			t.Fatal(err)
		}
		block = block[k:]
	}
}

// requests decodes every request in a client byte stream.
func requests(t *testing.T, b []byte) (settings []tlsprint.Setting, window uint32, reqs []*h2Request, frames []string) {
	t.Helper()
	tap := newH2Tap()
	tap.feed(b)
	if tap.broken {
		t.Fatal("stream does not parse")
	}
	sc := tlsprint.Scanner{Preface: true}
	_ = sc.Feed(b, func(f tlsprint.Frame) error {
		if f.Type != 0xff {
			frames = append(frames, tlsprint.FrameName(f.Type))
		}
		return nil
	})
	for _, q := range tap.pending {
		reqs = append(reqs, q...)
	}
	slices.SortFunc(reqs, func(a, b *h2Request) int { return int(a.stream) - int(b.stream) })
	return tap.settings, tap.window, reqs, frames
}

func fieldsOf(h []hpack.HeaderField) []tlsprint.Field {
	out := make([]tlsprint.Field, len(h))
	for i, f := range h {
		out[i] = tlsprint.Field{Name: f.Name, Value: f.Value}
	}
	return out
}

// The rewriter puts the browser's SETTINGS, connection window, header
// order and priority on Go's HTTP/2 connection, request by request, across
// CONTINUATION frames and cookie crumbs, and drops the capture hint.
func TestH2RewriterCopiesBrowser(t *testing.T) {
	big := strings.Repeat("v", 20000)
	crumbs := []string{"a=" + big, "b=" + big, "c=3"}
	// The browser's side: what the interceptor's server read.
	br := newH2Writer()
	_ = br.fr.WriteSettings(http2.Setting{ID: 1, Val: 65536}, http2.Setting{ID: 2, Val: 0}, http2.Setting{ID: 4, Val: 6291456}, http2.Setting{ID: 6, Val: 262144})
	_ = br.fr.WriteWindowUpdate(0, 15663105)
	prio := http2.PriorityParam{Exclusive: true, Weight: 255}
	br.headers(t, 1, chromeFields("/"), prio)
	br.headers(t, 3, chromeFields("/app", crumbs...), http2.PriorityParam{StreamDep: 1, Exclusive: true, Weight: 219})
	tap := newH2Tap()
	tap.feed(br.buf.Bytes())
	var shapes sync.Map
	for i, p := range []string{"/", "/app"} {
		req := tap.take(&http.Request{Method: "GET", Host: "fp.example.test", RequestURI: p})
		if req == nil {
			t.Fatalf("no capture for %s", p)
		}
		shapes.Store(strconv.Itoa(i), req)
	}
	// Go's side: its own settings, window and header order (sorted
	// regular fields, one joined cookie), on other stream numbers.
	goOrder := func(path, id string, cookies ...string) []hpack.HeaderField {
		f := chromeFields(path)
		slices.SortStableFunc(f, func(a, b hpack.HeaderField) int {
			if (a.Name[0] == ':') != (b.Name[0] == ':') {
				if a.Name[0] == ':' {
					return -1
				}
				return 1
			}
			if a.Name[0] == ':' {
				return 0
			}
			return strings.Compare(a.Name, b.Name)
		})
		if len(cookies) > 0 {
			f = append(f, hpack.HeaderField{Name: "cookie", Value: strings.Join(cookies, "; ")})
		}
		return append(f, hpack.HeaderField{Name: "x-openbase-shape", Value: id})
	}
	gw := newH2Writer()
	_ = gw.fr.WriteSettings(http2.Setting{ID: 2, Val: 0}, http2.Setting{ID: 4, Val: 4 << 20})
	_ = gw.fr.WriteWindowUpdate(0, 1<<30)
	gw.headers(t, 3, goOrder("/", "0"), http2.PriorityParam{})
	_ = gw.fr.WriteData(3, true, []byte("x"))
	gw.headers(t, 5, goOrder("/app", "1", crumbs...), http2.PriorityParam{})
	gw.headers(t, 7, goOrder("/other", "nope"), http2.PriorityParam{})

	var out bytes.Buffer
	rw := newH2Rewriter(&out, tap, &shapes)
	in := gw.buf.Bytes()
	for len(in) > 0 { // in odd chunks, as a writer may
		k := min(len(in), 7+len(in)%13)
		if n, err := rw.Write(in[:k]); err != nil || n != k {
			t.Fatalf("write: %d %v", n, err)
		}
		in = in[k:]
	}
	settings, window, reqs, frames := requests(t, out.Bytes())
	bs, bw, breqs, _ := requests(t, br.buf.Bytes())
	if !slices.Equal(settings, bs) || window != bw {
		t.Errorf("settings %v window %d, want the browser's %v %d", settings, window, bs, bw)
	}
	if !slices.Contains(frames, "CONTINUATION") || !slices.Contains(frames, "DATA") {
		t.Errorf("frames %v", frames)
	}
	if len(reqs) != 3 {
		t.Fatalf("%d requests", len(reqs))
	}
	for i, r := range reqs[:2] {
		if !slices.Equal(r.fields, breqs[i].fields) {
			t.Errorf("request %d fields:\n%v\nwant the browser's\n%v", i, r.fields, breqs[i].fields)
		}
	}
	if p := reqs[0].prio; p == nil || *p != (tlsprint.Priority{Exclusive: true, Stream: 0, Weight: 255}) {
		t.Errorf("first priority %+v", p)
	}
	// The second request depended on the browser's stream 1, which is
	// stream 3 here; the third has no capture and keeps Go's fields.
	if p := reqs[1].prio; p == nil || *p != (tlsprint.Priority{Exclusive: true, Stream: 3, Weight: 219}) || reqs[1].stream != 5 {
		t.Errorf("second priority %+v stream %d", p, reqs[1].stream)
	}
	if got, want := reqs[2].fields, fieldsOf(goOrder("/other", "nope")); !slices.Equal(got, want[:len(want)-1]) || reqs[2].prio != nil {
		t.Errorf("uncaptured request: %v %+v", got, reqs[2].prio)
	}
	for _, r := range reqs {
		for _, f := range r.fields {
			if f.Name == "x-openbase-shape" {
				t.Errorf("capture hint left on stream %d", r.stream)
			}
		}
	}
}

// Chromium writes a request's priority header when it hands the request to
// its HTTP/2 stream and the HEADERS weight when the frame goes out; a
// priority change in between (an image Blink raises once it is in the
// viewport) sends one urgency in the header and another's weight. The
// rewriter sends each request's pair as the browser sent it, never one
// derived from the other.
func TestH2RewriterCopiesSplitPriority(t *testing.T) {
	split := map[string]struct {
		header string
		weight uint8 // on the wire: weight minus one
	}{
		"/raised.gif":  {"u=2, i", 219}, // weight 220 is u=1's
		"/lowered.gif": {"u=1, i", 182}, // weight 183 is u=2's
		"/same.gif":    {"u=2, i", 182},
	}
	paths := []string{"/raised.gif", "/lowered.gif", "/same.gif"}
	fields := func(path string) []hpack.HeaderField {
		f := chromeFields(path)
		f[len(f)-1].Value = split[path].header
		return f
	}
	br := newH2Writer()
	_ = br.fr.WriteSettings(http2.Setting{ID: 1, Val: 65536})
	for i, p := range paths {
		br.headers(t, uint32(2*i+1), fields(p), http2.PriorityParam{Exclusive: true, Weight: split[p].weight}) //nolint:gosec // small test numbers
	}
	tap := newH2Tap()
	tap.feed(br.buf.Bytes())
	var shapes sync.Map
	gw := newH2Writer()
	_ = gw.fr.WriteSettings(http2.Setting{ID: 2, Val: 0})
	for i, p := range paths {
		r := &http.Request{Method: "GET", Host: "fp.example.test", RequestURI: p, Header: http.Header{}}
		for _, f := range fields(p) {
			if f.Name[0] != ':' {
				r.Header.Add(f.Name, f.Value)
			}
		}
		req := tap.take(r)
		if req == nil {
			t.Fatalf("no capture for %s", p)
		}
		shapes.Store(strconv.Itoa(i), req)
		gw.headers(t, uint32(2*i+1), append(fields(p), hpack.HeaderField{Name: "x-openbase-shape", Value: strconv.Itoa(i)}), http2.PriorityParam{}) //nolint:gosec // small test numbers
	}
	var out bytes.Buffer
	if _, err := newH2Rewriter(&out, tap, &shapes).Write(gw.buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	_, _, reqs, _ := requests(t, out.Bytes())
	if len(reqs) != len(paths) {
		t.Fatalf("%d requests", len(reqs))
	}
	for i, r := range reqs {
		p := paths[i]
		if got := r.prio; got == nil || got.Weight != split[p].weight {
			t.Errorf("%s: priority %+v, want the browser's weight %d", p, got, int(split[p].weight)+1)
		}
		if !slices.Equal(r.fields, fieldsOf(fields(p))) {
			t.Errorf("%s: fields %v, want the browser's", p, r.fields)
		}
	}
}

// When the browser and Go disagree on a value (the proxy changed a
// header), Go's value is sent, in the browser's position.
func TestH2RewriterKeepsGoValues(t *testing.T) {
	r := &h2Rewriter{shapes: &sync.Map{}}
	r.shapes.Store("1", &h2Request{fields: fieldsOf(chromeFields("/"))})
	got := []hpack.HeaderField{{Name: ":method", Value: "GET"}, {Name: ":scheme", Value: "https"}, {Name: ":authority", Value: "fp.example.test"},
		{Name: ":path", Value: "/"}, {Name: "accept", Value: "*/*"}, {Name: "x-extra", Value: "1"}, {Name: "x-openbase-shape", Value: "1"}}
	fields, req := r.order(got)
	if req == nil {
		t.Fatal("no capture")
	}
	want := []tlsprint.Field{{Name: ":method", Value: "GET"}, {Name: ":authority", Value: "fp.example.test"}, {Name: ":scheme", Value: "https"},
		{Name: ":path", Value: "/"}, {Name: "accept", Value: "*/*"}, {Name: "x-extra", Value: "1"}}
	if !slices.Equal(fields, want) {
		t.Errorf("got %v\nwant %v", fields, want)
	}
}

// The rewriter follows the origin's header table size and frame size.
func TestH2RewriterObservesOrigin(t *testing.T) {
	r := newH2Rewriter(&bytes.Buffer{}, newH2Tap(), &sync.Map{})
	var b bytes.Buffer
	fr := http2.NewFramer(&b, nil)
	_ = fr.WriteSettingsAck()
	_ = fr.WriteSettings(http2.Setting{ID: 1, Val: 0}, http2.Setting{ID: 5, Val: 1 << 20})
	_ = fr.WriteData(1, false, make([]byte, 300))
	for _, c := range b.Bytes() {
		r.observe([]byte{c})
	}
	if r.peerTable.Load() != 0 || r.peerFrame.Load() != 1<<20 {
		t.Errorf("table %d frame %d", r.peerTable.Load(), r.peerFrame.Load())
	}
}

// The handshake copy was checked against one Chromium major; an image that
// pins another must rerun TestFingerprintMatchesChromium and move
// chromiumProfileMajor with it.
func TestChromiumProfileMatchesImage(t *testing.T) {
	re := regexp.MustCompile(`(?m)^ARG CHROMIUM=(\d+)\.`)
	for _, f := range []string{"../../images/browser/Dockerfile", "../../images/browser/Dockerfile.headless-shell"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s pins no Chromium version", f)
		}
		if string(m[1]) != strconv.Itoa(chromiumProfileMajor) {
			t.Errorf("%s pins Chromium %s; the handshake copy was checked against %d", f, m[1], chromiumProfileMajor)
		}
	}
}

// After the origin shrinks its header table, the next HEADERS block starts
// with a dynamic table size update, as HPACK requires.
func TestH2RewriterEmitsTableSizeUpdate(t *testing.T) {
	var out bytes.Buffer
	r := newH2Rewriter(&out, newH2Tap(), &sync.Map{})
	var b bytes.Buffer
	_ = http2.NewFramer(&b, nil).WriteSettings(http2.Setting{ID: 1, Val: 0})
	r.observe(b.Bytes())
	gw := newH2Writer()
	gw.headers(t, 1, chromeFields("/"), http2.PriorityParam{})
	if _, err := r.Write(gw.buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	var block []byte
	sc := tlsprint.Scanner{Preface: true}
	_ = sc.Feed(out.Bytes(), func(f tlsprint.Frame) error {
		if f.Type == tlsprint.FrameHeaders {
			block, _, _ = tlsprint.HeaderBlock(f)
		}
		return nil
	})
	if len(block) == 0 || block[0]&0xe0 != 0x20 {
		t.Fatalf("block does not start with a table size update: % x", block[:min(len(block), 4)])
	}
	dec := hpack.NewDecoder(4096, func(hpack.HeaderField) {})
	if _, err := dec.Write(block); err != nil {
		t.Fatal(err)
	}
}

// Of two captures of one URL, the one whose distinguishing fields match
// the request is taken, whatever their order.
func TestH2TapTakesMatchingCapture(t *testing.T) {
	tap := newH2Tap()
	img := fieldsOf(chromeFields("/a.png"))
	pre := slices.Clone(img)
	for i := range pre {
		switch pre[i].Name {
		case "sec-fetch-dest":
			pre[i].Value = "empty"
		case "priority":
			pre[i].Value = "u=1"
		}
	}
	tap.add(&h2Request{stream: 1, fields: pre})
	tap.add(&h2Request{stream: 3, fields: img})
	r := &http.Request{Method: "GET", Host: "fp.example.test", RequestURI: "/a.png", Header: http.Header{}}
	for _, f := range img {
		if f.Name[0] != ':' {
			r.Header.Add(f.Name, f.Value)
		}
	}
	if c := tap.take(r); c == nil || c.stream != 3 {
		t.Fatalf("took %+v", c)
	}
	if c := tap.take(r); c == nil || c.stream != 1 {
		t.Fatalf("fallback took %+v", c)
	}
}

// At the cap the oldest capture goes, not the ones in flight.
func TestH2TapEvictsOldest(t *testing.T) {
	tap := newH2Tap()
	for i := range maxPendingCaptures + 1 {
		tap.add(&h2Request{stream: uint32(2*i + 1), fields: fieldsOf(chromeFields("/" + strconv.Itoa(i)))}) //nolint:gosec // small test numbers
	}
	if tap.count != maxPendingCaptures {
		t.Fatalf("count %d", tap.count)
	}
	get := func(p string) *h2Request {
		return tap.take(&http.Request{Method: "GET", Host: "fp.example.test", RequestURI: p, Header: http.Header{}})
	}
	if get("/0") != nil {
		t.Error("oldest kept")
	}
	if get("/1") == nil || get("/"+strconv.Itoa(maxPendingCaptures)) == nil {
		t.Error("in-flight capture dropped")
	}
}

// A stream the server refused, or the browser reset, leaves no capture
// for the browser's retry of the same URL to take.
func TestH2TapDropsResetStreams(t *testing.T) {
	br := newH2Writer()
	_ = br.fr.WriteSettings()
	br.headers(t, 1, chromeFields("/"), http2.PriorityParam{})
	br.headers(t, 3, chromeFields("/x"), http2.PriorityParam{})
	_ = br.fr.WriteRSTStream(3, http2.ErrCodeCancel)
	tap := newH2Tap()
	tap.feed(br.buf.Bytes())
	var srv bytes.Buffer
	_ = http2.NewFramer(&srv, nil).WriteRSTStream(1, http2.ErrCodeRefusedStream)
	b := srv.Bytes()
	tap.wrote(b[:5]) // in pieces, as the server may write
	tap.wrote(b[5:])
	if tap.count != 0 {
		t.Fatalf("%d captures left", tap.count)
	}
}
