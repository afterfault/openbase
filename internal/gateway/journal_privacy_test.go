// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// TestJournalKeepsPageContentOut checks that the CDP log never holds
// credentials in headers, request or response bodies, screenshots, page
// snapshots, or text a client typed, while it keeps the method and the
// other parameters.
func TestJournalKeepsPageContentOut(t *testing.T) {
	const secret = "PRIVATEVALUE42"
	frames := [][2]string{
		{`{"id":1,"method":"Network.setExtraHTTPHeaders","params":{"headers":{"Authorization":"Bearer PRIVATEVALUE42","Proxy-Authorization":"Basic PRIVATEVALUE42","X-Trace":"keep-me"}}}`, `{"id":1,"result":{}}`},
		{`{"id":2,"method":"Fetch.continueRequest","params":{"requestId":"q","headers":[{"name":"authorization","value":"PRIVATEVALUE42"}],"postData":"UFJJVkFURVZBTFVFNDI=PRIVATEVALUE42"}}`, `{"id":2,"result":{}}`},
		{`{"id":3,"method":"Network.getResponseBody","params":{"requestId":"r1"}}`, `{"id":3,"result":{"body":"<p>Jane Doe, 1 Main St PRIVATEVALUE42</p>","base64Encoded":false}}`},
		{`{"id":4,"method":"Network.getRequestPostData","params":{"requestId":"r1"}}`, `{"id":4,"result":{"postData":"address=PRIVATEVALUE42"}}`},
		{`{"id":5,"method":"Fetch.getResponseBody","params":{"requestId":"r2"}}`, `{"id":5,"result":{"body":"PRIVATEVALUE42","base64Encoded":false}}`},
		{`{"id":6,"method":"Page.captureScreenshot","params":{"format":"png"}}`, `{"id":6,"result":{"data":"PRIVATEVALUE42"}}`},
		{`{"id":7,"method":"Page.captureSnapshot","params":{}}`, `{"id":7,"result":{"data":"PRIVATEVALUE42"}}`},
		{`{"id":8,"method":"Input.insertText","params":{"text":"PRIVATEVALUE42"}}`, `{"id":8,"result":{}}`},
		{`{"id":9,"method":"Input.dispatchKeyEvent","params":{"type":"keyDown","text":"PRIVATEVALUE42","key":"PRIVATEVALUE42","modifiers":0}}`, `{"id":9,"result":{}}`},
		{`{"id":10,"method":"Fetch.fulfillRequest","params":{"requestId":"r3","responseCode":200,"body":"UFJJVkFURVZBTFVFNDI=PRIVATEVALUE42"}}`, `{"id":10,"result":{}}`},
		{`{"id":11,"method":"IO.read","params":{"handle":"h"}}`, `{"id":11,"result":{"data":"PRIVATEVALUE42","eof":true}}`},
		{`{"id":12,"method":"Page.printToPDF","params":{}}`, `{"id":12,"result":{"data":"PRIVATEVALUE42"}}`},
		{`{"id":13,"method":"DOM.getOuterHTML","params":{"nodeId":1}}`, `{"id":13,"result":{"outerHTML":"PRIVATEVALUE42"}}`},
		{`{"id":14,"method":"Runtime.evaluate","params":{"expression":"document.getElementById('name').value","returnByValue":true}}`, `{"id":14,"result":{"result":{"type":"string","value":"PRIVATEVALUE42"}}}`},
		{`{"id":15,"method":"Runtime.callFunctionOn","params":{"functionDeclaration":"function(v) { this.value = v }","objectId":"o","arguments":[{"value":"PRIVATEVALUE42"}]}}`, `{"id":15,"result":{"result":{"type":"undefined"}}}`},
		{`{"id":16,"method":"DOM.getDocument","params":{"depth":-1}}`, `{"id":16,"result":{"root":{"nodeId":1,"children":[{"nodeType":3,"nodeValue":"PRIVATEVALUE42"}]}}}`},
		{`{"id":17,"method":"Accessibility.getFullAXTree","params":{}}`, `{"id":17,"result":{"nodes":[{"value":{"type":"string","value":"PRIVATEVALUE42"}}]}}`},
	}
	sink := make(collect, 32)
	q := &logQueue{sink: sink}
	j := newJournal("s", "/cdp", q, nil, nil)
	for _, f := range frames {
		frame(j, true, f[0])
		frame(j, false, f[1])
	}
	j.flush()
	for range frames {
		var e contract.CDPLogEntry
		select {
		case e = <-sink:
		case <-time.After(2 * time.Second):
			t.Fatal("missing entry")
		}
		for _, b := range [][]byte{e.RequestRaw, e.RequestParams, e.ResponseRaw, e.ResponseResult} {
			if strings.Contains(string(b), secret) {
				t.Errorf("%s logged page content: %s", e.Method, b)
			}
		}
		if e.Method == "" {
			t.Error("an entry lost its method")
		}
		switch e.Method {
		case "Network.setExtraHTTPHeaders":
			if !strings.Contains(string(e.RequestParams), "keep-me") {
				t.Errorf("other headers were dropped: %s", e.RequestParams)
			}
		case "Input.dispatchKeyEvent":
			if !strings.Contains(string(e.RequestParams), "keyDown") {
				t.Errorf("the key event's type was dropped: %s", e.RequestParams)
			}
		case "Network.getResponseBody":
			if !strings.Contains(string(e.RequestParams), "r1") {
				t.Errorf("the request id was dropped: %s", e.RequestParams)
			}
		}
	}
	if q.bytes.Load() != 0 {
		t.Errorf("capture budget leaked %d bytes", q.bytes.Load())
	}
}
