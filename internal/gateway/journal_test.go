// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

type collect chan contract.CDPLogEntry

func (s collect) AppendCDP(e contract.CDPLogEntry) { s <- e }

// budgetReleased waits for the queue to give back every captured byte. The
// drain goroutine hands an entry to the sink before it releases the entry's
// bytes, so a test that has just received the last entry can be ahead of it.
func budgetReleased(t *testing.T, q *logQueue) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for q.bytes.Load() != 0 {
		if time.Now().After(deadline) {
			t.Errorf("capture budget leaked %d bytes", q.bytes.Load())
			return
		}
		time.Sleep(time.Millisecond)
	}
}
func frame(j *journal, client bool, msg string) {
	tap := j.tap(client)()
	_, _ = tap.Write([]byte(msg))
	tap.Finish()
}

func TestCommandJournal(t *testing.T) {
	sink := make(collect, 8)
	q := &logQueue{sink: sink}
	secret := rand.Text()
	j := newJournal("openbase-session", "/cdp", q, []string{secret}, nil)
	frame(j, true, `{"id":1,"method":"Browser.getVersion","params":{}}`)
	frame(j, true, `{"id":1,"sessionId":"a","method":"Page.navigate","params":{"url":"about:blank"}}`)
	frame(j, true, `{"id":1,"sessionId":"b","method":"Runtime.enable"}`)
	frame(j, false, `{"id":1,"sessionId":"a","result":{"frameId":"frame","loaderId":"loader"}}`)
	frame(j, false, `{"id":1,"result":{"product":"Chromium"}}`)
	frame(j, false, `{"method":"Page.loadEventFired","sessionId":"a","params":{}}`)
	frame(j, true, fmt.Sprintf(`{"id":4,"method":"Page.navigate","params":{"url":"%s"}}`, secret))
	frame(j, false, `{"id":4,"result":{}}`)
	j.flush()
	entries := map[string]contract.CDPLogEntry{}
	for range 3 {
		select {
		case e := <-sink:
			entries[e.Method] = e
		case <-time.After(time.Second):
			t.Fatal("missing log entry")
		}
	}
	page, root, pending := entries["Page.navigate"], entries["Browser.getVersion"], entries["Runtime.enable"]
	if page.SessionID != "openbase-session" || page.PageID != 1 || page.FrameID != "frame" || page.LoaderID != "loader" || string(page.RequestParams) != `{"url":"about:blank"}` || page.ResponseAt.IsZero() || root.PageID != 0 || string(root.ResponseResult) != `{"product":"Chromium"}` || pending.PageID != 2 || !pending.ResponseAt.IsZero() || pending.ResponseRaw != nil {
		t.Fatal("incorrect response correlation or incomplete-command flush")
	}
	for _, e := range entries {
		if strings.Contains(string(e.RequestRaw), secret) {
			t.Fatal("credential present in CDP log")
		}
	}
}

func TestCookieValuesAreNotLogged(t *testing.T) {
	sink := make(collect, 8)
	q := &logQueue{sink: sink}
	j := newJournal("openbase-session", "/cdp", q, nil, nil)
	value := "cookie-value-" + rand.Text()
	frame(j, true, `{"id":1,"method":"Storage.setCookies","params":{"cookies":[{"name":"sid","value":"`+value+`","domain":".example.com"}]}}`)
	frame(j, false, `{"id":1,"result":{}}`)
	frame(j, true, `{"id":2,"sessionId":"a","method":"Network.getCookies","params":{"urls":["https://example.com"]}}`)
	frame(j, false, `{"id":2,"sessionId":"a","result":{"cookies":[{"name":"sid","value":"`+value+`"}]}}`)
	frame(j, true, `{"id":3,"method":"Browser.getVersion","params":{}}`)
	frame(j, false, `{"id":3,"result":{"product":"Chromium"}}`)
	j.flush()
	got := map[string]contract.CDPLogEntry{}
	for range 3 {
		select {
		case e := <-sink:
			got[e.Method] = e
		case <-time.After(time.Second):
			t.Fatal("missing log entry")
		}
	}
	for _, e := range got {
		for _, b := range [][]byte{e.RequestRaw, e.RequestParams, e.ResponseRaw, e.ResponseResult} {
			if strings.Contains(string(b), value) {
				t.Fatalf("%s: cookie value in the CDP log", e.Method)
			}
		}
	}
	set, read := got["Storage.setCookies"], got["Network.getCookies"]
	if !strings.Contains(string(set.RequestRaw), `"method":"Storage.setCookies"`) || !strings.Contains(string(set.RequestRaw), "redacted") || set.ResponseAt.IsZero() {
		t.Fatalf("setCookies entry lost its method or response: %s", set.RequestRaw)
	}
	if read.PageID != 1 || !strings.Contains(string(read.ResponseRaw), "redacted") || string(read.ResponseResult) != string(redactedCookies) {
		t.Fatalf("getCookies response not redacted: %s", read.ResponseRaw)
	}
	if string(got["Browser.getVersion"].ResponseResult) != `{"product":"Chromium"}` {
		t.Fatal("other methods must be logged unchanged")
	}
	// The queue releases each entry after the sink takes it.
	deadline := time.Now().Add(time.Second)
	for q.bytes.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := q.bytes.Load(); n != 0 {
		t.Fatalf("capture budget off by %d bytes", n)
	}
}

func TestLogQueueNeverWaitsForSink(t *testing.T) {
	sink := make(collect)
	q := &logQueue{sink: sink}
	e := contract.CDPLogEntry{Method: "Browser.getVersion"}
	done := make(chan struct{})
	go func() {
		for range 400 {
			q.push(e)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked on log sink")
	}
	if q.dropped.Load() == 0 {
		t.Fatal("queue did not count drops")
	}
	for range 400 - int(q.dropped.Load()) {
		<-sink
	}
}
