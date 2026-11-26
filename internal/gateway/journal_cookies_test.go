// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// The security review's probe, as a regression test: commands outside the
// cookie methods that carry a cookie value, after a client wrote it with
// Storage.setCookies, never put the value in the CDP log.
func TestCookieValuesStayOutOfOtherCommands(t *testing.T) {
	const v = "SECRETCOOKIEVALUE123"
	frames := [][2]string{
		{`{"id":6,"method":"Storage.setCookies","params":{"cookies":[{"name":"sid","value":"SECRETCOOKIEVALUE123"}]}}`, `{"id":6,"error":{"code":-32602,"message":"Invalid cookie fields","data":"SECRETCOOKIEVALUE123"}}`},
		{`{"id":1,"method":"Runtime.evaluate","params":{"expression":"document.cookie","returnByValue":true}}`, `{"id":1,"result":{"result":{"type":"string","value":"sid=SECRETCOOKIEVALUE123"}}}`},
		{`{"id":2,"method":"Target.sendMessageToTarget","params":{"sessionId":"x","message":"{\"id\":9,\"method\":\"Network.setCookies\",\"params\":{\"cookies\":[{\"name\":\"sid\",\"value\":\"OTHERCOOKIEVALUE456\"}]}}"}}`, `{"id":2,"result":{}}`},
		{`{"id":3,"method":"Network.setExtraHTTPHeaders","params":{"headers":{"Cookie":"sid=HEADERCOOKIE789","X-Trace":"keep-me"}}}`, `{"id":3,"result":{}}`},
		{`{"id":4,"method":"Fetch.fulfillRequest","params":{"requestId":"r","responseCode":200,"responseHeaders":[{"name":"Set-Cookie","value":"sid=HEADERCOOKIE789"},{"name":"Content-Type","value":"text/html"}]}}`, `{"id":4,"result":{}}`},
		{`{"id":5,"method":"Runtime.callFunctionOn","params":{"functionDeclaration":"() => document.cookie","returnByValue":true}}`, `{"id":5,"result":{"result":{"type":"string","value":"sid=SECRETCOOKIEVALUE123"}}}`},
		{`{"id":7,"method":"Fetch.continueRequest","params":{"requestId":"q","headers":[{"name":"cookie","value":"sid=HEADERCOOKIE789"}]}}`, `{"id":7,"result":{}}`},
		{`{"id":8,"method":"Runtime.evaluate","params":{"expression":"document.cookie = 'sid=SECRETCOOKIEVALUE123'"}}`, `{"id":8,"result":{"result":{"type":"undefined"}}}`},
	}
	sink := make(collect, 32)
	q := &logQueue{sink: sink}
	shared := &cookieValues{}
	first := newJournal("s", "/cdp", q, nil, shared)
	frame(first, true, frames[0][0])
	frame(first, false, frames[0][1])
	first.flush()
	// Later commands on another connection of the same session.
	j := newJournal("s", "/cdp", q, nil, shared)
	for _, f := range frames[1:] {
		frame(j, true, f[0])
		frame(j, false, f[1])
	}
	j.flush()
	got := map[int]contract.CDPLogEntry{}
	for i := range frames {
		select {
		case e := <-sink:
			got[i] = e
		case <-time.After(2 * time.Second):
			t.Fatal("missing entry")
		}
	}
	for _, e := range got {
		for _, b := range [][]byte{e.RequestRaw, e.RequestParams, e.ResponseRaw, e.ResponseResult} {
			for _, secret := range []string{v, "OTHERCOOKIEVALUE456", "HEADERCOOKIE789"} {
				if strings.Contains(string(b), secret) {
					t.Errorf("%s logged a cookie value: %s", e.Method, b)
				}
			}
		}
		if e.Method == "Network.setExtraHTTPHeaders" && !strings.Contains(string(e.RequestParams), "keep-me") {
			t.Errorf("other headers were dropped: %s", e.RequestParams)
		}
		if e.Method == "Fetch.fulfillRequest" && !strings.Contains(string(e.RequestRaw), "text/html") {
			t.Errorf("other response headers were dropped: %s", e.RequestRaw)
		}
	}
	if q.bytes.Load() != 0 {
		t.Errorf("capture budget leaked %d bytes", q.bytes.Load())
	}
}
