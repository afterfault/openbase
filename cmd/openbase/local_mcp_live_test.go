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
	request := func(u, host string) *http.Request {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
		if host != "" {
			req.Host = host
		}
		return req
	}
	// get reads a whole response.
	get := func(u, host string) (int, http.Header, []byte, error) {
		res, err := http.DefaultClient.Do(request(u, host))
		if err != nil {
			return 0, nil, nil, err
		}
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		return res.StatusCode, res.Header, body, err
	}

	code, h, body, err := get(m, "")
	if err != nil || code != 200 || !strings.Contains(string(body), "OpenBase live view") || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("page: %d %v %v\n%s", code, err, h, body)
	}
	if code, _, _, err = get(m[:len(m)-33]+strings.Repeat("0", 32)+"/", ""); err != nil || code != 404 {
		t.Fatalf("a wrong token: %v %v", code, err)
	}
	if code, _, _, err = get(m, "evil.example:80"); err != nil || code != http.StatusMisdirectedRequest {
		t.Fatalf("another host: %v %v", code, err)
	}

	// The stream sends the tab as JPEG frames, and a new one after the
	// agent navigates.
	res, err := http.DefaultClient.Do(request(m+"stream", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "multipart/x-mixed-replace") {
		t.Fatalf("stream: %v", res.Header)
	}
	frames := make(chan []byte, 16)
	go func() {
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

	code, _, body, err = get(m+"state", "")
	if err != nil || code != 200 {
		t.Fatal(code, err)
	}
	var st struct {
		Running bool
		Tabs    []struct {
			URL    string
			Active bool
		}
	}
	_ = json.Unmarshal(body, &st)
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
	if code, _, _, err := get(m, ""); err == nil {
		t.Fatalf("the view outlived the connection: %d", code)
	}
}
