// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration && gate

package main

// The production gate (docs/slo.md, .github/workflows/prod-gate.yml): each
// TestGate* job measures one group of objectives against a real stack and
// fails, naming the threshold, when a measurement misses it. Every line a
// missed threshold prints starts with "GATE FAIL <check>", which
// scripts/gate-mutations.sh looks for.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/dockertest"
	"github.com/afterfault/openbase/internal/store"
)

// The objectives in docs/slo.md.
const (
	sloAvailability  = 0.999
	sloCreateSuccess = 0.995
	sloWarmP99       = 250 * time.Millisecond
	sloColdP99       = 3 * time.Second
	sloAdoptionSlack = time.Second
	soakRSSDrift     = 0.05
	pgRestartSlack   = 5 * time.Second
)

type gateCheck struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Limit float64 `json:"limit"`
	Unit  string  `json:"unit"`
	Pass  bool    `json:"pass"`
}

// gateReport is one job's measurements. It is written, pass or fail, to
// $OPENBASE_GATE_OUT/<job>.json and as a table to $GITHUB_STEP_SUMMARY.
type gateReport struct {
	mu      sync.Mutex
	Job     string         `json:"job"`
	Metrics map[string]any `json:"metrics"`
	Checks  []gateCheck    `json:"checks"`
}

func newGateReport(t *testing.T, job string) *gateReport {
	r := &gateReport{Job: job, Metrics: map[string]any{}}
	t.Cleanup(func() { r.write(t) })
	return r
}

func (r *gateReport) metric(k string, v any) {
	r.mu.Lock()
	r.Metrics[k] = v
	r.mu.Unlock()
}

// atMost checks value <= limit; atLeast checks value >= limit.
func (r *gateReport) atMost(t *testing.T, name string, value, limit float64, unit string) {
	t.Helper()
	r.check(t, name, value, limit, unit, value <= limit, "<=")
}

func (r *gateReport) atLeast(t *testing.T, name string, value, limit float64, unit string) {
	t.Helper()
	r.check(t, name, value, limit, unit, value >= limit, ">=")
}

func (r *gateReport) check(t *testing.T, name string, value, limit float64, unit string, pass bool, op string) {
	t.Helper()
	r.mu.Lock()
	r.Checks = append(r.Checks, gateCheck{Name: name, Value: value, Limit: limit, Unit: unit, Pass: pass})
	r.mu.Unlock()
	if pass {
		t.Logf("GATE PASS %s: %g%s (limit %s %g%s)", name, value, unit, op, limit, unit)
	} else {
		t.Errorf("GATE FAIL %s: %g%s (limit %s %g%s)", name, value, unit, op, limit, unit)
	}
}

func (r *gateReport) write(t *testing.T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if dir := os.Getenv("OPENBASE_GATE_OUT"); dir != "" {
		data, _ := json.MarshalIndent(r, "", "  ")
		if err := os.MkdirAll(dir, 0o750); err == nil {
			_ = os.WriteFile(filepath.Join(dir, r.Job+".json"), append(data, '\n'), 0o600)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "### Gate: %s\n\n| Check | Value | Limit | |\n| --- | --- | --- | --- |\n", r.Job)
	for _, c := range r.Checks {
		mark := "pass"
		if !c.Pass {
			mark = "FAIL"
		}
		fmt.Fprintf(&b, "| %s | %g%s | %g%s | %s |\n", c.Name, c.Value, c.Unit, c.Limit, c.Unit, mark)
	}
	keys := make([]string, 0, len(r.Metrics))
	for k := range r.Metrics {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	b.WriteString("\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "- %s: %v\n", k, r.Metrics[k])
	}
	t.Log("\n" + b.String())
	if p := os.Getenv("GITHUB_STEP_SUMMARY"); p != "" {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600); err == nil {
			_, _ = f.WriteString(b.String() + "\n")
			_ = f.Close()
		}
	}
}

func gateInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

func gateDuration(k string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(k)); err == nil && d > 0 {
		return d
	}
	return def
}

// p99 is the nearest-rank 99th percentile.
func p99(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := slices.Clone(d)
	slices.Sort(s)
	return s[int(math.Ceil(0.99*float64(len(s))))-1]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// probe sends an API request to base every interval until stopped and
// counts the answers that are 5xx or never came.
type probe struct {
	total, bad atomic.Int64
	mu         sync.Mutex
	failures   []time.Time
	stop       func()
}

func startProbe(t *testing.T, f *stack, key string, every time.Duration) *probe {
	p := &probe{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			c, cancelReq := context.WithTimeout(ctx, 5*time.Second)
			r := f.json(c, "GET", "/v1/sessions?status=RUNNING", key, "")
			cancelReq()
			if ctx.Err() != nil {
				return
			}
			p.total.Add(1)
			if r.err != nil || r.status >= 500 {
				p.bad.Add(1)
				p.mu.Lock()
				p.failures = append(p.failures, time.Now())
				p.mu.Unlock()
			}
		}
	}()
	p.stop = func() { cancel(); <-done }
	t.Cleanup(p.stop)
	return p
}

func (p *probe) failed() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.failures)
}

// timedCreate creates a session and reports how long the API took to answer
// RUNNING, the start path, and whether it was refused at admission (429).
func timedCreate(ctx context.Context, f *stack, key, body string) (id string, took time.Duration, status int, err error) {
	began := time.Now()
	r := f.json(ctx, "POST", "/v1/sessions", key, body)
	took = time.Since(began)
	if r.err != nil {
		return "", took, 0, r.err
	}
	if r.status != 201 {
		return "", took, r.status, fmt.Errorf("HTTP %d: %s", r.status, strings.TrimSpace(string(r.data)))
	}
	var b browser
	if err := json.Unmarshal(r.data, &b); err != nil || b.Status != store.Running {
		return "", took, r.status, fmt.Errorf("create answered %s: %s", b.Status, r.data)
	}
	return b.ID, took, r.status, nil
}

// releaseEnds releases a session and waits up to ten seconds for it to leave
// the live states, so a release that answers but never ends the session is
// caught even on a stack with room to spare.
func releaseEnds(ctx context.Context, f *stack, key, id string) error {
	if err := releaseSession(ctx, f, key, id); err != nil {
		return err
	}
	status := ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		r := f.json(ctx, "GET", "/v1/sessions/"+id, key, "")
		var b browser
		if r.err == nil && r.status == 200 && json.Unmarshal(r.data, &b) == nil {
			if status = b.Status; status != string(store.Pending) && status != string(store.Running) {
				return nil
			}
		}
	}
	return fmt.Errorf("still %s 10 s after its release", status)
}

func releaseSession(ctx context.Context, f *stack, key, id string) error {
	r := f.json(ctx, "POST", "/v1/sessions/"+id, key, `{"status":"REQUEST_RELEASE"}`)
	if r.err != nil {
		return r.err
	}
	if r.status != 200 {
		return fmt.Errorf("release: HTTP %d", r.status)
	}
	return nil
}

func (f *stack) readyWarmCount(t *testing.T) int {
	var n int
	f.pg(t, func(c *pgx.Conn) error {
		return c.QueryRow(t.Context(), "SELECT count(*) FROM warm_sandboxes WHERE state='ready'").Scan(&n)
	})
	return n
}

func (f *stack) pg(t *testing.T, fn func(*pgx.Conn) error) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background()) //nolint:errcheck // test connection
	if err := fn(conn); err != nil {
		t.Fatal(err)
	}
}

// TestGateSLO measures create success, warm and cold create latency and API
// availability. Cold creates run against a stack with no pool, warm ones
// against a pool of two, one at a time with a ready pooled browser waiting.
func TestGateSLO(t *testing.T) {
	n := gateInt("OPENBASE_GATE_SLO_CREATES", 30)
	rep := newGateReport(t, "slo")
	t.Setenv("OPENBASE_REPLICA_LEASE", "2s")
	t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", "10")
	var (
		admitted, refused, created int
		notEnded                   int
		warm, cold                 []time.Duration
		total, bad                 int64
	)
	for _, pool := range []string{"0", "2"} {
		t.Run("pool "+pool, func(t *testing.T) {
			if pool == "0" {
				t.Setenv("OPENBASE_WARM_POOL_SIZE", "0")
			} else {
				t.Setenv("OPENBASE_WARM_POOLS", "default:size="+pool)
			}
			f := newStack(t)
			p := startProbe(t, f, f.key, 250*time.Millisecond)
			for i := range n {
				if pool != "0" {
					waitFor(t, "a ready pooled browser", 2*time.Minute, func() bool { return f.readyWarmCount(t) > 0 })
				}
				id, took, status, err := timedCreate(t.Context(), f, f.key, "{}")
				total++
				if status >= 500 || status == 0 {
					bad++
				}
				if status == 429 {
					// This stack is never at capacity: a refusal is a
					// failed create (a cap counted wrong).
					refused++
					t.Logf("create %d refused (429) after %s: %v", i, took, err)
					continue
				}
				admitted++
				if err != nil {
					t.Logf("create %d failed after %s: %v", i, took, err)
					continue
				}
				created++
				path := f.extraOf(t, f.key, id).StartPath
				switch {
				case path == "warm":
					warm = append(warm, took)
				case pool == "0":
					cold = append(cold, took)
				default:
					t.Logf("create %d took the %s path with a ready pooled browser", i, path)
					cold = append(cold, took)
				}
				if err := releaseEnds(t.Context(), f, f.key, id); err != nil {
					// A session that outlives its release holds capacity
					// for good: count the create as failed.
					notEnded++
					t.Logf("release %s: %v", id, err)
				}
			}
			p.stop()
			total += p.total.Load()
			bad += p.bad.Load()
		})
	}
	rep.metric("creates_admitted", admitted)
	rep.metric("creates_refused", refused)
	rep.metric("creates_running", created)
	rep.metric("releases_not_ended", notEnded)
	rep.metric("warm_creates", len(warm))
	rep.metric("cold_creates", len(cold))
	rep.metric("api_requests", total)
	rep.metric("api_5xx_or_unanswered", bad)
	if len(warm) > 0 {
		s := slices.Clone(warm)
		slices.Sort(s)
		rep.metric("warm_p50_ms", ms(s[len(s)/2]))
	}
	if len(cold) > 0 {
		s := slices.Clone(cold)
		slices.Sort(s)
		rep.metric("cold_p50_ms", ms(s[len(s)/2]))
	}
	success := 0.0
	if admitted+refused > 0 {
		success = float64(created-notEnded) / float64(admitted+refused)
	}
	rep.atLeast(t, "create_success", success, sloCreateSuccess, "")
	if len(warm) == 0 {
		rep.atLeast(t, "warm_creates", 0, 1, "")
	} else {
		rep.atMost(t, "warm_p99", ms(p99(warm)), ms(sloWarmP99), "ms")
	}
	if len(cold) == 0 {
		rep.atLeast(t, "cold_creates", 0, 1, "")
	} else {
		rep.atMost(t, "cold_p99", ms(p99(cold)), ms(sloColdP99), "ms")
	}
	avail := 0.0
	if total > 0 {
		avail = 1 - float64(bad)/float64(total)
	}
	rep.atLeast(t, "availability", avail, sloAvailability, "")
}

// residentBytes is this process's resident set after a full collection; the
// in-process control plane lives in it.
func residentBytes(t *testing.T) int64 {
	runtime.GC()
	debug.FreeOSMemory()
	f, err := os.Open("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // read-only
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
			return kb * 1024
		}
	}
	t.Fatal("no VmRSS in /proc/self/status")
	return 0
}

func median(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return s[len(s)/2]
}

// leftovers counts what a quiet deployment should not have: live sessions,
// containers on the session network that no pool row accounts for, and pool
// rows that are claimed or whose sandbox is gone.
func (f *stack) leftovers(t *testing.T) (live, containers, rows, starting int) {
	var leaked []string
	defer func() {
		if len(leaked) > 0 {
			t.Logf("containers no pool row accounts for (first %d): %s", min(len(leaked), 5), strings.Join(leaked[:min(len(leaked), 5)], "; "))
		}
	}()
	f.pg(t, func(c *pgx.Conn) error {
		return c.QueryRow(t.Context(), "SELECT count(*) FROM sessions WHERE status IN ('PENDING','RUNNING')").Scan(&live)
	})
	type warmRow struct{ id, runtime, state string }
	var warm []warmRow
	f.pg(t, func(c *pgx.Conn) error {
		rs, err := c.Query(t.Context(), "SELECT id,runtime_id,state FROM warm_sandboxes")
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var w warmRow
			if err := rs.Scan(&w.id, &w.runtime, &w.state); err != nil {
				return err
			}
			warm = append(warm, w)
		}
		return rs.Err()
	})
	out := command(t, "ps", "-a", "--no-trunc", "--filter", "label=openbase.network="+f.network, "--format", "{{.ID}} {{.Names}} {{.State}} {{.CreatedAt}}")
	seen := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		id, name := fields[0], fields[1]
		accounted := false
		for _, w := range warm {
			if w.runtime != "" && (w.runtime == id || w.runtime == name || strings.HasPrefix(id, w.runtime)) || strings.Contains(name, w.id) {
				accounted, seen[w.id] = true, true
			}
		}
		if !accounted {
			containers++
			leaked = append(leaked, strings.Join(fields[1:], " "))
		}
	}
	for _, w := range warm {
		switch {
		case w.state == "starting":
			starting++
		case w.state == "claimed" || !seen[w.id]:
			rows++
		}
	}
	return live, containers, rows, starting
}

// TestGateSoak churns sessions for OPENBASE_GATE_SOAK_DURATION: each of
// OPENBASE_GATE_SOAK_SESSIONS workers creates a session, drives a page over
// CDP and releases it, again and again. Afterwards nothing may be left over,
// and the control plane's resident memory may not have grown more than 5%
// from the start of the run (after warm-up) to its end.
func TestGateSoak(t *testing.T) {
	dur := gateDuration("OPENBASE_GATE_SOAK_DURATION", 3*time.Minute)
	workers := gateInt("OPENBASE_GATE_SOAK_SESSIONS", 20)
	rep := newGateReport(t, "soak")
	t.Setenv("OPENBASE_WARM_POOL_SIZE", "2")
	t.Setenv("OPENBASE_REPLICA_LEASE", "2s")
	t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", strconv.Itoa(workers+4))
	t.Setenv("OPENBASE_TEST_SESSION_START_TIMEOUT", "120s")
	f := newStack(t)
	began := time.Now()
	deadline := began.Add(dur)

	type sample struct {
		at  time.Duration
		rss int64
	}
	var (
		samples          []sample
		cycles, failures atomic.Int64
		wg               sync.WaitGroup
	)
	every := max(dur/60, 2*time.Second)
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		profiled := 0
		for time.Now().Before(deadline) {
			at := time.Since(began)
			samples = append(samples, sample{at, residentBytes(t)})
			// OPENBASE_GATE_HEAP_PROFILES names a directory for heap
			// profiles at the start window and near the end, to diff.
			if dir := os.Getenv("OPENBASE_GATE_HEAP_PROFILES"); dir != "" && (profiled == 0 && at >= dur/5 || profiled == 1 && at >= dur*9/10) {
				if f, err := os.Create(filepath.Join(dir, fmt.Sprintf("heap-%d.pprof", profiled))); err == nil {
					_ = pprof.Lookup("heap").WriteTo(f, 0)
					_ = f.Close()
				}
				profiled++
			}
			select {
			case <-t.Context().Done():
				return
			case <-time.After(every):
			}
		}
	}()
	for w := range workers {
		wg.Go(func() {
			for time.Now().Before(deadline) && t.Context().Err() == nil {
				if err := soakCycle(t.Context(), f, w); err != nil {
					failures.Add(1)
					t.Logf("worker %d: %v", w, err)
					time.Sleep(time.Second)
					continue
				}
				cycles.Add(1)
			}
		})
	}
	wg.Wait()
	<-sampled
	rep.metric("duration", dur.String())
	rep.metric("workers", workers)
	rep.metric("cycles", cycles.Load())
	rep.metric("failed_cycles", failures.Load())

	// Teardown is asynchronous to release; give it and the pool time to
	// settle, then count what is left.
	var live, containers, rows, starting int
	settle := time.Now().Add(2 * time.Minute)
	for stable := 0; stable < 2 && time.Now().Before(settle); {
		live, containers, rows, starting = f.leftovers(t)
		t.Logf("after the run: %d live sessions, %d unaccounted containers, %d leaked pool rows, %d starting", live, containers, rows, starting)
		if live+containers+rows+starting == 0 {
			stable++
		} else {
			stable = 0
		}
		time.Sleep(2 * time.Second)
	}
	rep.metric("pool_rows_starting_at_end", starting)
	rep.atMost(t, "leaked_containers", float64(containers), 0, "")
	rep.atMost(t, "leaked_pool_rows", float64(rows), 0, "")
	rep.atMost(t, "live_sessions_left", float64(live), 0, "")
	total := cycles.Load() + failures.Load()
	rate := 0.0
	if total > 0 {
		rate = float64(cycles.Load()) / float64(total)
	}
	rep.atLeast(t, "cycle_success", rate, sloCreateSuccess, "")

	var early, late []int64
	for _, s := range samples {
		switch {
		case s.at >= dur/10 && s.at < dur/4:
			early = append(early, s.rss)
		case s.at >= dur*85/100:
			late = append(late, s.rss)
		}
	}
	base, end := median(early), median(late)
	rep.metric("rss_samples", len(samples))
	rep.metric("rss_start_mib", float64(base)/(1<<20))
	rep.metric("rss_end_mib", float64(end)/(1<<20))
	if base == 0 || end == 0 {
		t.Errorf("GATE FAIL rss_drift: too few samples (%d) for a %s run", len(samples), dur)
		return
	}
	rep.atMost(t, "rss_drift", math.Round(float64(end-base)/float64(base)*10000)/100, soakRSSDrift*100, "%")
}

// soakCycle is one session's life: create, open a page over CDP, run a
// script on it, release.
func soakCycle(ctx context.Context, f *stack, w int) error {
	// A create or page that never answers is a failed cycle, not a hung run.
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	id, _, _, err := timedCreate(ctx, f, f.key, "{}")
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	defer func() {
		rel, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = releaseSession(rel, f, f.key, id)
	}()
	var b browser
	r := f.json(ctx, "GET", "/v1/sessions/"+id, f.key, "")
	if r.err != nil || r.status != 200 || json.Unmarshal(r.data, &b) != nil {
		return fmt.Errorf("get %s: HTTP %d %v", id, r.status, r.err)
	}
	if err := cdpCycle(ctx, b.ConnectURL, w); err != nil {
		return fmt.Errorf("session %s: %w", id, err)
	}
	return releaseSession(ctx, f, f.key, id)
}

func cdpCycle(ctx context.Context, connect string, w int) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, connect, nil)
	if err != nil {
		return err
	}
	defer c.CloseNow() //nolint:errcheck // closing anyway
	c.SetReadLimit(64 << 20)
	next := 0
	call := func(method string, params any, session string, dst any) error {
		next++
		msg := map[string]any{"id": next, "method": method, "params": params}
		if session != "" {
			msg["sessionId"] = session
		}
		data, _ := json.Marshal(msg)
		if err := c.Write(ctx, websocket.MessageText, data); err != nil {
			return err
		}
		for {
			_, raw, err := c.Read(ctx)
			if err != nil {
				return err
			}
			var resp struct {
				ID     int
				Result json.RawMessage
				Error  *struct{ Message string }
			}
			if json.Unmarshal(raw, &resp) != nil || resp.ID != next {
				continue
			}
			if resp.Error != nil {
				return fmt.Errorf("%s: %s", method, resp.Error.Message)
			}
			if dst != nil {
				return json.Unmarshal(resp.Result, dst)
			}
			return nil
		}
	}
	var target struct{ TargetID string }
	if err := call("Target.createTarget", map[string]any{"url": fmt.Sprintf("data:text/html,<title>soak %d</title><p>%d</p>", w, w)}, "", &target); err != nil {
		return err
	}
	var attached struct{ SessionID string }
	if err := call("Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, "", &attached); err != nil {
		return err
	}
	// The new target may still be loading its page: wait for its title.
	want := fmt.Sprintf("soak %d", w)
	var out struct{ Result struct{ Value string } }
	for range 100 {
		if err := call("Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true}, attached.SessionID, &out); err != nil {
			return err
		}
		if out.Result.Value == want {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("page title %q, want %q", out.Result.Value, want)
}

// durablePostgres is storetest.Postgres on a fixed host port and a real
// data directory, so the chaos job can restart it and the stack reconnects
// to the same database.
func durablePostgres(t *testing.T) (db *store.Store, dsn string, restart func() time.Duration) {
	t.Helper()
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	name := "openbase-a-pg-gate-" + uuid.NewString()[:8]
	dockerSlow(t, "run", "--detach", "--rm", "--name", name, "-p", fmt.Sprintf("127.0.0.1:%d:5432", port),
		"-e", "POSTGRES_HOST_AUTH_METHOD=trust", "postgres:17")
	t.Cleanup(func() { dockertest.RemoveContainers(t, name) })
	dsn = fmt.Sprintf("postgres://postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
	db, err = store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	waitFor(t, "Postgres", 60*time.Second, func() bool { return db.Ping(t.Context()) == nil })
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	restart = func() time.Duration {
		began := time.Now()
		dockerSlow(t, "restart", "--time", "5", name)
		waitFor(t, "Postgres after the restart", 60*time.Second, func() bool { return db.Ping(t.Context()) == nil })
		return time.Since(began)
	}
	return db, dsn, restart
}

// dockerSlow is command without its 25 s limit: on a busy host starting a
// database container can take longer.
func dockerSlow(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
}

// pgProxy forwards TCP to Postgres until cut: then it drops every
// connection and holds new ones open without an answer, as a network
// partition does.
type pgProxy struct {
	addr  string
	mu    sync.Mutex
	cutAt bool
	conns []net.Conn
}

func newPGProxy(t *testing.T, target string) *pgProxy {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &pgProxy{addr: ln.Addr().String()}
	t.Cleanup(func() { _ = ln.Close(); p.cut() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.conns = append(p.conns, c)
			cut := p.cutAt
			p.mu.Unlock()
			if cut {
				continue // held, never answered
			}
			go func() {
				d := net.Dialer{Timeout: 5 * time.Second}
				up, err := d.Dial("tcp", target)
				if err != nil {
					_ = c.Close()
					return
				}
				p.mu.Lock()
				p.conns = append(p.conns, up)
				p.mu.Unlock()
				go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
				_, _ = io.Copy(c, up)
				_ = c.Close()
			}()
		}
	}()
	return p
}

func (p *pgProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutAt = true
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

// adoption waits for replica to own session id and returns how long after
// from's last heartbeat that happened, both by the database's clock.
func (f *stack) adoption(t *testing.T, id, from, to string, wait time.Duration) (time.Duration, bool) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background()) //nolint:errcheck // test connection
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		var owner string
		var since float64
		err := conn.QueryRow(t.Context(), `SELECT coalesce(s.owner,''), extract(epoch FROM clock_timestamp()-r.heartbeat_at)
			FROM sessions s, control_replicas r WHERE s.id=$1 AND r.id=$2`, id, from).Scan(&owner, &since)
		if err != nil {
			t.Fatal(err)
		}
		if owner == to {
			return time.Duration(since * float64(time.Second)), true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return 0, false
}

// alive reports whether session id is RUNNING and its browser answers CDP
// through f.
func (f *stack) alive(t *testing.T, id string) bool {
	t.Helper()
	var b browser
	r := f.json(t.Context(), "GET", "/v1/sessions/"+id, f.key, "")
	if r.err != nil || r.status != 200 || json.Unmarshal(r.data, &b) != nil || b.Status != store.Running {
		t.Logf("session %s: HTTP %d %s", id, r.status, r.data)
		return false
	}
	if err := cdpCycle(t.Context(), b.ConnectURL, 0); err != nil {
		t.Logf("session %s: %v", id, err)
		return false
	}
	return true
}

func boolNum(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// TestGateChaos runs three failures against two replicas sharing one
// Postgres: a replica killed with SIGKILL, a replica cut off from Postgres,
// and Postgres restarted. Each time the sessions survive, the survivor adopts
// the lost replica's sessions within lease + 1 s and answers every request,
// and after the Postgres restart the API is back within the restart + 5 s.
func TestGateChaos(t *testing.T) {
	const lease = 3 * time.Second
	rep := newGateReport(t, "chaos")
	t.Setenv("OPENBASE_REPLICA_LEASE", lease.String())
	t.Setenv("OPENBASE_REPLICA_ID", "replica-a")
	t.Setenv("OPENBASE_TEST_SESSION_START_TIMEOUT", "120s")
	db, dsn, restart := durablePostgres(t)
	prev := stackPostgres
	stackPostgres = func(*testing.T) (*store.Store, string) { return db, dsn }
	t.Cleanup(func() { stackPostgres = prev })
	a := newStackOn(t, "openbase-chaos-"+uuid.NewString()[:8])
	appDSN := os.Getenv("OPENBASE_DATABASE_URL")

	t.Run("replica killed", func(t *testing.T) {
		b, kill := processReplica(t, a, "replica-b")
		s := b.create(t, a.key, "{}")
		p := startProbe(t, a, a.key, 100*time.Millisecond)
		kill()
		took, ok := a.adoption(t, s.ID, "replica-b", "replica-a", 30*time.Second)
		p.stop()
		rep.metric("kill_adoption_ms", ms(took))
		rep.atMost(t, "kill_adopted", boolNum(!ok), 0, "")
		if ok {
			rep.atMost(t, "kill_adoption", ms(took), ms(lease+sloAdoptionSlack), "ms")
		}
		rep.metric("kill_probe_requests", p.total.Load())
		rep.atMost(t, "kill_survivor_5xx", float64(p.bad.Load()), 0, "")
		rep.atMost(t, "kill_sessions_lost", boolNum(!a.alive(t, s.ID)), 0, "")
		a.release(t, a.key, s.ID)
	})

	t.Run("replica partitioned from Postgres", func(t *testing.T) {
		px := newPGProxy(t, strings.TrimPrefix(strings.Split(dsn, "/")[2], "postgres@"))
		cutDSN := strings.Replace(appDSN, strings.Split(strings.Split(appDSN, "@")[1], "/")[0], px.addr, 1)
		pgHost := strings.TrimPrefix(strings.Split(dsn, "/")[2], "postgres@")
		c, _ := processReplica(t, a, "replica-c", "OPENBASE_DATABASE_URL="+cutDSN,
			"OPENBASE_DATABASE_MIGRATE_URL="+strings.Replace(dsn, pgHost, px.addr, 1))
		s := c.create(t, a.key, "{}")
		p := startProbe(t, a, a.key, 100*time.Millisecond)
		px.cut()
		took, ok := a.adoption(t, s.ID, "replica-c", "replica-a", 30*time.Second)
		p.stop()
		rep.metric("partition_adoption_ms", ms(took))
		rep.atMost(t, "partition_adopted", boolNum(!ok), 0, "")
		if ok {
			rep.atMost(t, "partition_adoption", ms(took), ms(lease+sloAdoptionSlack), "ms")
		}
		rep.metric("partition_probe_requests", p.total.Load())
		rep.atMost(t, "partition_survivor_5xx", float64(p.bad.Load()), 0, "")
		rep.atMost(t, "partition_sessions_lost", boolNum(!a.alive(t, s.ID)), 0, "")
		a.release(t, a.key, s.ID)
	})

	t.Run("Postgres restarted", func(t *testing.T) {
		s := a.create(t, a.key, "{}")
		p := startProbe(t, a, a.key, 100*time.Millisecond)
		began := time.Now()
		down := restart()
		// Requests may fail while Postgres is down; they must succeed again
		// within the restart plus the allowance.
		var back time.Duration
		recovered := false
		for time.Since(began) < down+pgRestartSlack+10*time.Second {
			r := a.json(t.Context(), "GET", "/v1/sessions?status=RUNNING", a.key, "")
			if r.err == nil && r.status == 200 {
				back, recovered = time.Since(began), true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(2 * time.Second)
		p.stop()
		var lastFail time.Duration
		for _, at := range p.failed() {
			lastFail = max(lastFail, at.Sub(began))
		}
		rep.metric("pg_restart_ms", ms(down))
		rep.metric("pg_api_back_ms", ms(back))
		rep.metric("pg_probe_failures", p.bad.Load())
		rep.metric("pg_last_failure_ms", ms(lastFail))
		rep.atMost(t, "pg_api_recovered", boolNum(!recovered), 0, "")
		rep.atMost(t, "pg_error_window", ms(lastFail), ms(down+pgRestartSlack), "ms")
		id, _, status, err := timedCreate(t.Context(), a, a.key, "{}")
		if err != nil {
			t.Logf("create after the restart: HTTP %d %v", status, err)
		}
		rep.atMost(t, "pg_create_after_restart_failed", boolNum(err != nil), 0, "")
		if err == nil {
			a.release(t, a.key, id)
		}
		waitFor(t, "the session re-adopted after the restart", 30*time.Second, func() bool {
			var owner string
			a.pg(t, func(c *pgx.Conn) error {
				return c.QueryRow(t.Context(), "SELECT coalesce(owner,'') FROM sessions WHERE id=$1", s.ID).Scan(&owner)
			})
			return owner == "replica-a"
		})
		rep.atMost(t, "pg_sessions_lost", boolNum(!a.alive(t, s.ID)), 0, "")
		a.release(t, a.key, s.ID)
	})
}
