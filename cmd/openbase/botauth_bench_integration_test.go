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

	"github.com/afterfault/openbase/internal/dockertest"

	"github.com/google/uuid"
)

// cacheSite serves /page (40 uncacheable subresources, for load time) and
// /cached (a no-store page whose 40 subresources are cacheable for an hour).
// hits counts requests for the cacheable subresources that reached it, so a
// reload's count is the HTTP cache's misses.
func cacheSite(t *testing.T, host string) (string, *atomic.Int64) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	hits := &atomic.Int64{}
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, prefix string) {
		var b strings.Builder
		b.WriteString("<title>bench</title><link rel=\"icon\" href=\"data:,\">")
		for i := range 20 {
			fmt.Fprintf(&b, `<link rel="stylesheet" href="/%s/%d.css"><script src="/%s/%d.js"></script>`, prefix, i, prefix, i)
		}
		for i := range 200 {
			fmt.Fprintf(&b, "<p>row %d %s</p>", i, strings.Repeat("text ", 20))
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(b.String()))
	}
	asset := func(w http.ResponseWriter, name string) {
		if strings.HasSuffix(name, ".css") {
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte("p{margin:2px}"))
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte("window.n=(window.n||0)+1"))
	}
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) { page(w, "s") })
	mux.HandleFunc("GET /cached", func(w http.ResponseWriter, _ *http.Request) { page(w, "c") })
	mux.HandleFunc("GET /s/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		asset(w, r.PathValue("name"))
	})
	mux.HandleFunc("GET /c/{name}", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		asset(w, r.PathValue("name"))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String(), hits
}

// TestBotAuthBench measures what Web Bot Auth signing costs a page load and
// whether it costs the HTTP cache: on the signed host, and on a host outside
// the scope. It runs only with OPENBASE_BOTAUTH_BENCH set to a file for its
// JSON results.
func TestBotAuthBench(t *testing.T) {
	outPath := os.Getenv("OPENBASE_BOTAUTH_BENCH")
	if outPath == "" {
		t.Skip("set OPENBASE_BOTAUTH_BENCH=FILE to run the Web Bot Auth benchmark")
	}
	network := "openbase-botauth-bench-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=botauth", network)
	// Registered before any setup that can fail, so the network never leaks.
	t.Cleanup(func() { dockertest.RemoveNetworks(t, network) })
	gwA := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	other := network + "-b"
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=botauth", other)
	t.Cleanup(func() { dockertest.RemoveNetworks(t, other) })
	gwB := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", other)
	siteA, hitsA := cacheSite(t, gwA)
	siteB, hitsB := cacheSite(t, gwB)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gwA+"/32,"+gwB+"/32")
	t.Setenv("OPENBASE_BOTAUTH_INSECURE_HTTP", "true") // the test sites have no TLS
	f := newStackOn(t, network)
	ctx := t.Context()
	f.json(ctx, "PUT", "/v1/x/botauth/settings", f.key, `{"signatureAgent":"https://agent.example/","scope":[`+strconv.Quote(gwA)+`]}`).expect(t, 200, nil)
	f.json(ctx, "POST", "/v1/x/botauth/keys", f.key, `{}`).expect(t, 201, nil)
	results := map[string]any{"image": os.Getenv("OPENBASE_TEST_BROWSER_IMAGE"), "goos": runtime.GOOS, "cpus": runtime.NumCPU(), "at": time.Now().UTC().Format(time.RFC3339)}
	if out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output(); err == nil {
		results["commit"] = strings.TrimSpace(string(out))
	}
	bodies := map[string]string{
		"off":       `{"keepAlive":true}`,
		"allowlist": `{"keepAlive":true,"browserSettings":{"botAuth":{"enabled":true}}}`,
		"all":       `{"keepAlive":true,"browserSettings":{"botAuth":{"enabled":true,"scope":"all"}}}`,
	}
	modes := []string{"off", "allowlist", "all"}
	// Modes alternate across rounds so drift on the shared host hits each alike.
	const loads = 15
	rounds, _ := strconv.Atoi(os.Getenv("OPENBASE_BOTAUTH_BENCH_ROUNDS"))
	if rounds <= 0 {
		rounds = 3
	}
	load := map[string]map[string][]float64{}
	cached := map[string]map[string][]float64{}
	for _, m := range modes {
		load[m], cached[m] = map[string][]float64{}, map[string][]float64{}
	}
	id := 100
	for range rounds {
		for _, mode := range modes {
			b := f.create(t, f.key, bodies[mode])
			c := dial(t, b.ConnectURL)
			s := openPage(t, c)
			for host, site := range map[string]string{"signedHost": siteA, "otherHost": siteB} {
				loadMS(t, c, s, site+"/page", id) // warm-up
				id += 2
				for i := range loads {
					load[mode][host] = append(load[mode][host], loadMS(t, c, s, site+"/page?"+strconv.Itoa(i), id))
					id += 2
				}
			}
			// Cache: the first visit fills it; the second should miss nothing.
			for host, v := range map[string]struct {
				site string
				hits *atomic.Int64
			}{"signedHost": {siteA, hitsA}, "otherHost": {siteB, hitsB}} {
				loadMS(t, c, s, v.site+"/cached", id)
				before := v.hits.Load()
				loadMS(t, c, s, v.site+"/cached", id+2)
				id += 4
				cached[mode][host] = append(cached[mode][host], float64(40-(v.hits.Load()-before)))
			}
			_ = c.CloseNow()
			f.release(t, f.key, b.ID)
		}
	}
	out := map[string]any{"rounds": rounds, "loadsPerHostPerSession": loads, "subresourcesPerPage": 40}
	for _, mode := range modes {
		row := map[string]float64{}
		for _, host := range []string{"signedHost", "otherHost"} {
			row[host+"LoadP50"] = pct(load[mode][host], 0.5)
			row[host+"LoadP95"] = pct(load[mode][host], 0.95)
			row[host+"CacheHitsMin"] = pct(cached[mode][host], 0)
			row[host+"CacheHitsMax"] = pct(cached[mode][host], 1)
		}
		out[mode] = row
	}
	results["botAuth"] = out
	raw, _ := json.MarshalIndent(results, "", "  ")
	t.Logf("%s", raw)
	if err := os.WriteFile(outPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
