// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// safeBenchSite serves a page with 60 cacheable subresources (max-age one
// hour) and a GET API, and counts the subresource requests that reach it.
func safeBenchSite(t *testing.T, host string) (string, *atomic.Int64) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
		var b strings.Builder
		b.WriteString("<title>bench</title>")
		for i := range 20 {
			fmt.Fprintf(&b, `<link rel="stylesheet" href="/s/%d.css"><script src="/s/%d.js"></script><img src="/s/%d.png" width=1 height=1>`, i, i, i)
		}
		for i := range 200 {
			fmt.Fprintf(&b, "<p>row %d %s</p>", i, strings.Repeat("text ", 20))
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(b.String()))
	})
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\xff\xff?\x00\x05\xfe\x02\xfe\xa7V\xa1\x8b\x00\x00\x00\x00IEND\xaeB`\x82")
	mux.HandleFunc("GET /s/{name}", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		switch name := r.PathValue("name"); {
		case strings.HasSuffix(name, ".css"):
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte("p{margin:2px}"))
		case strings.HasSuffix(name, ".png"):
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		default:
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte("window.n=(window.n||0)+1"))
		}
	})
	mux.HandleFunc("GET /api", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("ok"))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String(), &hits
}

// TestSafeActionsBench measures what safe-action mode costs traffic it does
// not hold: page loads, GET fetches and the HTTP cache. It runs only with
// OPENBASE_SAFE_BENCH set to a file for its JSON results.
func TestSafeActionsBench(t *testing.T) {
	outPath := os.Getenv("OPENBASE_SAFE_BENCH")
	if outPath == "" {
		t.Skip("set OPENBASE_SAFE_BENCH=FILE to run the safe-action benchmark")
	}
	network := "openbase-safe-bench-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=safe", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site, hits := safeBenchSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	results := map[string]any{"image": os.Getenv("OPENBASE_TEST_BROWSER_IMAGE"), "goos": runtime.GOOS, "cpus": runtime.NumCPU(), "at": time.Now().UTC().Format(time.RFC3339)}
	if out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output(); err == nil {
		results["commit"] = strings.TrimSpace(string(out))
	}
	modes := map[string]string{
		"off":  `{"keepAlive":true}`,
		"hold": `{"keepAlive":true,"browserSettings":{"safeActions":{"mode":"hold"}}}`,
		// A URL rule makes the interceptor pause every request, the most it
		// ever does; the rule itself never matches the bench site.
		"hold+urlRule": `{"keepAlive":true,"browserSettings":{"safeActions":{"mode":"hold"},"navigationPolicy":{"blockedUrls":["http://blocked.invalid/*"]}}}`,
	}
	order := []string{"off", "hold", "hold+urlRule"}
	const rounds, loads, fetches = 2, 15, 100
	data := map[string]map[string][]float64{}
	for _, m := range order {
		data[m] = map[string][]float64{}
	}
	for r := range rounds * len(order) {
		mode := order[r%len(order)]
		b := f.create(t, f.key, modes[mode])
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		loadMS(t, c, s, site+"/page", 10) // fills the cache
		before := hits.Load()
		for i := range loads {
			data[mode]["load"] = append(data[mode]["load"], loadMS(t, c, s, site+"/page?"+strconv.Itoa(i), 100+i*2))
		}
		// Subresources fetched from the site per reload: 0 when the cache serves all 60.
		data[mode]["origin"] = append(data[mode]["origin"], float64(hits.Load()-before)/loads)
		for i := range fetches {
			start := time.Now()
			if _, msg := cdpTry(t, c, 1000+i, "Runtime.evaluate", map[string]any{"expression": "fetch('/api?" + strconv.Itoa(i) + "').then((r) => r.text())", "awaitPromise": true}, s); msg != "" {
				t.Fatal(msg)
			}
			data[mode]["fetch"] = append(data[mode]["fetch"], float64(time.Since(start).Microseconds())/1000)
		}
		var pending struct{ Actions []json.RawMessage }
		if mode != "off" {
			f.json(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/actions", f.key, "").expect(t, 200, &pending)
			if len(pending.Actions) != 0 {
				t.Fatalf("%s held %d bench requests", mode, len(pending.Actions))
			}
		}
		_ = c.CloseNow()
		f.release(t, f.key, b.ID)
	}
	out := map[string]any{}
	for mode, m := range data {
		var origin float64
		for _, v := range m["origin"] {
			origin += v
		}
		origin /= float64(len(m["origin"]))
		out[mode] = map[string]float64{"loadP50": pct(m["load"], 0.5), "loadP95": pct(m["load"], 0.95), "fetchP50": pct(m["fetch"], 0.5), "fetchP95": pct(m["fetch"], 0.95),
			"originPerReload": origin, "cacheHitRate": 1 - origin/60}
	}
	out["rounds"], out["loadsPerSession"], out["fetchesPerSession"], out["subresources"] = rounds, loads, fetches, 60
	results["safeActions"] = out
	raw, _ := json.MarshalIndent(results, "", "  ")
	t.Logf("%s", raw)
	if err := os.WriteFile(outPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
