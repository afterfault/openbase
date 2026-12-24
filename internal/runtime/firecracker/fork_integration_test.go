// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux && integration

package firecracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

// TestLiveForkOnKVM signs in to the guest's test app (bench/firecracker
// fcapp, on 127.0.0.1:8080 inside the microVM) in a running session,
// checkpoints it live and forks it five times. Every fork has the cookie and
// localStorage, a change in one is in no other nor in the source, forks
// cannot reach each other, and the source still answers CDP. Same
// environment as TestDriverOnKVM.
func TestLiveForkOnKVM(t *testing.T) {
	d, ctx := kvmDriver(t)
	src, srcToken := startSession(ctx, t, d)
	page := pageCDP(ctx, t, src.AgentURL, srcToken)
	if _, err := page.call(ctx, "Page.navigate", map[string]any{"url": "http://127.0.0.1:8080/"}); err != nil {
		t.Fatal(err)
	}
	waitEval(ctx, t, page, `document.readyState === "complete" && typeof login === "function"`, "true")
	page.eval(ctx, t, `login("alice").then(() => localStorage.setItem("note", "from-source"))`)
	before := appState(ctx, t, page)
	if before.Who != "user:alice" || before.LS != "alice" || !strings.Contains(before.Cookie, "sid=") {
		t.Fatalf("source not signed in: %+v", before)
	}

	// The source answers CDP while it is checkpointed; the longest gap
	// between answers is the pause a client sees.
	gap := pinger(ctx, t, src.AgentURL, srcToken)
	t0 := time.Now()
	snap, err := d.Checkpoint(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(t0)
	time.Sleep(time.Second)
	t.Logf("checkpoint call %v; longest gap between source CDP answers %v; %s", took, gap(), lastCheckpoint(d, src.ID))
	if got, err := d.Inspect(ctx, src.ID); err != nil || !got.Running || got.Paused {
		t.Fatalf("source after the checkpoint: %+v %v", got, err)
	}
	if st := appState(ctx, t, page); st.Who != before.Who || st.Cookie != before.Cookie {
		t.Fatalf("source changed by the checkpoint: %+v", st)
	}

	const n = 5
	forks := make([]runtime.Instance, n)
	tokens := make([]string, n)
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			forks[i], tokens[i], errs[i] = forkOne(ctx, d, snap, srcToken)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	pages := make([]*cdpConn, n)
	for i, f := range forks {
		if healthyOnce(ctx, f.AgentURL, srcToken) == nil {
			t.Errorf("fork %d still accepts the source's token", i)
		}
		pages[i] = pageCDP(ctx, t, f.AgentURL, tokens[i])
		st := appState(ctx, t, pages[i])
		if st.Who != "user:alice" || st.LS != "alice" || st.Cookie != before.Cookie || st.Note != "from-source" {
			t.Fatalf("fork %d lost the sign-in: %+v, source had %+v", i, st, before)
		}
	}

	// A change in fork 0 stays there.
	pages[0].eval(ctx, t, `localStorage.setItem("user", "mallory"); document.cookie = "sid=changed; path=/"; "ok"`)
	if st := appState(ctx, t, pages[0]); st.LS != "mallory" || !strings.Contains(st.Cookie, "sid=changed") {
		t.Fatalf("fork 0 did not take the change: %+v", st)
	}
	for i := 1; i < n; i++ {
		if st := appState(ctx, t, pages[i]); st.LS != "alice" || st.Cookie != before.Cookie {
			t.Errorf("fork 0's change reached fork %d: %+v", i, st)
		}
	}
	if st := appState(ctx, t, page); st.LS != "alice" || st.Cookie != before.Cookie {
		t.Errorf("fork 0's change reached the source: %+v", st)
	}

	// Forks reach the host on the bridge but not each other, nor the source.
	reach := func(p *cdpConn, url string) string {
		return p.eval(ctx, t, fmt.Sprintf(`fetch(%q, {mode: "no-cors", signal: AbortSignal.timeout(4000)}).then(() => "reached", () => "blocked")`, url))
	}
	if got := reach(pages[1], d.base.ControlURL+"/"); got != "reached" {
		t.Fatalf("fork 1 cannot reach the host (%s), so the isolation check proves nothing", got)
	}
	for _, other := range []string{forks[2].AgentURL, src.AgentURL} {
		if got := reach(pages[1], other+contract.AgentPathHealth); got != "blocked" {
			t.Errorf("fork 1 reached %s", other)
		}
	}

	// The source still answers CDP, as itself.
	if v := browserVersion(ctx, t, src.AgentURL, srcToken); v == "" {
		t.Fatal("source does not answer CDP after the fork")
	}
	if st := appState(ctx, t, page); st.Who != "user:alice" {
		t.Fatalf("source after the fork: %+v", st)
	}
	if err := d.DeleteSnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	// Forks keep running once their checkpoint is deleted.
	if st := appState(ctx, t, pages[4]); st.Who != "user:alice" {
		t.Fatalf("fork 4 after its checkpoint was deleted: %+v", st)
	}
}

// TestLiveForkBench measures live fork for each count in
// OPENBASE_FIRECRACKER_TEST_FORKS (e.g. "1,10,50"): the checkpoint's pause,
// the time until every fork answers CDP, and each fork's PSS after 30 s idle.
func TestLiveForkBench(t *testing.T) {
	counts := os.Getenv("OPENBASE_FIRECRACKER_TEST_FORKS")
	if counts == "" {
		t.Skip("OPENBASE_FIRECRACKER_TEST_FORKS is not set")
	}
	d, ctx := kvmDriver(t)
	src, srcToken := startSession(ctx, t, d)
	page := pageCDP(ctx, t, src.AgentURL, srcToken)
	if _, err := page.call(ctx, "Page.navigate", map[string]any{"url": "http://127.0.0.1:8080/"}); err != nil {
		t.Fatal(err)
	}
	waitEval(ctx, t, page, `document.readyState === "complete" && typeof login === "function"`, "true")
	page.eval(ctx, t, `login("bench").then(() => "ok")`)
	for _, c := range strings.Split(counts, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(c))
		if err != nil || n < 1 {
			t.Fatalf("bad count %q", c)
		}
		gap := pinger(ctx, t, src.AgentURL, srcToken)
		t0 := time.Now()
		snap, err := d.Checkpoint(ctx, src.ID)
		if err != nil {
			t.Fatal(err)
		}
		took := time.Since(t0)
		time.Sleep(time.Second)
		start := time.Now()
		ready := make([]time.Duration, n)
		forks := make([]runtime.Instance, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				var tok string
				forks[i], tok, errs[i] = forkOne(ctx, d, snap, srcToken)
				if errs[i] == nil {
					errs[i] = cdpReady(ctx, forks[i].AgentURL, tok)
				}
				ready[i] = time.Since(start)
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		slices.Sort(ready)
		time.Sleep(30 * time.Second)
		var pss []float64
		for _, f := range forks {
			v, _ := d.get(f.ID)
			pss = append(pss, pssMiB(v.m.Pid()))
		}
		slices.Sort(pss)
		t.Logf("forks=%d checkpoint=%v source CDP gap=%v ready p50=%v p95=%v max=%v pss MiB p50=%.1f max=%.1f load=%s %s",
			n, took.Round(time.Millisecond), gap().Round(time.Millisecond), pct(ready, 50), pct(ready, 95), ready[n-1].Round(time.Millisecond),
			pss[len(pss)/2], pss[len(pss)-1], loadavg(), lastCheckpoint(d, src.ID))
		for _, f := range forks {
			_ = d.Remove(ctx, f.ID)
		}
		_ = d.DeleteSnapshot(ctx, snap)
	}
}

// testCheckpoints sets how the KVM tests checkpoint from the environment:
// OPENBASE_FIRECRACKER_TEST_CHECKPOINTS is diff (the default), full, or
// full-sync (full and synced to disk, as before diff checkpoints).
// Checkpoints, 1 GiB each, go to a new directory under
// OPENBASE_FIRECRACKER_TEST_CHECKPOINT_DIR (such as one on tmpfs), else under
// the test's temporary directory, never in the state directory: that one may
// be under /tmp for its short socket paths, on a small filesystem.
func testCheckpoints(t *testing.T, cfg *Config) {
	t.Helper()
	switch m := os.Getenv("OPENBASE_FIRECRACKER_TEST_CHECKPOINTS"); m {
	case "", "diff":
	case "full":
		cfg.FullCheckpoints = true
	case "full-sync":
		cfg.FullCheckpoints, cfg.syncCheckpoints = true, true
	default:
		t.Fatalf("OPENBASE_FIRECRACKER_TEST_CHECKPOINTS=%q: want diff, full or full-sync", m)
	}
	root := os.Getenv("OPENBASE_FIRECRACKER_TEST_CHECKPOINT_DIR")
	if root == "" {
		root = os.TempDir()
	}
	dir, err := os.MkdirTemp(root, "obfc-cp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	cfg.CheckpointDir = dir
}

// checkpointMode names the checkpoint settings for the logs.
func checkpointMode(d *Driver) string {
	mode := "diff"
	if d.cfg.FullCheckpoints {
		mode = map[bool]string{false: "full", true: "full-sync"}[d.cfg.syncCheckpoints]
	}
	var st unix.Statfs_t
	fs := "disk"
	if unix.Statfs(d.cfg.checkpoints(), &st) == nil && st.Type == unix.TMPFS_MAGIC {
		fs = "tmpfs"
	}
	return mode + "/" + fs
}

// lastCheckpoint describes a microVM's last checkpoint for the logs.
func lastCheckpoint(d *Driver, id string) string {
	v, err := d.get(id)
	if err != nil {
		return err.Error()
	}
	v.op.Lock()
	st := v.last
	v.op.Unlock()
	return fmt.Sprintf("mode=%s diff=%v vCPUs stopped=%v written=%.1fMiB fill=%v", checkpointMode(d), st.diff,
		st.pause.Round(time.Millisecond), float64(st.written)/(1<<20), st.fill.Round(time.Millisecond))
}

func kvmDriver(t *testing.T) (*Driver, context.Context) {
	t.Helper()
	return kvmDriverWith(t, nil)
}

func kvmDriverWith(t *testing.T, mut func(*Config)) (*Driver, context.Context) {
	t.Helper()
	snap := os.Getenv("OPENBASE_FIRECRACKER_TEST_SNAPSHOT")
	if snap == "" {
		t.Skip("OPENBASE_FIRECRACKER_TEST_SNAPSHOT is not set")
	}
	cfg := Config{Dir: stateDir(t), Binary: os.Getenv("OPENBASE_FIRECRACKER_TEST_BINARY"), Snapshot: snap,
		Bridge: os.Getenv("OPENBASE_FIRECRACKER_TEST_BRIDGE"), Subnet: netip.MustParsePrefix("10.210.0.0/16"), CheckpointTTL: time.Hour}
	testCheckpoints(t, &cfg)
	if mut != nil {
		mut(&cfg)
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	t.Cleanup(cancel)
	if err := d.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stubControl(t, d.base.ControlURL))
	t.Cleanup(func() {
		list, _ := d.List(context.Background())
		for _, i := range list {
			_ = d.Remove(context.Background(), i.ID)
		}
		if taps := hostTaps(); len(taps) != 0 {
			t.Errorf("taps left behind: %v", taps)
		}
	})
	return d, ctx
}

func startSession(ctx context.Context, t *testing.T, d *Driver) (runtime.Instance, string) {
	t.Helper()
	l := runtime.Launch{SessionID: "it-" + randHex(4), Token: randHex(16), ControlURL: d.base.ControlURL, Config: d.base.Config}
	l.Config.Warm = false
	inst, err := d.Start(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	healthy(ctx, t, inst.AgentURL, l.Token)
	return inst, l.Token
}

// forkOne restores a checkpoint and rebinds the copy to a token of its own,
// as the session layer does.
func forkOne(ctx context.Context, d *Driver, snap, srcToken string) (runtime.Instance, string, error) {
	f, err := d.Restore(ctx, snap, "it-"+randHex(4))
	if err != nil {
		return f, "", err
	}
	tok := randHex(16)
	if err := AgentPost(ctx, f.AgentURL, srcToken, contract.AgentPathRebind, contract.RebindRequest{SessionID: f.SessionID, Token: tok}); err != nil {
		return f, "", fmt.Errorf("rebind: %w", err)
	}
	// Nor does the session layer hand out a fork before its browser answers.
	for healthyOnce(ctx, f.AgentURL, tok) != nil {
		if ctx.Err() != nil {
			return f, "", ctx.Err()
		}
		time.Sleep(50 * time.Millisecond)
	}
	return f, tok, nil
}

func pct(d []time.Duration, p int) time.Duration {
	return d[min(len(d)-1, (len(d)*p+99)/100-1)].Round(time.Millisecond)
}

// pssMiB is a process's proportional set size from smaps_rollup.
func pssMiB(pid int) float64 {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "smaps_rollup"))
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "Pss:" {
			kb, _ := strconv.ParseFloat(f[1], 64)
			return kb / 1024
		}
	}
	return -1
}

func loadavg() string {
	b, _ := os.ReadFile("/proc/loadavg")
	if f := strings.Fields(string(b)); len(f) > 0 {
		return f[0]
	}
	return "?"
}

// appState is the test app's snapshot() of the page.
type appStateView struct {
	Who    string `json:"who"`
	Cookie string `json:"cookie"`
	LS     string `json:"ls"`
	Note   string `json:"-"`
}

func appState(ctx context.Context, t *testing.T, p *cdpConn) appStateView {
	t.Helper()
	var v appStateView
	if err := json.Unmarshal([]byte(p.eval(ctx, t, `snapshot()`)), &v); err != nil {
		t.Fatalf("app state: %v", err)
	}
	v.Note = p.eval(ctx, t, `localStorage.getItem("note")`)
	return v
}

// pinger asks the source's browser for its version every 20 ms until the
// returned function is called, which reports the longest wait for an answer.
func pinger(ctx context.Context, t *testing.T, agent, token string) func() time.Duration {
	t.Helper()
	c := dialCDP(ctx, t, agent, contract.AgentPathBrowserCDP, token)
	stop := make(chan struct{})
	done := make(chan time.Duration, 1)
	go func() {
		var longest time.Duration
		for {
			select {
			case <-stop:
				done <- longest
				return
			case <-time.After(20 * time.Millisecond):
			}
			t0 := time.Now()
			if _, err := c.call(ctx, "Browser.getVersion", nil); err != nil {
				done <- -1
				return
			}
			longest = max(longest, time.Since(t0))
		}
	}()
	return func() time.Duration { close(stop); return <-done }
}

func browserVersion(ctx context.Context, t *testing.T, agent, token string) string {
	t.Helper()
	c := dialCDP(ctx, t, agent, contract.AgentPathBrowserCDP, token)
	r, err := c.call(ctx, "Browser.getVersion", nil)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Product string `json:"product"`
	}
	_ = json.Unmarshal(r, &v)
	return v.Product
}

// cdpReady waits until the agent's browser answers Browser.getVersion.
func cdpReady(ctx context.Context, agent, token string) error {
	var last error
	for ctx.Err() == nil {
		one, cancel := context.WithTimeout(ctx, 10*time.Second)
		c, err := openCDP(one, agent, contract.AgentPathBrowserCDP, token)
		if err == nil {
			_, err = c.call(one, "Browser.getVersion", nil)
			_ = c.c.CloseNow()
		}
		cancel()
		if err == nil {
			return nil
		}
		last = err
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("%s never answered CDP: %w", agent, last)
}

// cdpConn is a minimal CDP client over one agent WebSocket.
type cdpConn struct {
	mu sync.Mutex
	c  *websocket.Conn
	id int
}

func openCDP(ctx context.Context, agent, path, token string) (*cdpConn, error) {
	//nolint:bodyclose // Dial owns the response body.
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(agent, "http")+path, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(16 << 20)
	return &cdpConn{c: c}, nil
}

func dialCDP(ctx context.Context, t *testing.T, agent, path, token string) *cdpConn {
	t.Helper()
	c, err := openCDP(ctx, agent, path, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.c.CloseNow() })
	return c
}

// pageCDP connects to the session's first page.
func pageCDP(ctx context.Context, t *testing.T, agent, token string) *cdpConn {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, agent+contract.AgentPathInfo, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var info contract.AgentInfo
	if err := json.Unmarshal(b, &info); err != nil || len(info.Pages) == 0 {
		t.Fatalf("agent info has no page: %d %s", resp.StatusCode, b)
	}
	return dialCDP(ctx, t, agent, contract.AgentPathPageCDP+info.Pages[0].ID, token)
}

func (p *cdpConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.id++
	if params == nil {
		params = map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"id": p.id, "method": method, "params": params})
	if err := p.c.Write(ctx, websocket.MessageText, b); err != nil {
		return nil, err
	}
	for {
		_, data, err := p.c.Read(ctx)
		if err != nil {
			return nil, err
		}
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &m) != nil || m.ID != p.id {
			continue
		}
		if m.Error != nil {
			return nil, errors.New(m.Error.Message)
		}
		return m.Result, nil
	}
}

func (p *cdpConn) eval(ctx context.Context, t *testing.T, expr string) string {
	t.Helper()
	r, err := p.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true})
	if err != nil {
		t.Fatalf("evaluate %q: %v", expr, err)
	}
	var v struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	_ = json.Unmarshal(r, &v)
	return fmt.Sprint(v.Result.Value)
}

func waitEval(ctx context.Context, t *testing.T, p *cdpConn, expr, want string) {
	t.Helper()
	for ctx.Err() == nil {
		r, err := p.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
		if err == nil && strings.Contains(string(r), want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s never became %s", expr, want)
}
