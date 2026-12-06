// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestPostDataDecodedLen(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{`""`, 0},
		{`null`, 0},
		{`"hello"`, 5},
		{`"a\nb\"c\\d"`, len("a\nb\"c\\d")},
		{`"\u00e9"`, len("é")},
		{`"\uD83D\uDE00"`, len("😀")},
		{`"x\uD83Dy"`, len("x\uFFFDy")},
	}
	for _, tc := range cases {
		var got postDataLen
		if err := json.Unmarshal([]byte(tc.raw), &got); err != nil {
			t.Fatalf("unmarshal %s: %v", tc.raw, err)
		}
		if int(got) != tc.want {
			t.Errorf("postDataLen(%s) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestNetworkRingBufferAndPostBytes(t *testing.T) {
	b := &Browser{pending: map[pendingKey]*Request{}}
	tab := &Tab{ID: "t1", TargetID: "T1", session: "s1", inflight: map[string]bool{}}

	total := maxRequests + 25
	for i := range total {
		id := fmt.Sprintf("r-%d", i)
		reqEv, _ := json.Marshal(map[string]any{
			"requestId": id,
			"type":      "Fetch",
			"timestamp": float64(i),
			"request": map[string]any{
				"url":      fmt.Sprintf("https://api.test/item/%d", i),
				"method":   "POST",
				"headers":  map[string]any{"Content-Type": "application/json", "X-Num": 42},
				"postData": fmt.Sprintf(`{"n":%d,"emoji":"😀"}`, i),
			},
		})
		b.network(tab, "Network.requestWillBeSent", reqEv)
		b.network(tab, "Network.dataReceived", json.RawMessage(`{"requestId":"`+id+`","dataLength":999}`))
		b.network(tab, "Network.loadingFinished", json.RawMessage(`{"requestId":"`+id+`","timestamp":`+fmt.Sprintf("%d", i+1)+`,"encodedDataLength":12}`))
	}

	got, _ := b.Requests(NetworkFilter{})
	if len(got) != maxRequests {
		t.Fatalf("len(Requests) = %d, want %d", len(got), maxRequests)
	}
	if len(b.requests) != maxRequests {
		t.Fatalf("backing len = %d, want %d", len(b.requests), maxRequests)
	}
	// Oldest 25 were evicted; remaining must be strictly ordered oldest-first.
	firstWant := fmt.Sprintf("https://api.test/item/%d", total-maxRequests)
	lastWant := fmt.Sprintf("https://api.test/item/%d", total-1)
	if got[0].URL != firstWant || got[len(got)-1].URL != lastWant {
		t.Fatalf("range = [%s .. %s], want [%s .. %s]", got[0].URL, got[len(got)-1].URL, firstWant, lastWant)
	}
	if got[0].PostData != "" {
		t.Fatalf("expected raw PostData not retained in RAM, got %q", got[0].PostData)
	}
	wantBody := fmt.Sprintf(`{"n":%d,"emoji":"😀"}`, total-maxRequests)
	if got[0].PostBytes != len(wantBody) {
		t.Fatalf("PostBytes = %d, want %d", got[0].PostBytes, len(wantBody))
	}
	if got[0].ReqHeaders["Content-Type"] != "application/json" {
		t.Fatalf("ReqHeaders = %+v", got[0].ReqHeaders)
	}
	// HAR must still report exact bodySize and "[N bytes, not stored]" placeholder.
	har := HAR(got[:1], "156", HARStandard)
	raw, _ := json.Marshal(har)
	var doc struct {
		Log struct {
			Entries []struct {
				Request struct {
					BodySize int `json:"bodySize"`
					PostData struct {
						Text string `json:"text"`
					} `json:"postData"`
				} `json:"request"`
			} `json:"entries"`
		} `json:"log"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	e := doc.Log.Entries[0].Request
	wantText := fmt.Sprintf("[%d bytes, not stored]", len(wantBody))
	if e.BodySize != len(wantBody) || e.PostData.Text != wantText {
		t.Fatalf("HAR request = %+v, want bodySize=%d text=%q", e, len(wantBody), wantText)
	}
}

func TestLogsRingBuffer(t *testing.T) {
	b := &Browser{}
	total := maxLogs + 40
	for i := range total {
		b.addLog(LogEntry{Tab: "t1", Level: "log", Text: fmt.Sprintf("msg-%d", i)})
	}
	got, seq := b.Logs(0, nil, 0)
	if seq != int64(total) {
		t.Fatalf("seq = %d, want %d", seq, total)
	}
	if len(got) != maxLogs {
		t.Fatalf("len(Logs) = %d, want %d", len(got), maxLogs)
	}
	for i, e := range got {
		want := fmt.Sprintf("msg-%d", i+40)
		if e.Text != want {
			t.Fatalf("Logs[%d].Text = %q, want %q", i, e.Text, want)
		}
	}
	tail, _ := b.Logs(int64(total-3), nil, 0)
	if len(tail) != 3 || tail[0].Text != fmt.Sprintf("msg-%d", total-3) {
		t.Fatalf("tail = %+v", tail)
	}
}

func TestEnablePipelinedFIFO(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	defer func() { _ = c2.Close() }()

	tr := newStreamTransport(c1)
	c := &conn{ws: tr, pending: map[int64]chan reply{}, done: make(chan struct{})}
	go c.read()
	defer c.close()

	b := &Browser{c: c, pending: map[pendingKey]*Request{}}
	tab := &Tab{ID: "t1", session: "S1", unenabled: true}

	// Server side: read ALL 6 pipelined commands BEFORE sending a single reply.
	// If enable() were sequential, this would deadlock until timeout.
	peer := newStreamTransport(c2)
	var gotMethods []string
	var gotIDs []int64
	serverErr := make(chan error, 1)
	go func() {
		for range 6 {
			data, err := peer.Read()
			if err != nil {
				serverErr <- err
				return
			}
			var req struct {
				ID        int64  `json:"id"`
				SessionID string `json:"sessionId"`
				Method    string `json:"method"`
			}
			if err := json.Unmarshal(data, &req); err != nil {
				serverErr <- err
				return
			}
			if req.SessionID != "S1" {
				serverErr <- fmt.Errorf("sessionId = %q, want S1", req.SessionID)
				return
			}
			gotMethods = append(gotMethods, req.Method)
			gotIDs = append(gotIDs, req.ID)
		}
		for _, id := range gotIDs {
			rep := fmt.Sprintf(`{"id":%d,"result":{}}`, id)
			if err := peer.Write(context.Background(), []byte(rep)); err != nil {
				serverErr <- err
				return
			}
		}
		serverErr <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := b.enable(ctx, tab, 2*time.Second); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := <-serverErr; err != nil {
		t.Fatalf("server: %v", err)
	}
	wantMethods := []string{
		"Page.enable",
		"Page.setLifecycleEventsEnabled",
		"Runtime.enable",
		"Network.enable",
		"Log.enable",
		"Inspector.enable",
	}
	if !reflect.DeepEqual(gotMethods, wantMethods) {
		t.Fatalf("methods = %v, want %v", gotMethods, wantMethods)
	}
	if tab.unenabled {
		t.Fatal("tab.unenabled should be false")
	}
}

func TestWaitLoadWakesOnLoadEvent(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	defer func() { _ = c2.Close() }()

	b := &Browser{pending: map[pendingKey]*Request{}}
	tab := &Tab{ID: "t1", TargetID: "T1", session: "S1", inflight: map[string]bool{}, dead: make(chan struct{})}
	b.tabs = []*Tab{tab}
	b.active = tab

	c := &conn{ws: newStreamTransport(c1), pending: map[int64]chan reply{}, done: make(chan struct{}), events: b.handle}
	b.c = c
	go c.read()
	defer c.close()

	peer := newStreamTransport(c2)
	var mu sync.Mutex
	calls := 0
	go func() {
		for {
			data, err := peer.Read()
			if err != nil {
				return
			}
			var req struct {
				ID int64 `json:"id"`
			}
			_ = json.Unmarshal(data, &req)
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			state := "loading"
			if n >= 2 {
				state = "complete"
			}
			rep := fmt.Sprintf(`{"id":%d,"result":{"result":{"type":"string","value":%q}}}`, req.ID, state)
			_ = peer.Write(context.Background(), []byte(rep))
			if n == 1 {
				// Emit Page.loadEventFired shortly after the first check so waitLoad
				// wakes up immediately instead of waiting for backoff.
				time.Sleep(5 * time.Millisecond)
				_ = peer.Write(context.Background(), []byte(`{"sessionId":"S1","method":"Page.loadEventFired","params":{"timestamp":1.0}}`))
			}
		}
	}()

	start := time.Now()
	note, err := b.waitLoad(context.Background(), tab, 2*time.Second)
	elapsed := time.Since(start)
	if err != nil || note != "" {
		t.Fatalf("waitLoad = (%q, %v), want empty", note, err)
	}
	if elapsed > 150*time.Millisecond {
		t.Fatalf("waitLoad took %v; expected fast wakeup on Page.loadEventFired", elapsed)
	}
}
