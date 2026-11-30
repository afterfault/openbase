// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSizeLimitAppliesToConvertedOutput(t *testing.T) {
	html := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}
	mux := http.NewServeMux()
	// 3 KiB of HTML, mostly script, around a short article.
	mux.HandleFunc("/heavy", func(w http.ResponseWriter, _ *http.Request) {
		html(w, "<script>"+strings.Repeat("x", 3<<10)+"</script><p>The article.</p>")
	})
	mux.HandleFunc("/huge", func(w http.ResponseWriter, _ *http.Request) {
		html(w, "<script>"+strings.Repeat("x", 5<<10)+"</script><p>The article.</p>")
	})
	mux.HandleFunc("/long", func(w http.ResponseWriter, _ *http.Request) { html(w, "<p>"+strings.Repeat("word ", 400)+"</p>") })
	var lang string
	mux.HandleFunc("/lang", func(w http.ResponseWriter, r *http.Request) {
		lang = r.Header.Get("Accept-Language")
		html(w, "<p>"+strings.Repeat("A real page with text. ", 10)+"</p>")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := fetcher(t, "127.0.0.0/8") // MaxBytes 1 KiB
	ctx := context.Background()
	md := func(path string) Request {
		r := request(t, srv.URL+path)
		r.Format = "markdown"
		return r
	}
	if r, err := f.HTTP(ctx, md("/heavy")); err != nil || !strings.Contains(r.Content, "The article.") {
		t.Fatalf("markdown of a heavy page: %v %+v", err, r)
	}
	if _, err := f.HTTP(ctx, request(t, srv.URL+"/heavy")); status(t, err) != 502 {
		t.Fatalf("raw heavy page: %v", err)
	}
	if _, err := f.HTTP(ctx, md("/huge")); status(t, err) != 502 {
		t.Fatalf("page over four times the limit: %v", err)
	}
	if _, err := f.HTTP(ctx, md("/long")); status(t, err) != 502 {
		t.Fatalf("markdown over the limit: %v", err)
	}
	if r, err := f.HTTP(ctx, request(t, srv.URL+"/lang")); err != nil || lang != "en-US,en;q=0.9" || RetryInBrowser(r, nil) {
		t.Fatalf("Accept-Language %q: %v", lang, err)
	}
}

func TestRetryInBrowser(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/shell", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><script src="/app.js"></script></head><body><div id="root"></div></body></html>`))
	})
	// Short, but complete: no scripts to render anything more.
	mux.HandleFunc("/static", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><h1>Hello</h1><p>Some <a href="/next">linked</a> text.</p></body></html>`))
	})
	mux.HandleFunc("/denied", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "Access Denied", http.StatusForbidden) })
	mux.HandleFunc("/missing", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "not found", http.StatusNotFound) })
	mux.HandleFunc("/drop", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := fetcher(t, "127.0.0.0/8")
	ctx := context.Background()
	for path, want := range map[string]bool{"/shell": true, "/static": false, "/denied": true, "/drop": true, "/missing": false} {
		r, err := f.HTTP(ctx, request(t, srv.URL+path))
		if got := RetryInBrowser(r, err); got != want {
			t.Errorf("%s: RetryInBrowser = %v, want %v (%v)", path, got, want, err)
		}
	}
	if RetryInBrowser(nil, fail(504, "the fetch timed out")) || RetryInBrowser(nil, fail(400, "bad")) {
		t.Fatal("timeouts and refused addresses are not retried")
	}
}

func TestChallenge(t *testing.T) {
	for name, c := range map[string]struct {
		headers     map[string]string
		title, text string
		n           int
		want        bool
	}{
		"cloudflare header": {map[string]string{"cf-mitigated": "challenge"}, "", "", 0, true},
		"just a moment":     {nil, "Just a moment...", "", 40, true},
		"verifying":         {nil, "", "Performing security verification\nThis website uses a security service", 120, true},
		"passed, loading":   {nil, "", "Verification successful. Waiting for www.example.com to respond", 70, true},
		"a real page":       {nil, "Recipes", "Our best pasta recipes", 5000, false},
		"long page, phrase": {nil, "Blog", "Just a moment ago we shipped", 5000, false},
		"access denied":     {nil, "Access Denied", "You don't have permission to access this server.", 60, false},
	} {
		if got := Challenge(c.headers, c.title, c.text, c.n); got != c.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
