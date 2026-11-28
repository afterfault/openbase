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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

// benchSite serves a page with 40 small subresources, a fixed mix for the
// wire-timing and density measurements.
func benchSite(t *testing.T, host string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
		var b strings.Builder
		b.WriteString("<title>bench</title><style>body{font:14px sans-serif}</style>")
		for i := range 20 {
			fmt.Fprintf(&b, `<link rel="stylesheet" href="/s/%d.css"><script src="/s/%d.js"></script>`, i, i)
		}
		for i := range 200 {
			fmt.Fprintf(&b, "<p>row %d %s</p>", i, strings.Repeat("text ", 20))
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(b.String()))
	})
	mux.HandleFunc("GET /s/{name}", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.PathValue("name"), ".css") {
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte("p{margin:2px}"))
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte("window.n=(window.n||0)+1"))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String()
}

func pct(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return s[min(len(s)-1, int(p*float64(len(s))))]
}

// loadMS navigates and waits for the load event, in milliseconds.
func loadMS(t *testing.T, c *websocket.Conn, s, url string, id int) float64 {
	t.Helper()
	start := time.Now()
	if _, msg := cdpTry(t, c, id, "Page.navigate", map[string]any{"url": url}, s); msg != "" {
		t.Fatal(msg)
	}
	js := `new Promise(r => document.readyState === "complete" ? r(1) : addEventListener("load", () => r(1)))`
	if _, msg := cdpTry(t, c, id+1, "Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true}, s); msg != "" {
		t.Fatal(msg)
	}
	return float64(time.Since(start).Microseconds()) / 1000
}

// containerMiB is the session container's memory use as docker reports it.
func containerMiB(t *testing.T, id string) float64 {
	t.Helper()
	out, err := exec.Command("docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", "openbase-session-"+id).Output()
	if err != nil {
		t.Fatal(err)
	}
	used, _, _ := strings.Cut(strings.TrimSpace(string(out)), " /")
	for unit, scale := range map[string]float64{"GiB": 1024, "MiB": 1, "KiB": 1.0 / 1024} {
		if v, ok := strings.CutSuffix(used, unit); ok {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatal(err)
			}
			return n * scale
		}
	}
	t.Fatalf("docker stats: %q", out)
	return 0
}

// TestObserveBench measures wire-timing overhead and session density. It runs
// only with OPENBASE_OBSERVE_BENCH set to a file for its JSON results.
func TestObserveBench(t *testing.T) {
	outPath := os.Getenv("OPENBASE_OBSERVE_BENCH")
	if outPath == "" {
		t.Skip("set OPENBASE_OBSERVE_BENCH=FILE to run the observability benchmarks")
	}
	network := "openbase-observe-bench-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=observe", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := benchSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	f.sql(t, "UPDATE projects SET concurrency = 32 WHERE id = $1", f.project)
	results := map[string]any{"image": os.Getenv("OPENBASE_TEST_BROWSER_IMAGE"), "goos": runtime.GOOS, "cpus": runtime.NumCPU(), "at": time.Now().UTC().Format(time.RFC3339)}
	if out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output(); err == nil {
		results["commit"] = strings.TrimSpace(string(out))
	}

	// Wire timing: the same page loads and CDP round trips with it off and on,
	// alternating sessions so drift on the shared host hits both alike.
	const rounds, loads, pings = 4, 15, 100
	timing := map[string]map[string][]float64{"off": {}, "on": {}}
	for r := range rounds * 2 {
		mode := []string{"off", "on"}[r%2]
		body := `{"keepAlive":true}`
		if mode == "on" {
			body = `{"keepAlive":true,"browserSettings":{"wireTiming":true}}`
		}
		b := f.create(t, f.key, body)
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		loadMS(t, c, s, site+"/page", 10) // warm-up
		for i := range loads {
			timing[mode]["load"] = append(timing[mode]["load"], loadMS(t, c, s, site+"/page?"+strconv.Itoa(i), 100+i*2))
		}
		for i := range pings {
			start := time.Now()
			if _, msg := cdpTry(t, c, 1000+i, "Runtime.evaluate", map[string]any{"expression": "1"}, s); msg != "" {
				t.Fatal(msg)
			}
			timing[mode]["cdp"] = append(timing[mode]["cdp"], float64(time.Since(start).Microseconds())/1000)
		}
		timing[mode]["mib"] = append(timing[mode]["mib"], containerMiB(t, b.ID))
		_ = c.CloseNow()
		f.release(t, f.key, b.ID)
	}
	wt := map[string]any{}
	for mode, m := range timing {
		wt[mode] = map[string]float64{"loadP50": pct(m["load"], 0.5), "loadP95": pct(m["load"], 0.95), "cdpP50": pct(m["cdp"], 0.5), "cdpP95": pct(m["cdp"], 0.95), "mibP50": pct(m["mib"], 0.5)}
	}
	wt["rounds"], wt["loadsPerSession"], wt["pingsPerSession"] = rounds, loads, pings
	results["wireTiming"] = wt

	// Density: N sessions open at once on the fixed page, then each
	// container's memory, with the extras off and with all of them on.
	n, _ := strconv.Atoi(os.Getenv("OPENBASE_OBSERVE_BENCH_SESSIONS"))
	if n <= 0 {
		n = 6
	}
	density := map[string]any{"sessions": n, "memoryLimit": os.Getenv("OPENBASE_SESSION_MEMORY")}
	for _, mode := range []string{"off", "on"} {
		body := `{"keepAlive":true}`
		if mode == "on" {
			body = `{"keepAlive":true,"browserSettings":{"wireTiming":true,"statsTimeline":true}}`
		}
		var ids []string
		var mib []float64
		for range n {
			b := f.create(t, f.key, body)
			ids = append(ids, b.ID)
			c := dial(t, b.ConnectURL)
			s := openPage(t, c)
			loadMS(t, c, s, site+"/page", 10)
			_ = c.CloseNow()
		}
		time.Sleep(5 * time.Second)
		for _, id := range ids {
			mib = append(mib, containerMiB(t, id))
		}
		for _, id := range ids {
			f.release(t, f.key, id)
		}
		total := 0.0
		for _, v := range mib {
			total += v
		}
		density[mode] = map[string]float64{"mibMean": total / float64(n), "mibP50": pct(mib, 0.5), "mibMax": pct(mib, 1), "sessionsPerGiB": 1024 / (total / float64(n))}
	}
	results["density"] = density
	raw, _ := json.MarshalIndent(results, "", "  ")
	t.Logf("%s", raw)
	if err := os.WriteFile(outPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
