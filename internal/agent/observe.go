// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Stream kinds for wire timing and the stats timeline.
const (
	statsKind     = "stats"
	cdpTimingKind = "cdptiming"
	// methodRingSize is how many recent CDP method names a crash report keeps.
	methodRingSize = 50
	// maxPendingCommands bounds the commands wire timing waits to answer.
	maxPendingCommands = 4096
)

// methodRing keeps the names of the last CDP commands clients sent. Names
// only: never parameters, which can carry page content and URLs.
type methodRing struct {
	mu    sync.Mutex
	names [methodRingSize]string
	next  int
	full  bool
}

func (m *methodRing) add(name string) {
	m.mu.Lock()
	m.names[m.next] = name
	m.next = (m.next + 1) % methodRingSize
	m.full = m.full || m.next == 0
	m.mu.Unlock()
}

// list returns the names oldest first.
func (m *methodRing) list() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.full {
		return append([]string(nil), m.names[:m.next]...)
	}
	return append(append([]string(nil), m.names[m.next:]...), m.names[:m.next]...)
}

// cdpMethod finds a command's method name near the start of a client message
// without decoding it. Clients put "method" before "params"; a name that is
// not a plain Domain.method is ignored.
func cdpMethod(msg []byte) string {
	head := msg[:min(len(msg), 512)]
	i := bytes.Index(head, []byte(`"method":`))
	if i < 0 {
		return ""
	}
	rest := bytes.TrimLeft(head[i+9:], " ")
	if len(rest) == 0 || rest[0] != '"' {
		return ""
	}
	end := bytes.IndexByte(rest[1:], '"')
	if end <= 0 || end > 100 {
		return ""
	}
	name := rest[1 : 1+end]
	for _, c := range name {
		plain := c == '.' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !plain {
			return ""
		}
	}
	return string(name)
}

// cdpTimer measures how long the agent and Chromium took to answer each
// client command (browserSettings.wireTiming). The gateway's journal holds
// the same command's total time; the difference is OpenBase gateway overhead.
// Each client connection has its own pending commands (connTiming), since
// clients choose their own command ids.
type cdpTimer struct {
	out     *stream
	mu      sync.Mutex
	pending map[string]pendingCommand
	added   int
}

// pendingTTL is how long a command waits for its reply before it is
// forgotten: refused commands (the agent answers them) never get one.
const pendingTTL = time.Minute

// connTiming is one client connection's timer, created when the first
// command arrives while wire timing is on.
type connTiming struct {
	st *state
	t  atomic.Pointer[cdpTimer]
}

func (c *connTiming) get(create bool) *cdpTimer {
	if c == nil || c.st == nil {
		return nil
	}
	if t := c.t.Load(); t != nil || !create {
		return t
	}
	shared := c.st.timer.Load()
	if shared == nil {
		return nil
	}
	c.t.CompareAndSwap(nil, &cdpTimer{out: shared.out})
	return c.t.Load()
}

// tap observes one message from Chromium for the connection's timer.
func (c *connTiming) tap() wsrelay.Tap {
	if t := c.get(false); t != nil {
		return t.tap()
	}
	return nil
}

type pendingCommand struct {
	method string
	at     time.Time
}

// cdpTimingLine is one line of the cdptiming stream.
type cdpTimingLine struct {
	Method  string  `json:"method"`
	At      int64   `json:"at"` // Unix milliseconds the agent received the command
	AgentMS float64 `json:"agentMs"`
}

// command notes a client command on its way to Chromium.
func (t *cdpTimer) command(msg []byte) {
	var v struct {
		ID        int64
		Method    string
		SessionID string
	}
	if json.Unmarshal(msg, &v) != nil || v.Method == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending == nil {
		t.pending = map[string]pendingCommand{}
	}
	if t.added++; t.added%256 == 0 || len(t.pending) >= maxPendingCommands {
		for k, p := range t.pending {
			if now.Sub(p.at) > pendingTTL {
				delete(t.pending, k)
			}
		}
	}
	if len(t.pending) >= maxPendingCommands {
		return
	}
	t.pending[v.SessionID+"/"+strconv.FormatInt(v.ID, 10)] = pendingCommand{method: v.Method, at: now}
}

// replySession reads the top-level sessionId of a reply from the end of its
// frame, where Chromium writes it: ,"sessionId":"…"} closes the message. A
// sessionId inside the result (Target.attachToTarget's) ends in "}} and is
// not the reply's.
func replySession(tail []byte) string {
	tail = bytes.TrimRight(tail, " \r\n\t")
	if !bytes.HasSuffix(tail, []byte(`"}`)) || bytes.HasSuffix(tail, []byte(`\"}`)) {
		return ""
	}
	i := bytes.LastIndex(tail, []byte(`,"sessionId":"`))
	if i < 0 {
		return ""
	}
	v := tail[i+14 : len(tail)-2]
	if bytes.ContainsAny(v, "\"\\") {
		return ""
	}
	return string(v)
}

// answered matches a Chromium reply to its command and emits its timing.
func (t *cdpTimer) answered(head, tail []byte) {
	id, ok := replyID(head)
	if !ok {
		return
	}
	key := replySession(tail) + "/" + id
	t.mu.Lock()
	p, found := t.pending[key]
	delete(t.pending, key)
	t.mu.Unlock()
	if !found {
		return
	}
	line, _ := json.Marshal(cdpTimingLine{Method: p.method, At: p.at.UnixMilli(), AgentMS: float64(time.Since(p.at).Microseconds()) / 1000})
	t.out.add(line)
}

// replyID reads the id of a reply, which Chromium writes first.
func replyID(head []byte) (string, bool) {
	rest, ok := bytes.CutPrefix(head, []byte(`{"id":`))
	if !ok {
		return "", false
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 || end == len(rest) {
		return "", false
	}
	return string(rest[:end]), true
}

// tap observes one message from Chromium for the timer.
func (t *cdpTimer) tap() wsrelay.Tap { return &timingTap{t: t} }

type timingTap struct {
	t          *cdpTimer
	head, tail []byte
}

func (p *timingTap) Write(b []byte) (int, error) {
	if len(p.head) < 32 {
		p.head = append(p.head, b[:min(len(b), 32-len(p.head))]...)
	}
	p.tail = append(p.tail, b[max(0, len(b)-160):]...)
	if len(p.tail) > 160 {
		p.tail = p.tail[len(p.tail)-160:]
	}
	return len(b), nil
}

func (p *timingTap) Finish() { p.t.answered(p.head, p.tail) }
func (p *timingTap) Abort()  {}

// statsLine is one line of the stats stream: a sample or an event, on the
// recorder's monotonic clock (t, milliseconds) with the wall clock beside it.
// A sample writes every value, zeros included, so a chart can tell an idle
// second from a missing one; an event writes only its name (statsEvent).
type statsLine struct {
	T        int64   `json:"t"`
	Wall     int64   `json:"wall"`
	Event    string  `json:"event,omitempty"`
	RSS      int64   `json:"rssBytes"`
	CPU      float64 `json:"cpuPercent"`
	Heap     int64   `json:"jsHeapBytes"`
	Targets  int     `json:"targets"`
	TaskMS   float64 `json:"taskMs"`
	ScriptMS float64 `json:"scriptMs"`
}

type statsEvent struct {
	T     int64  `json:"t"`
	Wall  int64  `json:"wall"`
	Event string `json:"event"`
}

func (r *recorder) stats(line statsLine) {
	s := r.streams[statsKind]
	if s == nil {
		return
	}
	since := time.Since(r.began)
	line.T = since.Milliseconds()
	line.Wall = r.began.Add(since).UnixMilli()
	var b []byte
	if line.Event != "" {
		b, _ = json.Marshal(statsEvent{T: line.T, Wall: line.Wall, Event: line.Event})
	} else {
		b, _ = json.Marshal(line)
	}
	s.add(b)
}

// agentEvent puts an agent event on the stats timeline.
func (r *recorder) agentEvent(name string) { r.stats(statsLine{Event: name}) }

// sample adds one sample a second: memory and CPU of the sandbox's cgroup
// (the browser and the agent), the pages' JS heap and main-thread time, and
// the number of open targets.
func (r *recorder) sample(ctx context.Context) {
	r.stats(statsLine{Event: "anchor"})
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	lastCPU, lastAt := cgroupCPU(), time.Now()
	// last holds each page's latest metrics. A page that cannot answer in
	// time (a busy main thread, the case explain-slow is for) keeps its last
	// values, so the sums never dip and jump back.
	type metrics struct{ heap, task, script float64 }
	last := map[string]metrics{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		line := statsLine{RSS: memoryNow()}
		if cpu := cgroupCPU(); cpu > 0 && lastCPU > 0 {
			elapsed := time.Since(lastAt).Microseconds()
			if elapsed > 0 {
				line.CPU = float64(cpu-lastCPU) * 100 / float64(elapsed)
			}
			lastCPU, lastAt = cpu, time.Now()
		}
		r.kinds.Range(func(_, kind any) bool {
			if kind == "page" || kind == "iframe" || kind == "worker" || kind == "service_worker" || kind == "shared_worker" {
				line.Targets++
			}
			return true
		})
		call, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		open := map[string]bool{}
		r.pages.Range(func(key, _ any) bool {
			session := key.(string)
			open[session] = true
			var m struct {
				Metrics []struct {
					Name  string
					Value float64
				}
			}
			if r.mux.call(call, session, "Performance.getMetrics", map[string]any{}, &m) == nil {
				var x metrics
				for _, v := range m.Metrics {
					switch v.Name {
					case "JSHeapUsedSize":
						x.heap = v.Value
					case "TaskDuration":
						x.task = v.Value * 1000
					case "ScriptDuration":
						x.script = v.Value * 1000
					}
				}
				last[session] = x
			}
			return true
		})
		cancel()
		for session, x := range last {
			if !open[session] {
				delete(last, session)
				continue
			}
			line.Heap += int64(x.heap)
			line.TaskMS += x.task
			line.ScriptMS += x.script
		}
		r.stats(line)
	}
}

// cgroupRoot is the sandbox's own cgroup (cgroup v2, private namespace).
var cgroupRoot = "/sys/fs/cgroup"

func cgroupInt(name string) int64 {
	b, err := fs.ReadFile(os.DirFS(cgroupRoot), name)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0 // "max"
	}
	return n
}

// cgroupKey reads one "key value" line of a cgroup file such as cpu.stat.
func cgroupKey(name, key string) int64 {
	f, err := os.DirFS(cgroupRoot).Open(name)
	if err != nil {
		return 0
	}
	defer f.Close() //nolint:errcheck // read-only
	s := bufio.NewScanner(f)
	for s.Scan() {
		if k, v, ok := strings.Cut(s.Text(), " "); ok && k == key {
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
	}
	return 0
}

func cgroupCPU() int64 { return cgroupKey("cpu.stat", "usage_usec") }

// memoryNow is the sandbox's memory in use: the cgroup's count when there is
// one, else the resident memory of every process the agent can see.
func memoryNow() int64 {
	if n := cgroupInt("memory.current"); n > 0 {
		return n
	}
	var total int64
	dirs, _ := os.ReadDir("/proc")
	page := int64(os.Getpagesize())
	for _, d := range dirs {
		if _, err := strconv.Atoi(d.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", d.Name(), "statm"))
		if err != nil {
			continue
		}
		f := strings.Fields(string(b))
		if len(f) > 1 {
			n, _ := strconv.ParseInt(f[1], 10, 64)
			total += n * page
		}
	}
	return total
}

func oomKills() int64 { return cgroupKey("memory.events", "oom_kill") }

// crashContext is what the agent knows about a crash. It never carries page
// content, URLs, cookies or command parameters.
func (st *state) crashContext(kind string) contract.CrashContext {
	c := contract.CrashContext{Kind: kind, MemoryBytes: memoryNow(), MemoryPeakBytes: cgroupInt("memory.peak"),
		MemoryLimitBytes: cgroupInt("memory.max"), LastMethods: st.methods.list(), At: time.Now().UTC()}
	if began := st.began.Load(); began != 0 {
		c.UptimeMS = time.Since(time.Unix(0, began)).Milliseconds()
	}
	if v := st.browserVersion.Load(); v != nil {
		c.BrowserVersion = *v
	}
	c.OOM = oomKills() > st.oomBase.Load()
	return c
}

// crashDedup is how long after a target's crash another crash report for it
// is taken as the same crash: Chromium reports one crash both as
// Inspector.targetCrashed and as Target.targetCrashed.
const crashDedup = 5 * time.Second

// firstCrash tells whether a crash of target at now is a new one: not
// within crashDedup of the last crash event for the same target.
func (r *recorder) firstCrash(target string, now time.Time) bool {
	prev, seen := r.crashed.Swap(target, now)
	return !seen || now.Sub(prev.(time.Time)) >= crashDedup
}

// crash reports a renderer (or other target) crash. A target that crashes,
// is reloaded and crashes again is reported each time.
func (r *recorder) crash(target, status string, code int) {
	if !r.firstCrash(target, time.Now()) {
		return
	}
	c := r.st.crashContext("renderer")
	if kind, ok := r.kinds.Load(target); ok {
		c.TargetType = kind.(string)
	}
	c.Status = status
	switch {
	case (status == "crashed" || status == "killed" || status == "oom") && code > 0 && code < 65:
		c.Signal = signalName(code)
	case code >= 0:
		c.ExitCode = &code
	}
	c.OOM = c.OOM || status == "oom"
	r.agentEvent("target_crashed")
	r.st.reportCrash(context.Background(), c)
}

// browserExit reports Chromium's own exit, with its exit code or signal.
func (st *state) browserExit(p *child) {
	c := st.crashContext("browser")
	if s := p.state.Load(); s != nil {
		if ws, ok := s.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			c.Signal = signalName(int(ws.Signal()))
		} else {
			code := s.ExitCode()
			c.ExitCode = &code
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st.reportCrash(ctx, c)
}

func signalName(n int) string {
	names := map[int]string{1: "SIGHUP", 2: "SIGINT", 3: "SIGQUIT", 4: "SIGILL", 5: "SIGTRAP", 6: "SIGABRT", 7: "SIGBUS",
		8: "SIGFPE", 9: "SIGKILL", 11: "SIGSEGV", 13: "SIGPIPE", 15: "SIGTERM", 31: "SIGSYS"}
	if s, ok := names[n]; ok {
		return s
	}
	return "SIG" + strconv.Itoa(n)
}

// reportCrash sends a crash context to the control plane, which stores the
// report and ties it to the session.
func (st *state) reportCrash(ctx context.Context, c contract.CrashContext) {
	target, err := st.controlURL("/internal/v1/sessions/" + st.who().ID + "/crashes")
	if err != nil {
		return
	}
	body, _ := json.Marshal(c)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		st.log.Warn("crash report could not be sent")
		return
	}
	_ = resp.Body.Close()
}
