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
func frame(j *journal, client bool, msg string) {
	tap := j.tap(client)()
	_, _ = tap.Write([]byte(msg))
	tap.Finish()
}

func TestCommandJournal(t *testing.T) {
	sink := make(collect, 8)
	q := &logQueue{sink: sink}
	secret := rand.Text()
	j := newJournal("openbase-session", "/cdp", q, []string{secret})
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
