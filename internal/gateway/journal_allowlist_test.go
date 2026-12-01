// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// TestJournalLogsOnlyKnownCommands checks that commands outside the list of
// commands known to carry no content are logged without their parameters and
// results: credentials, card numbers, storage, script sources, evaluated
// values and pictures sent through them never reach the CDP log.
func TestJournalLogsOnlyKnownCommands(t *testing.T) {
	const secret = "PRIVATEVALUE42"
	frames := [][2]string{
		{`{"id":1,"method":"Fetch.continueWithAuth","params":{"requestId":"q","authChallengeResponse":{"response":"ProvideCredentials","username":"jane","password":"PRIVATEVALUE42"}}}`, `{"id":1,"result":{}}`},
		{`{"id":2,"method":"Network.continueInterceptedRequest","params":{"interceptionId":"i","headers":{"Authorization":"Bearer PRIVATEVALUE42"}}}`, `{"id":2,"result":{}}`},
		{`{"id":3,"method":"Autofill.trigger","params":{"fieldId":5,"card":{"number":"PRIVATEVALUE42","name":"Jane","expiryMonth":"01","expiryYear":"2030","cvc":"123"}}}`, `{"id":3,"result":{}}`},
		{`{"id":4,"method":"DOMStorage.getDOMStorageItems","params":{"storageId":{"securityOrigin":"https://a.test","isLocalStorage":true}}}`, `{"id":4,"result":{"entries":[["authToken","PRIVATEVALUE42"]]}}`},
		{`{"id":5,"method":"CacheStorage.requestCachedResponse","params":{"cacheId":"c","requestURL":"https://a.test/me"}}`, `{"id":5,"result":{"response":{"body":"PRIVATEVALUE42"}}}`},
		{`{"id":6,"method":"Network.searchInResponseBody","params":{"requestId":"r","query":"address"}}`, `{"id":6,"result":{"result":[{"lineNumber":1,"lineContent":"address: PRIVATEVALUE42"}]}}`},
		{`{"id":7,"method":"Debugger.getScriptSource","params":{"scriptId":"9"}}`, `{"id":7,"result":{"scriptSource":"window.__STATE__={user:{name:'PRIVATEVALUE42'}}"}}`},
		{`{"id":8,"method":"Runtime.runScript","params":{"scriptId":"9","returnByValue":true}}`, `{"id":8,"result":{"result":{"type":"string","value":"PRIVATEVALUE42"}}}`},
		{`{"id":9,"method":"Debugger.evaluateOnCallFrame","params":{"callFrameId":"f","expression":"x"}}`, `{"id":9,"result":{"result":{"type":"string","value":"PRIVATEVALUE42"}}}`},
		{`{"id":10,"method":"HeadlessExperimental.beginFrame","params":{"screenshot":{"format":"png"}}}`, `{"id":10,"result":{"hasDamage":true,"screenshotData":"PRIVATEVALUE42"}}`},
		{`{"id":11,"method":"IndexedDB.requestData","params":{"databaseName":"d","objectStoreName":"o","indexName":"","skipCount":0,"pageSize":10}}`, `{"id":11,"result":{"objectStoreDataEntries":[{"value":{"type":"string","value":"PRIVATEVALUE42"}}]}}`},
		{`{"id":12,"method":"DOM.setAttributeValue","params":{"nodeId":3,"name":"value","value":"PRIVATEVALUE42"}}`, `{"id":12,"result":{}}`},
		{`{"id":13,"method":"Page.searchInResource","params":{"frameId":"f","url":"https://a.test/","query":"card"}}`, `{"id":13,"result":{"result":[{"lineNumber":1,"lineContent":"card PRIVATEVALUE42"}]}}`},
		{`{"id":14,"method":"LayerTree.replaySnapshot","params":{"snapshotId":"s"}}`, `{"id":14,"result":{"dataURL":"data:image/png;base64,PRIVATEVALUE42"}}`},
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
				t.Errorf("%s logged content: %s", e.Method, b)
				break
			}
		}
		if e.Method == "" || e.ResponseAt.IsZero() {
			t.Errorf("an entry lost its method or reply: %+v", e)
		}
	}
	if q.bytes.Load() != 0 {
		t.Errorf("capture budget leaked %d bytes", q.bytes.Load())
	}
}

// TestJournalKeepsIDsAndScrubsURLs checks what the log keeps of commands it
// does not log in full, and that logged URLs lose their query and user info.
func TestJournalKeepsIDsAndScrubsURLs(t *testing.T) {
	sink := make(collect, 8)
	q := &logQueue{sink: sink}
	j := newJournal("s", "/cdp", q, nil, nil)
	frame(j, true, `{"id":1,"method":"DOM.setAttributeValue","params":{"nodeId":3,"name":"value","value":"Jane Roe"}}`)
	frame(j, false, `{"id":1,"result":{}}`)
	frame(j, true, `{"id":2,"method":"Page.navigate","params":{"url":"https://jane:pw@shop.test/orders?email=jane%40example.com#top","referrer":"https://shop.test/a?b=c"}}`)
	frame(j, false, `{"id":2,"result":{"frameId":"f1","loaderId":"l1"}}`)
	frame(j, true, `{"id":3,"method":"Page.navigate","params":{"url":"data:text/html,<p>Jane Roe</p>"}}`)
	frame(j, false, `{"id":3,"error":{"code":-32000,"message":"Cannot navigate","data":"Jane Roe"}}`)
	frame(j, true, `{"id":4,"method":"Unknown.read","params":{"requestId":"r9"}}`)
	frame(j, false, `{"id":4,"error":{"code":-32000,"message":"no","data":"Jane Roe"}}`)
	j.flush()
	got := map[int64]contract.CDPLogEntry{}
	for range 4 {
		select {
		case e := <-sink:
			var env struct{ ID int64 }
			_ = json.Unmarshal(e.RequestRaw, &env)
			got[env.ID] = e
		case <-time.After(2 * time.Second):
			t.Fatal("missing entry")
		}
	}
	for id, e := range got {
		for _, b := range [][]byte{e.RequestRaw, e.RequestParams, e.ResponseRaw, e.ResponseResult} {
			for _, s := range []string{"Jane", "jane", "pw@", "email"} {
				if strings.Contains(string(b), s) {
					t.Errorf("%d %s logged %q: %s", id, e.Method, s, b)
				}
			}
		}
	}
	if p := string(got[1].RequestParams); !strings.Contains(p, `"nodeId":3`) || !strings.Contains(p, `"bytes":`) {
		t.Errorf("a command left out of the log lost its ids or size: %s", p)
	}
	if string(got[1].ResponseResult) != "{}" {
		t.Errorf("an empty result was not kept: %s", got[1].ResponseResult)
	}
	if p := string(got[2].RequestParams); !strings.Contains(p, "https://shop.test/orders?[redacted]") {
		t.Errorf("navigation URL not kept without its query: %s", p)
	}
	if r := string(got[2].ResponseResult); r != `{"frameId":"f1","loaderId":"l1"}` {
		t.Errorf("Page.navigate result changed: %s", r)
	}
	if p := string(got[4].RequestParams); !strings.Contains(p, `"requestId":"r9"`) {
		t.Errorf("unknown command lost its request id: %s", p)
	}
	if !strings.Contains(string(got[3].ResponseRaw), "Cannot navigate") {
		t.Errorf("error message dropped: %s", got[3].ResponseRaw)
	}
	if q.bytes.Load() != 0 {
		t.Errorf("capture budget leaked %d bytes", q.bytes.Load())
	}
}
