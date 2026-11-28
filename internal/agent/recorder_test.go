// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func TestStreamBoundsAndDrops(t *testing.T) {
	s := &stream{limit: 10}
	s.add([]byte("12345"))
	s.add([]byte("123456"))
	if s.dropped.Load() != 1 {
		t.Fatalf("dropped %d", s.dropped.Load())
	}
	if got := string(s.take()); got != "12345" {
		t.Fatalf("take %q", got)
	}
	if s.take() != nil {
		t.Fatal("take after drain")
	}
	s.refused.Store(true)
	s.add([]byte("1"))
	if s.dropped.Load() != 2 || s.take() != nil {
		t.Fatal("a refused stream kept collecting")
	}
}

func TestRecorderSourceGuards(t *testing.T) {
	src := recorderSource()
	for _, want := range []string{"window!==window.top", "__openbaseRecording", recorderBinding, "rrwebRecord("} {
		if !strings.Contains(src, want) {
			t.Errorf("recorder source lacks %q", want)
		}
	}
	if len(rrwebRecord) < 10000 {
		t.Fatal("rrweb bundle is not embedded")
	}
}

func TestRecorderConsoleAndNetwork(t *testing.T) {
	r := newRecorder(nil, contract.Observe{})
	if r.streams["recording"] != nil {
		t.Fatal("recording stream without recording")
	}
	r.pages.Store("S1", "PAGE")
	r.event("S1", "Runtime.executionContextCreated", json.RawMessage(`{"context":{"id":7,"name":"","auxData":{"frameId":"PAGE","isDefault":true}}}`))
	r.event("S1", "Runtime.consoleAPICalled", json.RawMessage(`{"type":"debug","executionContextId":9,"args":[{"type":"string","value":"--playwright--"}]}`))
	if r.streams["console"].take() != nil {
		t.Fatal("console call from an isolated world was recorded")
	}
	r.event("S1", "Runtime.consoleAPICalled", json.RawMessage(`{"type":"error","executionContextId":7,"timestamp":1700000000000,"args":[{"type":"string","value":"boom"},{"type":"number","value":42},{"type":"object","description":"Object"}],"stackTrace":{"callFrames":[{"url":"https://x.test/a.js","lineNumber":9,"columnNumber":2}]}}`))
	var c struct {
		PageID, Level, Text string
		Source              struct {
			URL  string
			Line int
		}
	}
	if err := json.Unmarshal(r.streams["console"].take(), &c); err != nil || c.PageID != "PAGE" || c.Level != "error" || c.Text != "boom 42 Object" || c.Source.Line != 10 {
		t.Fatalf("console %+v, %v", c, err)
	}
	r.event("S1", "Network.requestWillBeSent", json.RawMessage(`{"requestId":"R","timestamp":10,"wallTime":1700000000,"type":"Document","request":{"url":"https://x.test/","method":"GET"}}`))
	r.event("S1", "Network.responseReceived", json.RawMessage(`{"requestId":"R","response":{"status":200,"mimeType":"text/html"}}`))
	r.event("S1", "Network.requestWillBeSent", json.RawMessage(`{"requestId":"D","request":{"url":"data:text/plain,x","method":"GET"}}`))
	r.event("S1", "Network.loadingFinished", json.RawMessage(`{"requestId":"R","timestamp":10.25,"encodedDataLength":1234}`))
	r.event("S1", "Network.loadingFinished", json.RawMessage(`{"requestId":"D","timestamp":11}`))
	var n netEntry
	body := r.streams["network"].take()
	if strings.Count(string(body), "\n") != 0 {
		t.Fatalf("data: URL was recorded: %s", body)
	}
	if err := json.Unmarshal(body, &n); err != nil || n.Status != 200 || n.Duration != 250 || n.Bytes != 1234 || n.PageID != "PAGE" || n.ResourceType != "Document" {
		t.Fatalf("network %+v, %v", n, err)
	}
}
