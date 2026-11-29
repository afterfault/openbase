// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/dockertest"
	"github.com/afterfault/openbase/internal/secret"
	"github.com/afterfault/openbase/internal/verify"
)

// verifyStack starts a stack whose sessions reach verifySite, with a warm
// pool of warm sessions (0: none) that it waits for.
func verifyStack(t *testing.T, concurrency, warm int) (*stack, string, string) {
	t.Helper()
	if warm > 0 {
		t.Setenv("OPENBASE_WARM_POOL_SIZE", strconv.Itoa(warm))
		t.Setenv("OPENBASE_WARM_POOL_PARALLEL", strconv.Itoa(max(warm/2, 2)))
	}
	network := "openbase-verify-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=verify", network)
	t.Cleanup(func() {
		sweepSessions(t, network, true)
		dockertest.RemoveNetworks(t, network)
	})
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := verifySite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	if os.Getenv("OPENBASE_TEST_DEFAULT_CONCURRENCY") == "" {
		t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", strconv.Itoa(concurrency))
	}
	f := newStackOn(t, network)
	if warm > 0 {
		waitFor(t, "a full warm pool", 5*time.Minute, func() bool { return len(f.readyWarm(t)) >= warm })
	}
	return f, site, network
}

// wilson is the 95% Wilson score interval of k failures in n runs.
func wilson(k, n int) (lo, hi float64) {
	const z = 1.959964
	p, fn := float64(k)/float64(n), float64(n)
	d := 1 + z*z/fn
	c := (p + z*z/(2*fn)) / d
	h := z * math.Sqrt(p*(1-p)/fn+z*z/(4*fn*fn)) / d
	return max(c-h, 0), min(c+h, 1)
}

// TestVerifyFlake reruns one check on a strict resource map
// OPENBASE_VERIFY_FLAKE_RUNS times (it is skipped when that is unset) and
// counts the runs that did not pass; OPENBASE_VERIFY_FLAKE_OUT, when set,
// gets the result as JSON. It fails when 0.5% or more of the runs failed.
// .github/workflows/verify-flake.yml runs it weekly.
func TestVerifyFlake(t *testing.T) {
	v := os.Getenv("OPENBASE_VERIFY_FLAKE_RUNS")
	if v == "" {
		t.Skip("set OPENBASE_VERIFY_FLAKE_RUNS to measure the flake rate")
	}
	runs, err := strconv.Atoi(v)
	if err != nil || runs < 1 || runs > 100000 {
		t.Fatalf("OPENBASE_VERIFY_FLAKE_RUNS=%q", v)
	}
	parallel := 10
	if v := os.Getenv("OPENBASE_VERIFY_FLAKE_PARALLEL"); v != "" {
		if parallel, _ = strconv.Atoi(v); parallel < 1 || parallel > verify.MaxParallel {
			t.Fatalf("OPENBASE_VERIFY_FLAKE_PARALLEL=%q", v)
		}
	}
	f, site, network := verifyStack(t, parallel, parallel)
	const sha = "0123456789abcdef0123456789abcdef01234567"
	opts := func(c *verify.Check, out string) verify.Options {
		return verify.Options{Base: f.base, Key: secret.New(f.key), Checks: []verify.CheckInput{{Check: c, Path: "flake.yml", Target: site + "/"}},
			Out: out, SHA: sha, Parallel: parallel}
	}
	// Record the page once, then pin every rerun to the recording.
	rec, err := verify.Parse([]byte("name: Record\nresourceMap: {mode: record}\nsteps:\n  - goto: /app?user=ada\n  - expect: {selector: li.item, count: 3}\n"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := verify.Run(t.Context(), opts(rec, filepath.Join(t.TempDir(), "record")))
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ ID string }
	f.json(t.Context(), "POST", "/v1/x/resource-maps", f.key, `{"sessionId":"`+res.SessionID+`","name":"flake"}`).expect(t, 201, &m)

	// One run is one cell: a fresh session that loads the page from the map
	// and checks the DOM, a request and the map claim, with the full proof.
	const batch = 50
	// failed counts every run that did not pass; noRun the runs of batches
	// that could not run at all (a session that did not start, say), which
	// fail the whole batch.
	failed, noRun, done := 0, 0, 0
	var failures []string
	start := time.Now()
	for done < runs {
		n := min(batch, runs-done)
		var b strings.Builder
		b.WriteString("name: Pinned app\nresourceMap: {id: " + m.ID + "}\nmatrix:\n")
		for i := range n {
			fmt.Fprintf(&b, "  - {name: r%03d, vars: {}}\n", i)
		}
		b.WriteString(`steps:
  - claim: The pinned page shows three items
    goto: /app?user=ada
  - expect: {request: {method: GET, url: /api/me, status: 200, json: {path: user.name, equals: ada}}}
  - expect: {selector: li.item, count: 3}
  - expect: {role: button, name: Sign out}
`)
		c, err := verify.Parse([]byte(b.String()))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		res, err := verify.Run(t.Context(), opts(c, filepath.Join(dir, "proof")))
		switch {
		case err != nil && res == nil:
			// The run itself broke: every cell of it counts as failed.
			failed += n
			noRun += n
			failures = append(failures, fmt.Sprintf("batch at %d: %v", done, err))
			t.Logf("batch at %d could not run: %v", done, err)
		default:
			for _, cell := range res.Cells {
				if cell.Result != "pass" {
					failed++
					failures = append(failures, cell.Name+" ("+cell.SessionID+")")
				}
			}
			if len(res.Cells) != n {
				failed += n - len(res.Cells)
			}
			if failed > 0 && len(failures) <= 5 {
				for _, cl := range res.Claims {
					if cl.Result != "pass" {
						t.Logf("failed claim: %s: %s", cl.Claim, cl.Error)
					}
				}
			}
		}
		_ = os.RemoveAll(dir)
		// Every session of the batch has ended; whatever is left stopped is
		// a container the server never learned of.
		if left := sweepSessions(t, network, false); left > 0 {
			t.Logf("batch at %d left %d stopped containers; removed", done, left)
		}
		done += n
		t.Logf("%d/%d runs, %d failed, %s", done, runs, failed, time.Since(start).Round(time.Second))
	}
	if ran := runs - noRun; noRun > 0 && ran > 0 {
		lo, hi := wilson(failed-noRun, ran)
		t.Logf("among the %d runs in batches that ran: %d failed, 95%% interval %.3f%%-%.3f%%", ran, failed-noRun, lo*100, hi*100)
	}
	lo, hi := wilson(failed, runs)
	rate := float64(failed) / float64(runs)
	t.Logf("flake rate %.3f%% (%d of %d; %d in batches that could not run), 95%% interval %.3f%%-%.3f%%, %s", rate*100, failed, runs, noRun, lo*100, hi*100, time.Since(start).Round(time.Second))
	if p := os.Getenv("OPENBASE_VERIFY_FLAKE_OUT"); p != "" {
		b, _ := json.MarshalIndent(map[string]any{"runs": runs, "failed": failed, "couldNotRun": noRun, "rate": rate, "wilson95": []float64{lo, hi},
			"seconds": time.Since(start).Seconds(), "failures": failures}, "", "  ")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if rate >= 0.005 {
		t.Fatalf("flake rate %.2f%% is not under 0.5%%: %v", rate*100, failures)
	}
}

// TestVerifyBench runs 10 check files at 3 viewports each (30 sessions)
// and fails past OPENBASE_VERIFY_BENCH_LIMIT (default 90s). It runs only
// with OPENBASE_VERIFY_BENCH=1, as a timing on a busy host says little.
func TestVerifyBench(t *testing.T) {
	if os.Getenv("OPENBASE_VERIFY_BENCH") != "1" {
		t.Skip("set OPENBASE_VERIFY_BENCH=1 to time 10 checks at 3 viewports")
	}
	limit := 90 * time.Second
	if v := os.Getenv("OPENBASE_VERIFY_BENCH_LIMIT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatal(err)
		}
		limit = d
	}
	parallel := 10
	if v := os.Getenv("OPENBASE_VERIFY_BENCH_PARALLEL"); v != "" {
		if parallel, _ = strconv.Atoi(v); parallel < 1 || parallel > verify.MaxParallel {
			t.Fatalf("OPENBASE_VERIFY_BENCH_PARALLEL=%q", v)
		}
	}
	// Sessions start from a warm pool, as a server sized for CI runs them;
	// OPENBASE_VERIFY_BENCH_WARM=0 measures cold starts.
	warm := parallel
	if v := os.Getenv("OPENBASE_VERIFY_BENCH_WARM"); v != "" {
		warm, _ = strconv.Atoi(v)
	}
	f, site, _ := verifyStack(t, parallel, warm)
	t.Setenv("OPENBASE_API_KEY", f.key)
	t.Setenv("OPENBASE_URL", f.base)
	dir := t.TempDir()
	args := []string{"verify"}
	for i := range 10 {
		p := filepath.Join(dir, fmt.Sprintf("check-%02d.yml", i))
		body := fmt.Sprintf(`name: Check %d
viewports: [desktop, tablet, mobile]
steps:
  - claim: The app shows user %d's items
    goto: /app?user=u%d
  - expect: {request: {url: "/api/me?user=u%d", status: 200, json: {path: user.name, equals: "u%d"}}}
  - expect: {selector: li.item, count: 3}
  - expect: {role: button, name: Sign out}
  - expect: {selector: "#nav", attribute: {name: data-layout}}
  - screenshot: app
`, i, i, i, i, i)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, p)
	}
	out := filepath.Join(dir, "proof")
	args = append(args, "--url", site+"/", "--out", out, "--sha", "0123456789abcdef0123456789abcdef01234567", "--parallel", strconv.Itoa(parallel), "--json")
	var stdout bytes.Buffer
	start := time.Now()
	err := run(t.Context(), args, &stdout)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	var res verify.Result
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil || !res.OK || len(res.Cells) != 30 {
		t.Fatalf("result %v: %d cells", err, len(res.Cells))
	}
	m := readManifest(t, out)
	if len(m.NotShown) != 0 {
		t.Errorf("not shown: %v", m.NotShown)
	}
	t.Logf("10 checks x 3 viewports (30 sessions, %d at once, warm pool %d) in %s", parallel, warm, took.Round(time.Millisecond))
	if keep := os.Getenv("OPENBASE_VERIFY_BENCH_KEEP"); keep != "" {
		if err := os.CopyFS(keep, os.DirFS(out)); err != nil {
			t.Log(err)
		}
	}
	if took > limit {
		t.Fatalf("took %s, over %s", took.Round(time.Millisecond), limit)
	}
}

// sweepSessions removes the containers on a test's session network that are
// not running, or all of them with all set, and says how many it removed. A
// create that times out on a busy daemon can still make the container, and
// the server never learns its ID, so the network's own list is the only
// record of it.
func sweepSessions(t *testing.T, network string, all bool) int {
	t.Helper()
	args := []string{"ps", "-aq", "--filter", "network=" + network}
	if !all {
		args = append(args, "--filter", "status=created", "--filter", "status=exited", "--filter", "status=dead")
	}
	ids := strings.Fields(command(t, args...))
	dockertest.RemoveContainers(t, ids...)
	return len(ids)
}
