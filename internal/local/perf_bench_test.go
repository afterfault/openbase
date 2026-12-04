// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

// startFakePipeMux spins up an in-process cdpMux backed by an in-memory fake
// browser responder (no subprocess needed, works on every OS).
func startFakePipeMux(tb testing.TB, replyBody string) (*cdpMux, func()) {
	tb.Helper()
	// Browser reads from muxToBrowserR, writes to browserToMuxW.
	muxToBrowserR, muxToBrowserW := io.Pipe()
	browserToMuxR, browserToMuxW := io.Pipe()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = browserToMuxW.Close() }()
		br := bufio.NewReaderSize(muxToBrowserR, 64<<10)
		for {
			msg, err := readNul(br)
			if err != nil {
				return
			}
			var call struct {
				ID        int64  `json:"id"`
				SessionID string `json:"sessionId"`
				Method    string `json:"method"`
			}
			if json.Unmarshal(msg, &call) != nil {
				continue
			}
			var out string
			switch call.Method {
			case "Target.attachToBrowserTarget":
				out = fmt.Sprintf(`{"id":%d,"result":{"sessionId":"root-1"}}`, call.ID)
			case "Target.attachToTarget":
				out = fmt.Sprintf(`{"id":%d,"sessionId":%q,"result":{"sessionId":"page-1"}}`, call.ID, call.SessionID)
			default:
				if call.SessionID != "" {
					out = fmt.Sprintf(`{"id":%d,"sessionId":%q,"result":%s}`, call.ID, call.SessionID, replyBody)
				} else {
					out = fmt.Sprintf(`{"id":%d,"result":%s}`, call.ID, replyBody)
				}
			}
			if _, err := browserToMuxW.Write(append([]byte(out), 0)); err != nil {
				return
			}
		}
	}()

	mux := newCDPMux(muxToBrowserW, browserToMuxR)
	cleanup := func() {
		_ = muxToBrowserW.Close()
		_ = muxToBrowserR.Close()
		_ = browserToMuxR.Close()
		<-done
		<-mux.done
	}
	return mux, cleanup
}

func benchCDPMuxRoundTrip(b *testing.B, replyBody string) {
	mux, cleanup := startFakePipeMux(b, replyBody)
	defer cleanup()

	ctx := context.Background()
	client, err := mux.attach(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	c1, c2 := net.Pipe()
	served := make(chan struct{})
	go func() {
		defer close(served)
		client.serve(bufio.NewReaderSize(c2, 64<<10), c2, func() { _ = c2.Close() })
	}()
	defer func() {
		_ = c1.Close()
		<-served
	}()

	cr := bufio.NewReaderSize(c1, 64<<10)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 1; i <= b.N; i++ {
		req := fmt.Sprintf(`{"id":%d,"method":"Page.captureScreenshot","params":{}}`, i)
		if _, err := c1.Write(append([]byte(req), 0)); err != nil {
			b.Fatal(err)
		}
		if _, err := readNul(cr); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
}

func BenchmarkCDPMuxSmallReply(b *testing.B) {
	benchCDPMuxRoundTrip(b, `{"ok":true}`)
}

func BenchmarkCDPMuxLargeReply1MB(b *testing.B) {
	payload := `{"data":"` + strings.Repeat("A", 1<<20) + `"}`
	benchCDPMuxRoundTrip(b, payload)
}

func BenchmarkCDPMuxEventPassThrough(b *testing.B) {
	mux, cleanup := startFakePipeMux(b, `{}`)
	defer cleanup()

	ctx := context.Background()
	client, err := mux.attach(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	mux.mu.Lock()
	mux.sessions["page-1"] = client
	mux.mu.Unlock()

	raw := []byte(`{"sessionId":"page-1","method":"Network.dataReceived","params":{"requestId":"r1","timestamp":123.45,"dataLength":4096,"encodedDataLength":1024}}`)
	// Drain client.out in a goroutine so it never hits clientQueue.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-client.out:
			case <-client.gone:
				return
			}
		}
	}()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		mux.dispatch(raw)
	}
	b.StopTimer()
	client.close()
	<-done
}

// TestDaemonShortLivedConnsDoNotLeakGoroutines ensures repeated short-lived
// CLI calls (openbase b) do not leave goroutines parked until daemon exit.
func TestDaemonShortLivedConnsDoNotLeakGoroutines(t *testing.T) {
	dir := t.TempDir()
	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = RunDaemon(ctx, DaemonOptions{
			Dir:   dir,
			Grace: time.Second,
			Idle:  time.Minute,
			Ready: func() { close(ready) },
			Run: func(_ context.Context, _ *RunRequest) *RunReply {
				return &RunReply{Output: "ok"}
			},
		})
	}()
	<-ready
	defer func() {
		cancel()
		<-done
	}()

	// Warm up one call so daemon/runtime goroutines stabilize.
	c0, err := Dial(ctx, ClientOptions{Dir: dir, NoSpawn: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c0.Run(ctx, &RunRequest{Session: "s", Args: []string{"url"}}); err != nil {
		t.Fatal(err)
	}
	c0.Close()
	time.Sleep(50 * time.Millisecond)
	runtime.GC()
	before := runtime.NumGoroutine()

	const calls = 60
	for range calls {
		c, err := Dial(ctx, ClientOptions{Dir: dir, NoSpawn: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Run(ctx, &RunRequest{Session: "s", Args: []string{"url"}}); err != nil {
			c.Close()
			t.Fatal(err)
		}
		c.Close()
	}

	// Give serve() goroutines a moment to unwind.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= before+10 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	after := runtime.NumGoroutine()
	t.Fatalf("goroutines leaked across %d short-lived daemon calls: before=%d after=%d (+%d)", calls, before, after, after-before)
}

func TestScanCDPEnvelopeAndFraming(t *testing.T) {
	// Valid messages where scanCDPEnvelope must agree exactly with json.Unmarshal.
	valid := []string{
		`{"id":42,"sessionId":"S1","result":{"html":"<div a=\"}\" b=\"\\\">ok</div>","arr":[1,2,{"k":"[}]"}]}}`,
		`{"sessionId":"page-1","method":"Network.dataReceived","params":{"requestId":"r1","data":"hello \"world\""}}`,
		`{"id":7,"error":{"code":-32000,"message":"boom"}}`,
		`{"id":99,"result":{}}`,
		`{}`,
	}
	for _, raw := range valid {
		var got, want cdpIn
		if !scanCDPEnvelope([]byte(raw), &got) {
			t.Fatalf("scanCDPEnvelope rejected valid %s", raw)
		}
		if err := json.Unmarshal([]byte(raw), &want); err != nil {
			t.Fatal(err)
		}
		if got.ID != want.ID || got.SessionID != want.SessionID || got.Method != want.Method ||
			string(got.Params) != string(want.Params) || string(got.Result) != string(want.Result) || string(got.Error) != string(want.Error) {
			t.Fatalf("mismatch for %s:\n got=%+v\nwant=%+v", raw, got, want)
		}
	}

	// Malformed or fallback-requiring inputs must return false.
	reject := []string{
		`{"id":1,}`,
		`{"id":}`,
		`{"id":"str-id","result":{}}`,
		`{"id":1,"result":{"s":"unterminated`,
		`{"id":1,"method":"Foo\u002eBar"}`,
		`not json`,
	}
	for _, raw := range reject {
		var got cdpIn
		if scanCDPEnvelope([]byte(raw), &got) {
			t.Errorf("scanCDPEnvelope unexpectedly accepted %s", raw)
		}
	}

	// Framing must produce valid NUL-terminated JSON even with quotes/control chars.
	out := frameCDPOut(cdpOut{ID: 5, SessionID: "s\"1\x01", Method: "Page.navigate", Params: json.RawMessage(`{"url":"https://a.test"}`)})
	if len(out) == 0 || out[len(out)-1] != 0 {
		t.Fatalf("frameCDPOut missing NUL: %q", out)
	}
	var roundOut cdpOut
	if err := json.Unmarshal(out[:len(out)-1], &roundOut); err != nil {
		t.Fatalf("frameCDPOut invalid JSON %q: %v", out[:len(out)-1], err)
	}
	if roundOut.ID != 5 || roundOut.SessionID != "s\"1\x01" || roundOut.Method != "Page.navigate" || string(roundOut.Params) != `{"url":"https://a.test"}` {
		t.Fatalf("frameCDPOut roundtrip = %+v", roundOut)
	}

	tc := frameToClient(toClient{ID: json.RawMessage(`"req-1"`), SessionID: "s\n2", Result: json.RawMessage(`{"ok":true}`)})
	if len(tc) == 0 || tc[len(tc)-1] != 0 {
		t.Fatalf("frameToClient missing NUL: %q", tc)
	}
	var roundClient toClient
	if err := json.Unmarshal(tc[:len(tc)-1], &roundClient); err != nil {
		t.Fatalf("frameToClient invalid JSON %q: %v", tc[:len(tc)-1], err)
	}
	if string(roundClient.ID) != `"req-1"` || roundClient.SessionID != "s\n2" || string(roundClient.Result) != `{"ok":true}` {
		t.Fatalf("frameToClient roundtrip = %+v", roundClient)
	}
}
