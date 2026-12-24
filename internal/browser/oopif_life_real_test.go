// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Pages for a frame's life after the first snapshot: it navigates, its
// renderer crashes, or it is removed while a command waits on it. Every
// button a stale ref could land on by mistake posts "WRONG ..." to the page.
var oopifLifePages = map[string]string{
	"/p1": `<h1>Parent</h1><iframe id=f width=600 height=400></iframe><p id=log>none</p>
<script>addEventListener('message',e=>{document.getElementById('log').textContent=e.data});document.getElementById('f').src='http://b.test:'+location.port+'/c1'</script>`,
	"/c1":   `<h2>One</h2><button onclick="parent.postMessage('c1 send','*')">Send</button>`,
	"/c1b":  `<h2>One b</h2><button onclick="parent.postMessage('WRONG same-site Send','*')">Send</button>`,
	"/c2":   `<h2>Two</h2><button onclick="parent.postMessage('WRONG Delete','*')">Delete</button><button onclick="parent.postMessage('WRONG c2 Send','*')">Send</button>`,
	"/busy": `<button onclick="document.body.append(' clicked')">Busy</button><script>addEventListener('message',()=>{const e=Date.now()+15000;while(Date.now()<e){}})</script>`,
	"/pb":   `<h1>P</h1><iframe id=f width=600 height=400></iframe><script>document.getElementById('f').src='http://b.test:'+location.port+'/busy'</script>`,
	"/c4":   `<h2>Four</h2><button onclick="document.getElementById('o').textContent='order placed'">Place order</button><p id=o>cart</p>`,
	"/p4":   `<h1>Shop</h1><iframe id=f width=600 height=400></iframe><script>document.getElementById('f').src='http://b.test:'+location.port+'/c4'</script>`,
}

func frameLog(t *testing.T, b *Browser) string {
	t.Helper()
	v, err := b.Evaluate(t.Context(), "", "document.getElementById('log').textContent")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(v), `"`)
}

// oneFrameSession is the session of the tab's only attached frame.
func oneFrameSession(t *testing.T, b *Browser) string {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, tab := range b.tabs {
		if tab.oop != nil {
			for s := range tab.oop.frames {
				return s
			}
		}
	}
	t.Fatal("no frame attached")
	return ""
}

// expectStale clicks a ref that must not act on anything.
func expectStale(t *testing.T, b *Browser, ref string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	err := b.Click(ctx, "", Target{Ref: ref, Wait: time.Second}, ClickOptions{})
	time.Sleep(300 * time.Millisecond)
	if log := frameLog(t, b); strings.HasPrefix(log, "WRONG") {
		t.Fatalf("an old ref %s acted on the frame's new document: %q (err %v)", ref, log, err)
	}
	var se *StaleError
	if !errors.As(err, &se) {
		t.Fatalf("an old ref %s after the frame navigated: want a stale error, got %v", ref, err)
	}
}

// A frame that navigates, to another site or within its own, keeps its
// target and session: its old refs must still be retired.
func TestRealOOPIFFrameNavigationRetiresRefs(t *testing.T) {
	t.Setenv(oopifEnv, "1")
	b, base := realBrowserArgs(t, oopifLifePages, oopifFlags...)
	port := base[strings.LastIndex(base, ":")+1:]
	open(t, b, "http://a.test:"+port+"/p1")
	send := refIn(t, waitSnapshot(t, b, SnapshotOptions{}, `button "Send"`), "button", "Send")

	// Cross-site: b.test to c.test, both out of process.
	if _, err := b.Evaluate(t.Context(), "", "document.getElementById('f').src='http://c.test:'+location.port+'/c2';1"); err != nil {
		t.Fatal(err)
	}
	snap := waitSnapshot(t, b, SnapshotOptions{}, `button "Delete"`)
	if strings.Contains(snap, "[ref="+send+"]") {
		t.Fatalf("the frame's new document reuses the old ref %s:\n%s", send, snap)
	}
	expectStale(t, b, send)
	if part, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{Ref: send}); err == nil {
		t.Fatalf("snapshot ref= of a ref from the frame's old document answered:\n%s", part)
	}

	// Same site: c.test/c2 to c.test/c1b, a page with a button of the same name.
	send2 := refIn(t, snap, "button", "Send")
	if _, err := b.Evaluate(t.Context(), "", "document.getElementById('f').src='http://c.test:'+location.port+'/c1b';1"); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, b, SnapshotOptions{}, "One b")
	expectStale(t, b, send2)
}

// A frame whose renderer crashed answers at once instead of holding every
// snapshot and action until the caller's deadline.
func TestRealOOPIFCrashedFrameFailsFast(t *testing.T) {
	t.Setenv(oopifEnv, "1")
	b, base := realBrowserArgs(t, oopifLifePages, oopifFlags...)
	port := base[strings.LastIndex(base, ":")+1:]
	open(t, b, "http://a.test:"+port+"/p1")
	send := refIn(t, waitSnapshot(t, b, SnapshotOptions{}, `button "Send"`), "button", "Send")
	b.c.send(oneFrameSession(t, b), "Page.crash", nil)
	time.Sleep(time.Second)
	for i := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		start := time.Now()
		snap, _, err := b.Snapshot(ctx, "", SnapshotOptions{})
		cancel()
		if err != nil || !strings.Contains(snap, "Parent") || time.Since(start) > 5*time.Second {
			t.Fatalf("snapshot %d of a page with a crashed frame: %v in %v:\n%s", i, err, time.Since(start), snap)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	start := time.Now()
	err := b.Click(ctx, "", Target{Ref: send, Wait: time.Millisecond}, ClickOptions{})
	if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("click on a crashed frame's element: %v in %v", err, time.Since(start))
	}
	if !strings.Contains(err.Error(), "crashed") {
		t.Fatalf("the error does not say the frame crashed: %v", err)
	}
}

// A frame removed while a command waits on its session ends that command:
// Chromium never answers commands of a detached session.
func TestRealOOPIFDetachDuringCall(t *testing.T) {
	t.Setenv(oopifEnv, "1")
	b, base := realBrowserArgs(t, oopifLifePages, oopifFlags...)
	port := base[strings.LastIndex(base, ":")+1:]
	open(t, b, "http://a.test:"+port+"/pb")
	busy := refIn(t, waitSnapshot(t, b, SnapshotOptions{}, `button "Busy"`), "button", "Busy")
	// The frame's main thread blocks for 15 s; the page removes it after 1.5 s.
	if _, err := b.Evaluate(t.Context(), "", "document.getElementById('f').contentWindow.postMessage('go','*');setTimeout(()=>document.getElementById('f').remove(),1500);1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	err := b.Click(ctx, "", Target{Ref: busy}, ClickOptions{})
	if err == nil || errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("click on a frame removed during the call: %v in %v", err, time.Since(start))
	}
}

// After an action in a cross-site frame, the change report must not claim
// that nothing changed: it does not wait for the frame's own changes.
func TestRealOOPIFChangesAfterFrameAction(t *testing.T) {
	t.Setenv(oopifEnv, "1")
	b, base := realBrowserArgs(t, oopifLifePages, oopifFlags...)
	port := base[strings.LastIndex(base, ":")+1:]
	open(t, b, "http://a.test:"+port+"/p4")
	place := refIn(t, waitSnapshot(t, b, SnapshotOptions{}, `button "Place order"`), "button", "Place order")
	seq := b.Mark()
	if err := b.Click(t.Context(), "", Target{Ref: place}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	ch, err := b.Changes(t.Context(), "", seq, 2000, false)
	if err != nil {
		t.Fatal(err)
	}
	// It either shows the frame's change or says that one can be missed.
	if !strings.Contains(ch, "order placed") && !strings.Contains(ch, "cross-site frames can be missed") {
		t.Fatalf("change report after a click in a cross-site frame: %q", ch)
	}
	waitSnapshot(t, b, SnapshotOptions{}, "order placed")
}

// A cross-site iframe that is on the page but not attached (here: let go of
// by hand, as past the frame cap) costs the attach wait once, not on every
// snapshot.
func TestRealOOPIFUnattachedFrameWaitsOnce(t *testing.T) {
	t.Setenv(oopifEnv, "1")
	b, base := realBrowserArgs(t, oopifLifePages, oopifFlags...)
	port := base[strings.LastIndex(base, ":")+1:]
	open(t, b, "http://a.test:"+port+"/p1")
	waitSnapshot(t, b, SnapshotOptions{}, `button "Send"`)
	b.c.send(b.tabs[0].session, "Target.detachFromTarget", map[string]any{"sessionId": oneFrameSession(t, b)})
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		b.mu.Lock()
		n := len(b.tabs[0].oop.frames)
		b.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the frame never detached")
		}
	}
	if _, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	snap, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{})
	if err != nil || !strings.Contains(snap, "content not inspected") {
		t.Fatalf("snapshot: %v\n%s", err, snap)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Fatalf("a second snapshot waited for the unattached frame again: %v", d)
	}
}
