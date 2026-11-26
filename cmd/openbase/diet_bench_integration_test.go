//go:build integration

package main

import (
	"bufio"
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
	for _, u := range urls {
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

// dietLoad loads target once in a fresh session and returns the row.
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
		row["error"] = fmt.Sprintf("create: %d %v", r.status, r.err)
		return row
	}
	c := dial(t, b.ConnectURL)
	s := openPage(t, c)
	start := time.Now()
	raw, msg := cdpTry(t, c, 10, "Page.navigate", map[string]any{"url": target}, s)
	var nav struct{ ErrorText string }
	_ = json.Unmarshal(raw, &nav)
	if msg != "" || nav.ErrorText != "" {
		row["error"] = "navigate: " + msg + nav.ErrorText
	} else {
		// The load event (at most 30 s), then a fixed 5 s quiet window for
		// late scripts, lazy images and beacons.
		evaluate(t, c, 11, s, `new Promise(done => { const t0 = Date.now(); const tick = () => document.readyState === "complete" || Date.now() - t0 > 30000 ? done(document.readyState) : setTimeout(tick, 100); tick() })`)
		row["loadMs"] = time.Since(start).Milliseconds()
		time.Sleep(5 * time.Second)
		var dom struct {
			Title  string
			Text   int
			Links  int
			H1     string
			Status int
			Images int
		}
		v := evaluate(t, c, 12, s, `JSON.stringify({title: document.title, text: (document.body ? document.body.innerText : "").length, links: document.links.length,
		  h1: ((document.querySelector("h1") || {}).innerText || "").trim().slice(0, 200), images: document.images.length,
		  status: (performance.getEntriesByType("navigation")[0] || {}).responseStatus || 0})`)
		if err := json.Unmarshal([]byte(v), &dom); err != nil {
			row["error"] = "dom: " + v
		}
		row["title"], row["textLen"], row["links"], row["h1"], row["status"], row["images"] = dom.Title, dom.Text, dom.Links, dom.H1, dom.Status, dom.Images
	}
	_ = c.CloseNow()
	f.release(t, f.key, b.ID)
	// The agent sends a last report as the session ends; take the value
	// once it holds still.
	var last bandwidthView
	for i, same := 0, 0; i < 30 && same < 3; i++ {
		time.Sleep(time.Second)
		var v bandwidthView
		f.json(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/bandwidth", f.key, "").expect(t, 200, &v)
		if v.EgressBytes > 0 && v.EgressBytes == last.EgressBytes {
			same++
		} else {
			same = 0
		}
		last = v
	}
	row["egressBytes"], row["proxyBytes"], row["sessionId"] = last.EgressBytes, last.ProxyBytes, b.ID
	if last.Diet != nil {
		row["blocked"], row["abortedBytes"] = last.Diet.Blocked, last.Diet.AbortedBytes
	}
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
				go func() { n, _ := io.Copy(target, br); carried.Add(n) }()
				n, _ := io.Copy(c, target)
				carried.Add(n)
			}()
		}
	}()
	return "http://" + ln.Addr().String(), &carried
}
