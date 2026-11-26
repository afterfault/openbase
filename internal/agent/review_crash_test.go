// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
)

// A page whose resume fails twice is detached, which releases its wait, so
// it is not left paused for the rest of the session.
func TestAttachDetachesWhenResumeFails(t *testing.T) {
	f := newStreamCDP(t, nil)
	f.mu.Lock()
	f.fail = map[string]bool{"Runtime.runIfWaitingForDebugger": true}
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	conn, resp, err := websocket.Dial(ctx, f.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	r := newRecorder(nil, contract.Observe{})
	r.mux = &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: r.event}
	go func() { _ = r.mux.read(ctx) }()
	r.attach("S1", "T1", true)
	if !f.called("Target.detachFromTarget") {
		t.Fatal("a page whose resume failed was left waiting for the debugger")
	}
}

// Chromium reports one crash twice (Inspector and Target); each target's
// crash is reported once, other targets' crashes are not swallowed, and a
// target that crashes again later is reported again.
func TestCrashDedupPerTarget(t *testing.T) {
	r := newRecorder(nil, contract.Observe{})
	now := time.Now()
	for i, c := range []struct {
		target string
		at     time.Duration
		want   bool
	}{
		{"T1", 0, true},
		{"T1", 100 * time.Millisecond, false},
		{"T2", 200 * time.Millisecond, true},
		{"T1", 10 * time.Second, true},
	} {
		if got := r.firstCrash(c.target, now.Add(c.at)); got != c.want {
			t.Errorf("crash %d (%s at %s): new = %v, want %v", i, c.target, c.at, got, c.want)
		}
	}
}

// Uptime counts from when the sandbox began serving this session (Chromium's
// start, or the warm claim), not from the pooled browser's start.
func TestCrashUptimeFromClaim(t *testing.T) {
	st := &state{}
	st.began.Store(time.Now().Add(-3 * time.Second).UnixNano())
	if c := st.crashContext("renderer"); c.UptimeMS < 3000 || c.UptimeMS > 60000 {
		t.Fatalf("uptime %d ms, want about 3000", c.UptimeMS)
	}
}
