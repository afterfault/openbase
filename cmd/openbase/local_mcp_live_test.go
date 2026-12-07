// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// live_view in local mode serves a watch-only page on 127.0.0.1 that
// streams the session's active tab, follows navigation, refuses other
// hosts and wrong tokens, and goes away with the connection.
func TestLocalMCPLiveView(t *testing.T) {
	e := newLocalEnv(t)
	site := localFixture(t)
	a, _ := e.start()
	a.ok("navigate", map[string]any{"url": site.URL + "/"})
	out := a.ok("live_view", nil)
	m := regexp.MustCompile(`http://127\.0\.0\.1:\d+/[0-9a-f]{32}/`).FindString(out)
	if m == "" {
		t.Fatalf("no link in %s", out)
	}
	get := func(u string, host string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
		if host != "" {
			req.Host = host
		}
		return http.DefaultClient.Do(req)
	}

	res, err := get(m, "")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(body), "OpenBase live view") || !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("page: %d %v\n%s", res.StatusCode, res.Header, body)
	}
	if res, err = get(m[:len(m)-33]+strings.Repeat("0", 32)+"/", ""); err != nil || res.StatusCode != 404 {
		t.Fatalf("a wrong token: %v %v", res.StatusCode, err)
	}
	if res, err = get(m, "evil.example:80"); err != nil || res.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("another host: %v %v", res.StatusCode, err)
	}

	// The stream sends the tab as JPEG frames, and a new one after the
	// agent navigates.
	res, err = get(m+"stream", "")
	if err != nil || !strings.HasPrefix(res.Header.Get("Content-Type"), "multipart/x-mixed-replace") {
		t.Fatalf("stream: %v %v", err, res.Header)
	}
	frames := make(chan []byte, 16)
	go func() {
		defer res.Body.Close()
		r := bufio.NewReader(res.Body)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				close(frames)
				return
			}
			if !strings.HasPrefix(line, "--openbaseframe") {
				continue
			}
			h, err := textproto.NewReader(r).ReadMIMEHeader()
			if err != nil {
				close(frames)
				return
			}
			n, _ := strconv.Atoi(h.Get("Content-Length"))
			buf := make([]byte, n)
			if _, err := io.ReadFull(r, buf); err != nil {
				close(frames)
				return
			}
			frames <- buf
		}
	}()
	next := func() []byte {
		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatal("the stream ended")
			}
			return f
		case <-time.After(10 * time.Second):
			t.Fatal("no frame")
		}
		return nil
	}
	if f := next(); !bytes.HasPrefix(f, []byte{0xFF, 0xD8}) {
		t.Fatalf("not a JPEG: % x", f[:4])
	}
	a.ok("navigate", map[string]any{"url": site.URL + "/form"})
	next()

	res, err = get(m+"state", "")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Running bool
		Tabs    []struct {
			URL    string
			Active bool
		}
	}
	_ = json.NewDecoder(res.Body).Decode(&st)
	_ = res.Body.Close()
	if !st.Running || len(st.Tabs) != 1 || !strings.HasSuffix(st.Tabs[0].URL, "/form") {
		t.Fatalf("state: %+v", st)
	}
	// The same link again while it runs.
	if again := a.ok("live_view", nil); !strings.Contains(again, m) {
		t.Fatalf("a second live_view: %s", again)
	}

	// It goes away with the connection.
	_ = a.cs.Close()
	_ = a.cmd.Wait()
	if res, err := get(m, ""); err == nil {
		_ = res.Body.Close()
		t.Fatalf("the view outlived the connection: %d", res.StatusCode)
	}
}
