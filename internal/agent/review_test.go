// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// A redirect hop is written with the redirect's status and timing, with
// wire timing on or off.
func TestRedirectHop(t *testing.T) {
	for _, wt := range []bool{true, false} {
		r := newRecorder(nil, contract.Observe{WireTiming: wt})
		ev := func(m, p string) { r.event("S", m, json.RawMessage(p)) }
		timing := `{"requestTime":1.0,"dnsStart":-1,"dnsEnd":-1,"connectStart":-1,"connectEnd":-1,"sslStart":-1,"sslEnd":-1,"sendStart":1,"sendEnd":2,"receiveHeadersEnd":150}`
		ev("Network.requestWillBeSent", `{"requestId":"1","request":{"url":"http://a.test/old","method":"GET"},"timestamp":1,"wallTime":1700000000,"type":"Document"}`)
		ev("Network.requestWillBeSent", `{"requestId":"1","request":{"url":"http://a.test/new","method":"GET"},"timestamp":1.2,"wallTime":1700000000.2,"type":"Document","redirectResponse":{"status":302,"protocol":"http/1.1","timing":`+timing+`}}`)
		ev("Network.responseReceived", `{"requestId":"1","timestamp":1.3,"type":"Document","response":{"status":200,"protocol":"http/1.1","timing":`+strings.Replace(timing, "1.0", "1.2", 1)+`}}`)
		ev("Network.loadingFinished", `{"requestId":"1","timestamp":1.4,"encodedDataLength":10}`)
		lines := strings.Split(string(r.streams["network"].take()), "\n")
		if len(lines) != 2 {
			t.Fatalf("wireTiming %v: want 2 entries, got %d: %s", wt, len(lines), lines)
		}
		var hop struct {
			URL    string
			Status int
			Timing json.RawMessage
		}
		_ = json.Unmarshal([]byte(lines[0]), &hop)
		if hop.Status != 302 || !strings.HasSuffix(hop.URL, "/old") || (wt && hop.Timing == nil) {
			t.Errorf("wireTiming %v: redirect hop %+v, timing %s (want 302 with phases)", wt, hop, hop.Timing)
		}
	}
}

// Target.attachToTarget's reply carries result.sessionId, which is not the
// reply's session; each connection keeps its own pending commands; commands
// that never get a reply expire.
func TestTimerPairing(t *testing.T) {
	st := &state{}
	st.timer.Store(&cdpTimer{out: &stream{kind: cdpTimingKind, limit: 1 << 20}})
	c1, c2 := &connTiming{st: st}, &connTiming{st: st}
	tm := c1.get(true)
	tm.command([]byte(`{"id":5,"method":"Target.attachToTarget","params":{"targetId":"T","flatten":true}}`))
	tap := c1.tap()
	_, _ = tap.Write([]byte(`{"id":5,"result":{"sessionId":"8C1DAF"}}`))
	tap.Finish()
	if len(tm.pending) != 0 {
		t.Errorf("attachToTarget reply not matched: %d pending", len(tm.pending))
	}
	tm.command([]byte(`{"id":6,"method":"Runtime.evaluate","sessionId":"AB"}`))
	tap = c1.tap()
	_, _ = tap.Write([]byte(`{"id":6,"result":{"result":{"type":"string","value":"x"}},"sessionId":"AB"}`))
	tap.Finish()
	if len(tm.pending) != 0 {
		t.Errorf("session reply not matched: %v", tm.pending)
	}
	// Two clients on their own connections both use id 1.
	c1.get(true).command([]byte(`{"id":1,"method":"Page.navigate"}`))
	c2.get(true).command([]byte(`{"id":1,"method":"Runtime.evaluate"}`))
	if len(c1.get(false).pending) != 1 || len(c2.get(false).pending) != 1 {
		t.Error("two connections share pending commands")
	}
	// Refused commands never get a reply: they expire.
	old := c1.get(false)
	old.pending["/99"] = pendingCommand{method: "Browser.close", at: time.Now().Add(-2 * pendingTTL)}
	for i := range 300 {
		old.command([]byte(`{"id":` + itoa(1000+i) + `,"method":"Page.reload"}`))
	}
	if _, ok := old.pending["/99"]; ok {
		t.Error("an unanswered command never expired")
	}
	if got := replySession([]byte(`{"id":1,"result":{"sessionId":"X"}}`)); got != "" {
		t.Errorf("result.sessionId read as the reply's: %q", got)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// Stats samples write zero values, so a chart sees idle seconds; events
// write only their name.
func TestStatsLineZeros(t *testing.T) {
	r := newRecorder(nil, contract.Observe{Stats: true})
	r.stats(statsLine{CPU: 0, Targets: 0})
	r.agentEvent("anchor")
	lines := strings.Split(string(r.streams[statsKind].take()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"cpuPercent":0`) || !strings.Contains(lines[0], `"targets":0`) {
		t.Errorf("sample line %q", lines[0])
	}
	if strings.Contains(lines[1], "cpuPercent") {
		t.Errorf("event line %q carries sample fields", lines[1])
	}
}
