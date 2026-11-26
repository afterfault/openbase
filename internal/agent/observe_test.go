// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestCDPMethod(t *testing.T) {
	for msg, want := range map[string]string{
		`{"id":1,"method":"Page.navigate","params":{"url":"https://x/?q=secret"}}`: "Page.navigate",
		`{"id":2, "method": "Runtime.evaluate"}`:                                   "Runtime.evaluate",
		`{"id":3,"method":"a b"}`:                                                  "",
		`{"id":4,"method":12}`:                                                     "",
		`{"id":5,"params":{}}`:                                                     "",
		`{"id":6,"method":"` + strings.Repeat("A", 200) + `"}`:                     "",
	} {
		if got := cdpMethod([]byte(msg)); got != want {
			t.Errorf("cdpMethod(%.40s) = %q, want %q", msg, got, want)
		}
	}
}

func TestMethodRing(t *testing.T) {
	var r methodRing
	if len(r.list()) != 0 {
		t.Fatal("new ring not empty")
	}
	for i := range 3 {
		r.add(fmt.Sprint("M.", i))
	}
	if got := strings.Join(r.list(), ","); got != "M.0,M.1,M.2" {
		t.Fatalf("list = %s", got)
	}
	for i := 3; i < 75; i++ {
		r.add(fmt.Sprint("M.", i))
	}
	got := r.list()
	if len(got) != methodRingSize || got[0] != "M.25" || got[len(got)-1] != "M.74" {
		t.Fatalf("list = %v", got)
	}
}

func TestReplyID(t *testing.T) {
	for head, want := range map[string]string{`{"id":12,"result":{}}`: "12", `{"id":7}`: "7"} {
		if got, ok := replyID([]byte(head)); !ok || got != want {
			t.Errorf("replyID(%s) = %q, %v", head, got, ok)
		}
	}
	for _, head := range []string{`{"method":"Page.loadEventFired"}`, `{"id":`, `{"id":123`} {
		if _, ok := replyID([]byte(head)); ok {
			t.Errorf("replyID(%s) matched", head)
		}
	}
}

func TestTimerPairsReplies(t *testing.T) {
	out := &stream{kind: cdpTimingKind, limit: 1 << 20}
	tm := &cdpTimer{out: out}
	tm.command([]byte(`{"id":5,"method":"DOM.getDocument","sessionId":"S1"}`))
	tm.command([]byte(`{"id":5,"method":"Page.reload"}`))
	tm.answered([]byte(`{"id":5,"result":{}`), []byte(`,"sessionId":"S1"}`))
	tm.answered([]byte(`{"id":9,"result":{}}`), nil)
	if len(tm.pending) != 1 {
		t.Fatalf("pending = %v", tm.pending)
	}
	if _, ok := tm.pending["/5"]; !ok {
		t.Fatalf("browser-level command lost: %v", tm.pending)
	}
}

func TestPhases(t *testing.T) {
	tm := &cdpTiming{RequestTime: 100, DNSStart: 0, DNSEnd: 10, ConnectStart: 10, ConnectEnd: 50, SSLStart: 30, SSLEnd: 50,
		SendStart: 50, SendEnd: 51, ReceiveHeadersStart: 150, ReceiveHeadersEnd: 151}
	p := phases(tm, 99.99, 100.2)
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.01 }
	if !near(p.Blocked, 10) || !near(p.DNS, 10) || !near(p.Connect, 20) || !near(p.TLS, 20) || !near(p.Send, 1) || !near(p.Wait, 100) || !near(p.Receive, 49) {
		t.Fatalf("phases = %+v", *p)
	}
	reused := &cdpTiming{RequestTime: 100, DNSStart: -1, DNSEnd: -1, ConnectStart: -1, ConnectEnd: -1, SSLStart: -1, SSLEnd: -1,
		SendStart: 2, SendEnd: 3, ReceiveHeadersEnd: 23}
	q := phases(reused, 100, 0)
	if q.DNS != 0 || q.Connect != 0 || q.TLS != 0 || !near(q.Blocked, 2) || !near(q.Wait, 20) || q.Receive != 0 {
		t.Fatalf("reused connection phases = %+v", *q)
	}
}
