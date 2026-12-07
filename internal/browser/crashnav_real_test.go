// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// crashSite serves pages whose renderer dies each time they load, as a page
// that runs out of memory does: the page asks for /crashme and the test
// crashes the active tab's renderer over CDP. /hog crashes while it loads (an
// image it waits on never arrives), /hogsoon a moment after its load ended.
// /next is an ordinary page.
func crashSite(t *testing.T, b *Browser) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/hog":
			_, _ = fmt.Fprint(w, "<title>hog</title><img src=/slow><script>fetch('/crashme')</script>")
		case "/hogsoon":
			_, _ = fmt.Fprint(w, "<title>hog soon</title><script>setTimeout(()=>fetch('/crashme'),300)</script>")
		case "/next":
			_, _ = fmt.Fprint(w, "<title>next</title><h1>Still here</h1>")
		case "/slow":
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		case "/crashme":
			b.mu.Lock()
			session := b.active.session
			b.mu.Unlock()
			// Page.crash never answers: the renderer is gone.
			b.c.send(session, "Page.crash", nil)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// waitCrashed waits until the browser has seen the active tab's renderer
// die, and for the crash's second event: Target.targetCrashed and
// Inspector.targetCrashed both report it.
func waitCrashed(t *testing.T, b *Browser) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		b.mu.Lock()
		crashed := b.active != nil && b.active.crashed != ""
		b.mu.Unlock()
		if crashed {
			time.Sleep(500 * time.Millisecond)
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the page never crashed")
		}
	}
}

// A call that opens a new page in a tab whose page crashes every time it
// loads does not load the crashing page again first: it says the page
// crashed and opens the new one. Reloading it first would crash the tab
// again during the call.
func TestRealNavigateAwayFromACrashingPage(t *testing.T) {
	b, _ := realBrowser(t, nil)
	site := crashSite(t, b)
	_, _ = b.Navigate(t.Context(), "", site+"/hog", 30*time.Second)
	waitCrashed(t, b)
	next := site + "/next"
	notes := b.Recover(t.Context(), Opening{URL: next})
	if _, err := b.Navigate(t.Context(), "", next, 30*time.Second); err != nil {
		t.Fatalf("navigate away from the crashing page: %v (notes: %q)", err, notes)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "crashed (") || !strings.Contains(notes[0], "not reloaded, since this call opens "+next) {
		t.Fatalf("notes = %q", notes)
	}
	if _, title, url, _ := b.Page(t.Context(), ""); title != "next" || url != next {
		t.Fatalf("the tab shows %q %s", title, url)
	}
	if again := b.Recover(t.Context()); len(again) != 0 {
		t.Fatalf("the crash was reported twice: %q", again)
	}
}

// A page that crashes again soon after Recover reloaded it is not reloaded
// on every later call: the tab is left on about:blank, and the note says to
// open another page.
func TestRealCrashLoopIsNotReloadedAgain(t *testing.T) {
	for _, page := range []string{"/hogsoon", "/hog"} {
		t.Run(strings.TrimPrefix(page, "/"), func(t *testing.T) {
			b, _ := realBrowser(t, nil)
			site := crashSite(t, b)
			_, _ = b.Navigate(t.Context(), "", site+page, 30*time.Second)
			waitCrashed(t, b)
			// The first crash is reloaded (and the reload may itself crash).
			if notes := b.Recover(t.Context()); len(notes) != 1 || !strings.Contains(notes[0], site+page) || strings.Contains(notes[0], "not reloaded") {
				t.Fatalf("first crash: %q", notes)
			}
			waitCrashed(t, b)
			notes := b.Recover(t.Context())
			if len(notes) != 1 || !strings.Contains(notes[0], "not reloaded again") || !strings.Contains(notes[0], "about:blank") {
				t.Fatalf("second crash soon after the reload: %q", notes)
			}
			if _, _, url, _ := b.Page(t.Context(), ""); url != "about:blank" {
				t.Fatalf("the tab is on %s, want about:blank", url)
			}
			if _, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{}); err != nil {
				t.Fatalf("snapshot of the blank tab: %v", err)
			}
			if again := b.Recover(t.Context()); len(again) != 0 {
				t.Fatalf("a crash was reported twice: %q", again)
			}
			open(t, b, site+"/next")
			if title := jsValue(t, b, "document.title"); title != "next" {
				t.Fatalf("title after navigating on: %q", title)
			}
		})
	}
}
