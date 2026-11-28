// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/tlsprint"
)

// recordingOrigin is an HTTP/2 origin that keeps, per connection, the
// decrypted bytes the proxy sent it.
type recordingOrigin struct {
	net.Listener
	cfg   *tls.Config
	mu    sync.Mutex
	conns []*bytes.Buffer
}

type recordedConn struct {
	*tls.Conn
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (c *recordedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.buf.Write(p[:n])
	c.mu.Unlock()
	return n, err
}

func (o *recordingOrigin) Accept() (net.Conn, error) {
	c, err := o.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := tls.Server(c, o.cfg)
	_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
	_ = tc.Handshake()
	_ = tc.SetDeadline(time.Time{})
	o.mu.Lock()
	defer o.mu.Unlock()
	b := &bytes.Buffer{}
	o.conns = append(o.conns, b)
	return &recordedConn{Conn: tc, mu: &o.mu, buf: b}, nil
}

func (o *recordingOrigin) recorded() [][]byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([][]byte, len(o.conns))
	for i, b := range o.conns {
		out[i] = bytes.Clone(b.Bytes())
	}
	return out
}

// A browser's HTTP/2 connection through the interceptor reaches the origin
// with the browser's SETTINGS, connection window, header order and
// priority (the capture hint set and stripped on the way), and Go's client
// on that connection accepts what those SETTINGS announce: here a 64 KiB
// header table the origin then uses.
func TestDietShapesOriginConnection(t *testing.T) {
	certSrv := httptest.NewUnstartedServer(nil)
	certSrv.StartTLS()
	cert, leaf := certSrv.TLS.Certificates[0], certSrv.Certificate()
	certSrv.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := &recordingOrigin{Listener: ln, cfg: &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}}
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	hs := &http.Server{Protocols: &protos, ReadHeaderTimeout: 10 * time.Second, HTTP2: &http.HTTP2Config{MaxEncoderHeaderTableSize: 65536},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for i := range 40 {
				w.Header().Set("X-Big-"+strconv.Itoa(i), rand.Text()+rand.Text()+rand.Text())
			}
			_, _ = io.WriteString(w, "ok")
		})}
	go func() { _ = hs.Serve(origin) }()
	t.Cleanup(func() { _ = hs.Close() })

	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(leaf))
	host := ln.Addr().String()
	raw, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() //nolint:errcheck // test
	_ = raw.SetDeadline(time.Now().Add(30 * time.Second))
	_, _ = io.WriteString(raw, "CONNECT "+host+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(raw), &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	tc := tls.Client(raw, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
	if err := tc.Handshake(); err != nil || tc.ConnectionState().NegotiatedProtocol != "h2" {
		t.Fatalf("handshake: %v %q", err, tc.ConnectionState().NegotiatedProtocol)
	}
	settings := []http2.Setting{{ID: 1, Val: 65536}, {ID: 2, Val: 0}, {ID: 4, Val: 6291456}, {ID: 6, Val: 262144}}
	fields := func(path string) []hpack.HeaderField {
		return []hpack.HeaderField{{Name: ":method", Value: "GET"}, {Name: ":authority", Value: host}, {Name: ":scheme", Value: "https"},
			{Name: ":path", Value: path}, {Name: "zz-first", Value: "1"}, {Name: "user-agent", Value: "test-browser"},
			{Name: "accept", Value: "*/*"}, {Name: "sec-fetch-site", Value: "cross-site"}, {Name: "sec-fetch-mode", Value: "cors"},
			{Name: "sec-fetch-dest", Value: "empty"}, {Name: "aa-second", Value: "2"}, {Name: "priority", Value: "u=1, i"}}
	}
	_, _ = io.WriteString(tc, http2.ClientPreface)
	fr := http2.NewFramer(tc, tc)
	fr.ReadMetaHeaders = hpack.NewDecoder(65536, nil)
	_ = fr.WriteSettings(settings...)
	_ = fr.WriteWindowUpdate(0, 15663105)
	var hb bytes.Buffer
	enc := hpack.NewEncoder(&hb)
	send := func(stream uint32, path string, prio http2.PriorityParam) {
		hb.Reset()
		for _, f := range fields(path) {
			_ = enc.WriteField(f)
		}
		if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: hb.Bytes(), EndStream: true, EndHeaders: true, Priority: prio}); err != nil {
			t.Fatal(err)
		}
	}
	// wait reads until the stream ends and returns its status.
	wait := func(stream uint32) string {
		status := ""
		for {
			f, err := fr.ReadFrame()
			if err != nil {
				t.Fatalf("stream %d: %v", stream, err)
			}
			switch f := f.(type) {
			case *http2.SettingsFrame:
				if !f.IsAck() {
					_ = fr.WriteSettingsAck()
				}
			case *http2.MetaHeadersFrame:
				if f.StreamID == stream {
					status = f.PseudoValue("status")
					if f.StreamEnded() {
						return status
					}
				}
			case *http2.DataFrame:
				if f.StreamID == stream && f.StreamEnded() {
					return status
				}
			case *http2.RSTStreamFrame:
				t.Fatalf("stream %d reset: %v", f.StreamID, f.ErrCode)
			case *http2.GoAwayFrame:
				t.Fatalf("goaway: %v", f.ErrCode)
			}
		}
	}
	send(1, "/one", http2.PriorityParam{Exclusive: true, Weight: 255})
	if s := wait(1); s != "200" {
		t.Fatalf("first: %q", s)
	}
	send(3, "/two", http2.PriorityParam{StreamDep: 1, Exclusive: true, Weight: 219})
	if s := wait(3); s != "200" {
		t.Fatalf("second: %q", s)
	}

	var reqs []*h2Request
	for _, b := range origin.recorded() {
		s, w, r, _ := requests(t, b)
		if want := []tlsprint.Setting{{ID: 1, Val: 65536}, {ID: 2, Val: 0}, {ID: 4, Val: 6291456}, {ID: 6, Val: 262144}}; !slicesEqual(s, want) || w != 15663105 {
			t.Errorf("origin saw settings %v window %d", s, w)
		}
		reqs = append(reqs, r...)
	}
	if len(reqs) != 2 {
		t.Fatalf("origin saw %d requests", len(reqs))
	}
	for i, path := range []string{"/one", "/two"} {
		if got, want := reqs[i].fields, fieldsOf(fields(path)); !slicesEqual(got, want) {
			t.Errorf("request %d fields:\n%v\nwant\n%v", i, got, want)
		}
	}
	if p := reqs[0].prio; p == nil || *p != (tlsprint.Priority{Exclusive: true, Weight: 255}) {
		t.Errorf("first priority %+v", p)
	}
	if p := reqs[1].prio; p == nil || *p != (tlsprint.Priority{Exclusive: true, Stream: reqs[0].stream, Weight: 219}) {
		t.Errorf("second priority %+v (first on stream %d)", p, reqs[0].stream)
	}
}

func slicesEqual[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A browser on HTTP/1.1 never gets an HTTP/2 origin connection without its
// frames to copy: when a later connection to the origin negotiates h2, the
// dial is refused instead of letting Go's own HTTP/2 client speak under the
// browser's TLS hello.
func TestDietRefusesUnshapedH2Redial(t *testing.T) {
	certSrv := httptest.NewUnstartedServer(nil)
	certSrv.StartTLS()
	cert, leaf := certSrv.TLS.Certificates[0], certSrv.Certificate()
	certSrv.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var dials sync.Mutex
	n := 0
	base := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	origin := &recordingOrigin{Listener: ln, cfg: &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		dials.Lock()
		defer dials.Unlock()
		n++
		c := base.Clone()
		c.NextProtos = []string{"http/1.1"}
		if n > 1 {
			c.NextProtos = []string{"h2"}
		}
		return c, nil
	}}}
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	hs := &http.Server{Protocols: &protos, ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close") // the next request needs a new origin connection
		_, _ = io.WriteString(w, "ok")
	})}
	go func() { _ = hs.Serve(origin) }()
	t.Cleanup(func() { _ = hs.Close() })

	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(leaf))
	c := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{RootCAs: pool, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}}}
	for i := range 2 {
		req, _ := http.NewRequest(http.MethodGet, "https://"+ln.Addr().String()+"/"+strconv.Itoa(i), nil)
		req.Header.Set("Sec-Fetch-Dest", "empty")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.ProtoMajor != 1 {
			t.Fatalf("browser side spoke HTTP/%d", resp.ProtoMajor)
		}
		if i == 0 && resp.StatusCode != 200 {
			t.Fatalf("first request: %d", resp.StatusCode)
		}
	}
	// The proxy answers the refused re-dial before the origin's Accept
	// may have returned, so wait for the second connection to be recorded.
	rec := origin.recorded()
	for deadline := time.Now().Add(5 * time.Second); len(rec) < 2 && time.Now().Before(deadline); rec = origin.recorded() {
		time.Sleep(10 * time.Millisecond)
	}
	if len(rec) < 2 {
		t.Fatalf("the origin was dialed %d times; the test needs a second connection", len(rec))
	}
	for i, b := range rec {
		if bytes.HasPrefix(b, []byte(http2.ClientPreface)) {
			t.Errorf("origin connection %d got Go's own HTTP/2 client", i)
		}
	}
}
