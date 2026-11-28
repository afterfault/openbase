// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
)

// TestDietBench measures the bandwidth diet on real public pages: one cold
// load per URL with the diet off and with it on ("agent"), each in a fresh
// session, counting every byte the session's proxy carried. It runs only
// when OPENBASE_DIET_BENCH names the JSONL file to append rows to. Pages
// are fetched once per mode, only where robots.txt allows it, with no
// logins. See docs/benchmarks.md, "Bandwidth diet".
func TestDietBench(t *testing.T) {
	out := os.Getenv("OPENBASE_DIET_BENCH")
	if out == "" {
		t.Skip("OPENBASE_DIET_BENCH is not set")
	}
	list, err := os.ReadFile("bench/diet/urls.txt")
	if err != nil {
		list, err = os.ReadFile("../../bench/diet/urls.txt")
	}
	if err != nil {
		t.Fatal(err)
	}
	var urls []string
	for _, l := range strings.Split(string(list), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			urls = append(urls, l)
		}
	}
	network := "openbase-dietbench-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=diet", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	proxy, carried := countingProxy(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	t.Setenv("OPENBASE_TEST_SESSION_MEMORY", envOr("OPENBASE_TEST_SESSION_MEMORY", "1g"))
	f := newStackOn(t, network)
	f.sql(t, "UPDATE projects SET concurrency = 8 WHERE id = $1", f.project)
	image := os.Getenv("OPENBASE_TEST_BROWSER_IMAGE")
	digest := command(t, "image", "inspect", "--format", "{{.Id}}", image)
	commit, _ := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	host, _ := os.Hostname()
	base := map[string]any{"host": envOr("OPENBASE_BENCH_HOST", host), "cpus": runtime.NumCPU(), "commit": strings.TrimSpace(string(commit)),
		"image": image, "imageDigest": digest, "at": time.Now().UTC().Format(time.RFC3339)}
	file, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close() //nolint:errcheck // bench output
	var mu sync.Mutex
	emit := func(row map[string]any) {
		for k, v := range base {
			row[k] = v
		}
		b, _ := json.Marshal(row)
		mu.Lock()
		defer mu.Unlock()
		_, _ = file.Write(append(b, '\n'))
	}
	type job struct {
		url, mode, via string
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for j := range jobs {
				before := carried.Load()
				row := f.dietLoad(t, j.url, j.mode, map[bool]string{true: proxy, false: ""}[j.via == "proxy"])
				row["url"], row["mode"], row["via"] = j.url, j.mode, j.via
				if j.via == "proxy" {
					// Only one job uses the proxy at a time (see below).
					row["proxyCarried"] = carried.Load() - before
				}
				emit(row)
			}
		})
	}
	var allowed []string
	proxyOnly := os.Getenv("OPENBASE_DIET_BENCH_ONLY") == "proxy"
	for _, u := range urls {
		if proxyOnly {
			allowed = append(allowed, u)
			continue
		}
		if why := robotsAllow(u); why != "" {
			emit(map[string]any{"url": u, "skipped": why})
			continue
		}
		allowed = append(allowed, u)
		for _, mode := range []string{"off", "agent"} {
			jobs <- job{u, mode, "direct"}
		}
	}
	close(jobs)
	wg.Wait()
	// A subset again through a customer proxy, one load at a time, to show
	// the session's count matches what the proxy carried.
	for _, u := range allowed[:min(5, len(allowed))] {
		for _, mode := range []string{"off", "agent"} {
			before := carried.Load()
			row := f.dietLoad(t, u, mode, proxy)
			row["url"], row["mode"], row["via"], row["proxyCarried"] = u, mode, "proxy", carried.Load()-before
			emit(row)
		}
	}
}

// dietLoad loads target once in a fresh session and returns the row. It
// runs on worker goroutines, so it never fails the test: errors go into the
// row.
func (f *stack) dietLoad(t *testing.T, target, mode, proxy string) map[string]any {
	settings := map[string]any{"diet": mode, "viewport": map[string]int{"width": 1280, "height": 800}}
	req := map[string]any{"browserSettings": settings}
	if proxy != "" {
		req["proxies"] = []map[string]string{{"type": "external", "server": proxy}}
	}
	body, _ := json.Marshal(req)
	row := map[string]any{}
	r := f.json(t.Context(), "POST", "/v1/sessions", f.key, string(body))
	var b browser
	if r.err != nil || r.status != 201 || json.Unmarshal(r.data, &b) != nil {
		row["error"] = fmt.Sprintf("create: %d %v %s", r.status, r.err, r.data)
		return row
	}
	row["sessionId"] = b.ID
	defer func() {
		f.json(context.Background(), "POST", "/v1/sessions/"+b.ID, f.key, `{"status":"REQUEST_RELEASE"}`)
		// The agent sends a last report as the session ends; take the value
		// once it holds still.
		var last bandwidthView
		for i, same := 0, 0; i < 30 && same < 3; i++ {
			time.Sleep(time.Second)
			var v bandwidthView
			r := f.json(context.Background(), "GET", "/v1/x/sessions/"+b.ID+"/bandwidth", f.key, "")
			if r.status != 200 || json.Unmarshal(r.data, &v) != nil {
				continue
			}
			if v.EgressBytes > 0 && v.EgressBytes == last.EgressBytes {
				same++
			} else {
				same = 0
			}
			last = v
		}
		row["egressBytes"], row["proxyBytes"] = last.EgressBytes, last.ProxyBytes
		if last.Diet != nil {
			row["blocked"], row["abortedBytes"], row["passthrough"] = last.Diet.Blocked, last.Diet.AbortedBytes, last.Diet.Passthrough
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, b.ConnectURL, nil) //nolint:bodyclose // Dial owns the upgrade response body.
	if err != nil {
		row["error"] = "dial: " + err.Error()
		return row
	}
	defer c.CloseNow() //nolint:errcheck // bench
	c.SetReadLimit(64 << 20)
	call := func(id int, method string, params any, session string, wait time.Duration) (json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		cmd := map[string]any{"id": id, "method": method, "params": params}
		if session != "" {
			cmd["sessionId"] = session
		}
		if err := wsjson.Write(ctx, c, cmd); err != nil {
			return nil, err
		}
		for {
			var r struct {
				ID     int
				Result json.RawMessage
				Error  *struct{ Message string }
			}
			if err := wsjson.Read(ctx, c, &r); err != nil {
				return nil, fmt.Errorf("%s: %w", method, err)
			}
			if r.ID != id {
				continue
			}
			if r.Error != nil {
				return nil, fmt.Errorf("%s: %s", method, r.Error.Message)
			}
			return r.Result, nil
		}
	}
	raw, err := call(1, "Target.createTarget", map[string]any{"url": "about:blank"}, "", 15*time.Second)
	var tgt struct{ TargetID string }
	if err == nil {
		_ = json.Unmarshal(raw, &tgt)
		raw, err = call(2, "Target.attachToTarget", map[string]any{"targetId": tgt.TargetID, "flatten": true}, "", 15*time.Second)
	}
	var attach struct{ SessionID string }
	if err == nil {
		_ = json.Unmarshal(raw, &attach)
	}
	s := attach.SessionID
	if err != nil {
		row["error"] = "page: " + err.Error()
		return row
	}
	evalOn := func(id int, js string, wait time.Duration) (string, error) {
		raw, err := call(id, "Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}, s, wait)
		if err != nil {
			return "", err
		}
		var v struct{ Result struct{ Value any } }
		_ = json.Unmarshal(raw, &v)
		return fmt.Sprint(v.Result.Value), nil
	}
	began := time.Now()
	raw, err = call(10, "Page.navigate", map[string]any{"url": target}, s, 45*time.Second)
	var nav struct{ ErrorText string }
	_ = json.Unmarshal(raw, &nav)
	if err != nil || nav.ErrorText != "" {
		row["error"] = fmt.Sprintf("navigate: %v %s", err, nav.ErrorText)
		return row
	}
	// The load event (at most 30 s), then a fixed 5 s quiet window for late
	// scripts, lazy images and beacons.
	state, err := evalOn(11, `new Promise(done => { const t0 = Date.now(); const tick = () => document.readyState === "complete" || Date.now() - t0 > 30000 ? done(document.readyState) : setTimeout(tick, 100); tick() })`, 40*time.Second)
	row["loadMs"], row["readyState"] = time.Since(began).Milliseconds(), state
	if err != nil {
		row["error"] = "load: " + err.Error()
		return row
	}
	time.Sleep(5 * time.Second)
	v, err := evalOn(12, `JSON.stringify({title: document.title, text: (document.body ? document.body.innerText : "").length, links: document.links.length,
	  h1: ((document.querySelector("h1") || {}).innerText || "").trim().slice(0, 200), images: document.images.length,
	  status: (performance.getEntriesByType("navigation")[0] || {}).responseStatus || 0})`, 20*time.Second)
	var dom struct {
		Title  string
		Text   int
		Links  int
		H1     string
		Status int
		Images int
	}
	if err != nil || json.Unmarshal([]byte(v), &dom) != nil {
		row["error"] = fmt.Sprintf("dom: %v %s", err, v)
		return row
	}
	row["title"], row["textLen"], row["links"], row["h1"], row["status"], row["images"] = dom.Title, dom.Text, dom.Links, dom.H1, dom.Status, dom.Images
	return row
}

// robotsAllow returns why robots.txt forbids target for every user agent,
// or "" when it may be fetched.
func robotsAllow(target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return "bad URL"
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get(u.Scheme + "://" + u.Host + "/robots.txt")
	if err != nil {
		return ""
	}
	defer resp.Body.Close() //nolint:errcheck // bench
	if resp.StatusCode != 200 {
		return ""
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	star, allow, disallow := false, 0, 0
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	group := false
	for sc.Scan() {
		line := strings.TrimSpace(strings.SplitN(sc.Text(), "#", 2)[0])
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if !group {
				star = false
			}
			group = true
			if v == "*" {
				star = true
			}
		case "allow", "disallow":
			group = false
			if !star || v == "" || !strings.HasPrefix(path, strings.TrimSuffix(v, "*")) {
				continue
			}
			if k == "allow" {
				allow = max(allow, len(v))
			} else {
				disallow = max(disallow, len(v))
			}
		}
	}
	if disallow > allow {
		return "robots.txt disallows " + path
	}
	return ""
}

type countWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// countingProxy is a CONNECT proxy that counts the bytes it carries.
func countingProxy(t *testing.T, host string) (string, *atomic.Int64) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var carried atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close() //nolint:errcheck // bench
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				target, err := net.DialTimeout("tcp", req.Host, 15*time.Second)
				if err != nil {
					_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer target.Close() //nolint:errcheck // bench
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
				// Count as bytes flow, not when a copy ends: an idle
				// keep-alive origin connection may outlive the session.
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(countWriter{target, &carried}, br); done <- struct{}{} }()
				go func() { _, _ = io.Copy(countWriter{c, &carried}, target); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	return "http://" + ln.Addr().String(), &carried
}
