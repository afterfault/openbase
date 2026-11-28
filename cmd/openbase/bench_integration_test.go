// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

// TestBenchmark measures session starts through the public API, as a client
// sees them: POST /v1/sessions until it answers with a running session, then
// the first CDP command over the returned connect URL. It is a measurement,
// not a check, and runs only when asked:
//
//	OPENBASE_BENCH        modal, docker or docker-warm (Docker with a warm pool of 2)
//	OPENBASE_BENCH_CASES  comma list of seq, burst, fork, restore (default seq)
//	OPENBASE_BENCH_N      sequential sessions (default 20)
//	OPENBASE_BENCH_BURST  concurrent sessions in the burst (default 90)
//	OPENBASE_BENCH_FORKS  forks from one checkpoint (default 20)
//	OPENBASE_BENCH_RESTORES single forks restored one at a time (default 10)
//	OPENBASE_BENCH_POOL   warm pool size for docker-warm (default 2)
//	OPENBASE_BENCH_GAP_MS pause between sequential sessions, so a warm pool refills (default 0)
//	OPENBASE_BENCH_OUT    JSON lines file the run's rows are appended to (default: test log only)
//
// The modal mode needs the variables of TestModalControlPlane.
func TestBenchmark(t *testing.T) {
	mode := os.Getenv("OPENBASE_BENCH")
	if mode == "" {
		t.Skip("benchmark skipped: OPENBASE_BENCH is not set (modal, docker or docker-warm)")
	}
	var f *stack
	switch mode {
	case "modal":
		for _, k := range []string{"MODAL_TOKEN_ID", "OPENBASE_TEST_MODAL_IMAGE", "OPENBASE_TEST_MODAL_INBOUND"} {
			if os.Getenv(k) == "" {
				t.Skipf("Modal benchmark skipped: %s is not set", k)
			}
		}
		f = newModalStack(t)
	case "docker":
		f = newStackOn(t, envOr("OPENBASE_SESSION_NETWORK", "openbase-sessions-modal-bench"))
	case "docker-warm":
		t.Setenv("OPENBASE_WARM_POOL_SIZE", envOr("OPENBASE_BENCH_POOL", "2"))
		f = newStackOn(t, envOr("OPENBASE_SESSION_NETWORK", "openbase-sessions-modal-bench"))
		time.Sleep(20 * time.Second) // let the pool fill
	default:
		t.Fatalf("OPENBASE_BENCH %q: want modal, docker or docker-warm", mode)
	}
	out := map[string]any{"mode": mode, "startedAt": time.Now().UTC()}
	for _, c := range strings.Split(envOr("OPENBASE_BENCH_CASES", "seq"), ",") {
		switch c {
		case "seq":
			out["seq"] = benchSeq(t, f, envInt(t, "OPENBASE_BENCH_N", 20))
		case "burst":
			out["burst"] = benchBurst(t, f, envInt(t, "OPENBASE_BENCH_BURST", 90))
		case "fork":
			out["fork"] = benchFork(t, f, envInt(t, "OPENBASE_BENCH_FORKS", 20))
		case "restore":
			out["restore"] = benchRestore(t, f, envInt(t, "OPENBASE_BENCH_RESTORES", 10))
		default:
			t.Fatalf("unknown case %q", c)
		}
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("results:\n%s", b)
	if p := os.Getenv("OPENBASE_BENCH_OUT"); p != "" {
		writeRows(t, p, mode, out)
	}
}

// writeRows writes the run as JSON lines in the format of bench/speed/runs:
// one env row saying what was measured (commit, image, resolver, session
// size), then one perf row per metric with every sample. The tables in
// docs/benchmarks.md are made from these rows by bench/modal/tables.ts.
func writeRows(t *testing.T, path, mode string, out map[string]any) {
	t.Helper()
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		b, err := exec.Command("git", args...).Output() // #nosec G204 -- fixed git arguments.
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(b))
	}
	run := time.Now().UTC().Format("2006-01-02T15-04-05Z")
	base := map[string]any{"run": run, "provider": "openbase-" + mode, "commit": git("rev-parse", "--short=12", "HEAD")}
	image := c.BrowserImage
	if mode == "modal" {
		image = c.Modal.Image
	} else if id, err := exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", image).Output(); err == nil { // #nosec G204 -- the configured image name.
		image += "@" + strings.TrimSpace(string(id))
	}
	var dns []string
	if b, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[0] == "nameserver" {
				dns = append(dns, f[1])
			}
		}
	}
	host, _ := os.Hostname()
	env := map[string]any{
		"kind": "env", "at": time.Now().UTC(),
		// A run from uncommitted code cannot be reproduced from its commit.
		"dirty":   git("status", "--porcelain", "--untracked-files=no") != "",
		"machine": map[string]any{"host": host, "os": goruntime.GOOS + "/" + goruntime.GOARCH, "cores": goruntime.NumCPU(), "go": goruntime.Version()},
		"image":   image, "nameservers": dns, "modalEnvironment": c.Modal.Environment,
		"session":     map[string]any{"cpus": float64(c.NanoCPUs) / 1e9, "memoryMiB": c.Memory >> 20},
		"concurrency": c.DefaultConcurrency,
	}
	rows := []map[string]any{env}
	metric := func(name string, xs []float64, extra map[string]any) {
		r := map[string]any{"kind": "perf", "metric": name, "unit": "s", "summary": quantiles(xs), "samples": xs}
		maps.Copy(r, extra)
		rows = append(rows, r)
	}
	for _, c := range []string{"seq", "burst", "restore"} {
		s, ok := out[c].(summary)
		if !ok {
			continue
		}
		var create, cdp []float64
		for _, x := range s.Samples {
			if x.Err == "" {
				create, cdp = append(create, x.Create), append(cdp, x.FirstCDP)
			}
		}
		extra := map[string]any{"n": s.N, "ok": s.OK, "errors": s.Errors}
		if s.Wall > 0 {
			extra["wall"] = s.Wall
		}
		metric(c+".create", create, extra)
		metric(c+".firstCdp", cdp, extra)
	}
	if f, ok := out["fork"].(forkResult); ok {
		metric("fork.checkpoint", []float64{f.Checkpoint}, nil)
		metric("fork.response", []float64{f.Response}, map[string]any{"n": f.Count, "ok": f.OK, "error": f.Error})
		metric("fork.allFirstCdp", []float64{f.AllFirstCDP}, map[string]any{"n": f.Count, "ok": f.OK})
		metric("fork.firstCdp", f.FirstCDPs, map[string]any{"n": f.Count, "ok": f.OK})
	}
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- the operator's output path.
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(fh)
	for _, r := range rows {
		maps.Copy(r, base)
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(t *testing.T, k string, def int) int {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		t.Fatalf("%s=%q", k, v)
	}
	return n
}

// sample is one session start, in seconds from the create request.
type sample struct {
	Create   float64 `json:"create"`
	FirstCDP float64 `json:"firstCdp"`
	Err      string  `json:"error,omitempty"`
}

type summary struct {
	N, OK            int
	Create, FirstCDP map[string]float64
	First            *sample `json:",omitempty"`
	Samples          []sample
	Wall             float64        `json:",omitempty"`
	Errors           map[string]int `json:",omitempty"`
}

func quantiles(xs []float64) map[string]float64 {
	if len(xs) == 0 {
		return nil
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	at := func(p float64) float64 { // nearest rank
		i := int(p*float64(len(s))+0.999999) - 1
		return s[max(0, min(i, len(s)-1))]
	}
	return map[string]float64{"p50": at(0.5), "p95": at(0.95), "p99": at(0.99), "min": s[0], "max": s[len(s)-1]}
}

func summarize(ss []sample) summary {
	sum := summary{N: len(ss), Samples: ss, Errors: map[string]int{}}
	var c, d []float64
	for _, s := range ss {
		if s.Err != "" {
			sum.Errors[s.Err]++
			continue
		}
		sum.OK++
		c, d = append(c, s.Create), append(d, s.FirstCDP)
	}
	sum.Create, sum.FirstCDP = quantiles(c), quantiles(d)
	return sum
}

// firstCDP sends Browser.getVersion over a fresh connection and waits for
// the answer.
func firstCDP(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, url, nil) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		if resp != nil && resp.Body != nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(b)))
		}
		return err
	}
	defer func() { _ = c.CloseNow() }()
	if err := wsjson.Write(ctx, c, map[string]any{"id": 1, "method": "Browser.getVersion"}); err != nil {
		return err
	}
	for {
		var m struct {
			ID    int
			Error *struct{ Message string }
		}
		if err := wsjson.Read(ctx, c, &m); err != nil {
			return err
		}
		if m.ID == 1 {
			if m.Error != nil {
				return fmt.Errorf("CDP error: %s", m.Error.Message)
			}
			return nil
		}
	}
}

// startOne creates a session (or takes the one fork made), measures it and
// releases it unless keep is set.
func startOne(ctx context.Context, f *stack, body string, keep bool) (sample, browser) {
	t0 := time.Now()
	r := f.json(ctx, "POST", "/v1/sessions", f.key, body)
	var b browser
	if r.err != nil {
		return sample{Err: "request: " + r.err.Error()}, b
	}
	if r.status != 201 || json.Unmarshal(r.data, &b) != nil || b.Status != store.Running {
		var e struct{ Message string }
		_ = json.Unmarshal(r.data, &e)
		return sample{Err: fmt.Sprintf("HTTP %d: %s", r.status, e.Message)}, b
	}
	s := sample{Create: time.Since(t0).Seconds()}
	if err := firstCDP(ctx, b.ConnectURL); err != nil {
		s.Err = "first CDP: " + err.Error()
	} else {
		s.FirstCDP = time.Since(t0).Seconds()
	}
	if !keep {
		f.json(context.WithoutCancel(ctx), "POST", "/v1/sessions/"+b.ID, f.key, `{"status":"REQUEST_RELEASE"}`)
	}
	return s, b
}

func benchSeq(t *testing.T, f *stack, n int) summary {
	ss := make([]sample, n)
	gap := time.Duration(envInt(t, "OPENBASE_BENCH_GAP_MS", 0)) * time.Millisecond
	for i := range ss {
		if i > 0 {
			time.Sleep(gap)
		}
		ss[i], _ = startOne(t.Context(), f, "{}", false)
		t.Logf("seq %d: %+v", i, ss[i])
	}
	sum := summarize(ss)
	sum.First = &ss[0]
	return sum
}

func benchBurst(t *testing.T, f *stack, n int) summary {
	ss := make([]sample, n)
	var wg sync.WaitGroup
	t0 := time.Now()
	gate := make(chan struct{})
	for i := range ss {
		wg.Go(func() {
			<-gate
			ss[i], _ = startOne(t.Context(), f, `{"keepAlive":true}`, false)
		})
	}
	close(gate)
	wg.Wait()
	sum := summarize(ss)
	sum.Wall = time.Since(t0).Seconds()
	t.Logf("burst %d: ok %d, errors %v, wall %.1fs", n, sum.OK, sum.Errors, sum.Wall)
	return sum
}

// checkpointSource starts a session, gives its page some state and
// checkpoints it.
func checkpointSource(t *testing.T, f *stack) (string, float64) {
	src := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"recordSession":false}}`)
	c := dial(t, src.ConnectURL)
	page := attachPage(t, c, "https://example.com/")
	evalString(t, c, page, `window.counter = 41; localStorage.setItem("fork", "kept"); "ok"`)
	_ = c.Close(websocket.StatusNormalClosure, "")
	var ck struct{ ID string }
	t0 := time.Now()
	f.json(t.Context(), "POST", "/v1/x/sessions/"+src.ID+"/checkpoint", f.key, "").expect(t, 201, &ck)
	return ck.ID, time.Since(t0).Seconds()
}

type forkResult struct {
	Checkpoint float64 `json:"checkpointSeconds"`
	Count, OK  int
	// Response is POST .../fork until it answers with the running forks;
	// AllFirstCDP adds a CDP command answered by every fork.
	Response, AllFirstCDP float64
	FirstCDP              map[string]float64
	FirstCDPs             []float64
	Error                 string `json:",omitempty"`
}

func benchFork(t *testing.T, f *stack, n int) forkResult {
	ck, took := checkpointSource(t, f)
	res := forkResult{Checkpoint: took, Count: n}
	t0 := time.Now()
	r := f.json(t.Context(), "POST", "/v1/x/checkpoints/"+ck+"/fork", f.key, fmt.Sprintf(`{"count":%d}`, n))
	res.Response = time.Since(t0).Seconds()
	var out struct {
		Sessions []browser
		Error    string
	}
	_ = json.Unmarshal(r.data, &out)
	res.OK, res.Error = len(out.Sessions), out.Error
	if r.status != 201 {
		t.Errorf("fork-%d: HTTP %d %s", n, r.status, r.data)
	}
	cdps := make([]float64, len(out.Sessions))
	var wg sync.WaitGroup
	for i, b := range out.Sessions {
		wg.Go(func() {
			if err := firstCDP(t.Context(), b.ConnectURL); err != nil {
				t.Errorf("fork %d: %v", i, err)
			}
			cdps[i] = time.Since(t0).Seconds()
		})
	}
	wg.Wait()
	res.AllFirstCDP = time.Since(t0).Seconds()
	res.FirstCDP, res.FirstCDPs = quantiles(cdps), cdps
	for _, b := range out.Sessions {
		f.json(context.WithoutCancel(t.Context()), "POST", "/v1/sessions/"+b.ID, f.key, `{"status":"REQUEST_RELEASE"}`)
	}
	t.Logf("fork-%d: %+v", n, res)
	return res
}

// benchRestore starts n single forks of one checkpoint, one at a time, to
// compare a memory restore with a fresh start (the seq case).
func benchRestore(t *testing.T, f *stack, n int) summary {
	ck, _ := checkpointSource(t, f)
	ss := make([]sample, n)
	for i := range ss {
		t0 := time.Now()
		r := f.json(t.Context(), "POST", "/v1/x/checkpoints/"+ck+"/fork", f.key, `{"count":1}`)
		var out struct{ Sessions []browser }
		if r.status != 201 || json.Unmarshal(r.data, &out) != nil || len(out.Sessions) != 1 {
			ss[i] = sample{Err: fmt.Sprintf("HTTP %d", r.status)}
			continue
		}
		ss[i].Create = time.Since(t0).Seconds()
		if err := firstCDP(t.Context(), out.Sessions[0].ConnectURL); err != nil {
			ss[i].Err = "first CDP: " + err.Error()
		} else {
			ss[i].FirstCDP = time.Since(t0).Seconds()
		}
		f.json(context.WithoutCancel(t.Context()), "POST", "/v1/sessions/"+out.Sessions[0].ID, f.key, `{"status":"REQUEST_RELEASE"}`)
		t.Logf("restore %d: %+v", i, ss[i])
	}
	return summarize(ss)
}
