// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/localsafe"
	"github.com/afterfault/openbase/internal/logins"
)

// Host runs browse commands inside the local browser daemon. Each caller
// session holds its own lease on the profile's browser and its own browser
// context (tabs, cookies, storage), which last between commands; nothing a
// command does in one session reaches another.
type Host struct {
	dir    string
	logger *slog.Logger
	idle   time.Duration

	mu       sync.Mutex
	sessions map[string]*session
	done     chan struct{}
	stopOnce sync.Once
	// holds are the daemon's safe-action holds, for pending, approve and
	// reject; nil: none are kept.
	holds *localsafe.Registry
}

// SetHolds gives the host the daemon's safe-action holds.
func (h *Host) SetHolds(r *localsafe.Registry) { h.holds = r }

// SessionIdle is how long a session lasts with no command before it ends.
const SessionIdle = 30 * time.Minute

// reapEvery is how often the host looks for sessions to end.
var reapEvery = 10 * time.Second

// NewHost serves browse commands for the daemon whose state directory is
// dir. Close ends every session.
func NewHost(dir string, logger *slog.Logger) *Host {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	h := &Host{dir: dir, logger: logger, idle: SessionIdle, sessions: map[string]*session{}, done: make(chan struct{})}
	go h.reap()
	return h
}

// Close ends every session.
func (h *Host) Close() {
	h.stopOnce.Do(func() { close(h.done) })
	h.mu.Lock()
	all := h.sessions
	h.sessions = map[string]*session{}
	h.mu.Unlock()
	for _, s := range all {
		s.end()
	}
}

// reap ends sessions whose anchor process exited or that sat idle.
func (h *Host) reap() {
	t := time.NewTicker(reapEvery)
	defer t.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-t.C:
		}
		h.mu.Lock()
		var gone []*session
		for name, s := range h.sessions {
			why := ""
			switch {
			case s.anchor > 0 && !alive(s.anchor):
				why = fmt.Sprintf("its process %d exited", s.anchor)
			case time.Since(s.used) > h.idle:
				why = "it was idle for " + h.idle.String()
			}
			if why != "" {
				h.logger.Info("ending browse session", "session", name, "why", why)
				delete(h.sessions, name)
				gone = append(gone, s)
			}
		}
		h.mu.Unlock()
		for _, s := range gone {
			go s.end()
		}
	}
}

// Run runs one browse command for the daemon (local.DaemonOptions.Run).
func (h *Host) Run(ctx context.Context, r *local.RunRequest) *local.RunReply {
	if len(r.Args) == 0 {
		return &local.RunReply{Error: "no command; run `openbase b help` for the list"}
	}
	cmd := r.Args[0]
	if _, ok := commands[cmd]; !ok && !hostCommand(cmd) {
		return &local.RunReply{Error: fmt.Sprintf("unknown command %q; run `openbase b help` for the list", cmd)}
	}
	switch cmd {
	case "pending", "approve", "reject":
		return h.safeCommand(ctx, r)
	case "stop":
		return h.stop(r)
	case "handback":
		return h.handback(r)
	case "status":
		h.mu.Lock()
		s := h.sessions[r.Session]
		h.mu.Unlock()
		if s == nil {
			return h.reply(r, result{text: h.statusText(r, nil), data: h.statusData(r, nil)})
		}
	}
	for {
		s, err := h.session(r)
		if err != nil {
			return &local.RunReply{Error: err.Error()}
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			continue
		}
		var res result
		if cmd == "status" {
			res = result{text: h.statusText(r, s), data: h.statusData(r, s)}
		} else {
			res, err = s.run(ctx, r)
		}
		s.mu.Unlock()
		h.mu.Lock()
		s.used = time.Now()
		h.mu.Unlock()
		if err != nil {
			return &local.RunReply{Output: strings.Join(res.notes, "\n"), Error: s.explain(err)}
		}
		return h.reply(r, res)
	}
}

// reply renders a result as text or, with --json, as JSON.
func (h *Host) reply(r *local.RunRequest, res result) *local.RunReply {
	out := &local.RunReply{Files: res.files}
	if r.JSON {
		data := res.data
		if data == nil {
			data = map[string]any{"output": res.text}
		}
		v := map[string]any{"ok": true, "result": data}
		if len(res.notes) > 0 {
			v["notes"] = res.notes
		}
		b, err := json.Marshal(v)
		if err != nil {
			return &local.RunReply{Error: err.Error()}
		}
		out.Output = string(b)
		return out
	}
	out.Output = strings.Join(append(append([]string{}, res.notes...), res.text), "\n")
	out.Output = strings.TrimLeft(out.Output, "\n")
	return out
}

// session returns the caller's session, starting one when it has none.
func (h *Host) session(r *local.RunRequest) (*session, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.sessions[r.Session]; s != nil {
		if r.Login != "" && r.Login != s.login {
			if s.login == "" {
				return nil, fmt.Errorf("session %s started without --profile, and a session keeps the profile it started with: run `openbase b stop` first, or use another --session", r.Session)
			}
			return nil, fmt.Errorf("session %s uses login profile %s; run `openbase b stop` first to switch, or use another --session", r.Session, s.login)
		}
		return s, nil
	}
	if !sessionName.MatchString(r.Session) {
		return nil, fmt.Errorf("session %q: use 1-64 letters, digits, '.', '_' and '-'", r.Session)
	}
	profile := r.Profile
	if profile == "" {
		profile = local.DefaultProfile
	}
	if err := local.ValidProfile(profile); err != nil {
		return nil, fmt.Errorf("OPENBASE_LOCAL_PROFILE: %w", err)
	}
	if r.Login != "" {
		if err := logins.Valid(r.Login); err != nil {
			return nil, err
		}
	}
	s := &session{h: h, name: r.Session, why: r.Why, anchor: r.Anchor, profile: profile, headed: r.Headed || r.Offscreen, offscreen: r.Offscreen, login: r.Login,
		used: time.Now(), refs: map[string]*refTable{}, prev: map[string]string{}, dialog: browser.DialogAnswer{Accept: true}}
	h.sessions[r.Session] = s
	return s, nil
}

// hostCommand reports the commands the host answers itself.
func hostCommand(cmd string) bool {
	return cmd == "stop" || cmd == "status" || cmd == "handback" || safeCommands[cmd]
}

// safeCommands decide safe-action holds; they need no session.
var safeCommands = map[string]bool{"pending": true, "approve": true, "reject": true}

// handback ends the handoff the caller's session waits on, from the
// agent's side. It does not wait for the session's lock: the handoff
// holds it.
func (h *Host) handback(r *local.RunRequest) *local.RunReply {
	h.mu.Lock()
	s := h.sessions[r.Session]
	var ch chan struct{}
	if s != nil {
		ch, s.handback = s.handback, nil
	}
	h.mu.Unlock()
	if ch == nil {
		return &local.RunReply{Error: fmt.Sprintf("no handoff is waiting in session %s", r.Session)}
	}
	close(ch)
	return &local.RunReply{Output: fmt.Sprintf("Handing back: the handoff in session %s ends now; its command prints what the session kept.", r.Session)}
}

// stop ends the caller's session.
func (h *Host) stop(r *local.RunRequest) *local.RunReply {
	h.mu.Lock()
	s := h.sessions[r.Session]
	delete(h.sessions, r.Session)
	left := len(h.sessions)
	h.mu.Unlock()
	if s == nil {
		return &local.RunReply{Output: fmt.Sprintf("No session %s to stop.", r.Session)}
	}
	tabs := s.end()
	msg := fmt.Sprintf("Stopped session %s and closed its %d tab(s).", r.Session, tabs)
	if left == 0 {
		msg += " No other session uses the browser: it closes in 20 s, and the daemon exits a minute later."
	}
	return &local.RunReply{Output: msg}
}

type statusInfo struct {
	Session  string   `json:"session"`
	Why      string   `json:"why"`
	Running  bool     `json:"running"`
	Browser  string   `json:"browser,omitempty"`
	Pid      int      `json:"browserPid,omitempty"`
	Headed   bool     `json:"headed"`
	Profile  string   `json:"profile"`
	Tabs     []tabRow `json:"tabs"`
	Daemon   int      `json:"daemonPid"`
	Sessions []string `json:"sessions"`
}

func (h *Host) statusData(r *local.RunRequest, s *session) statusInfo {
	st := statusInfo{Session: r.Session, Why: r.Why, Daemon: os.Getpid(), Tabs: []tabRow{}, Profile: r.Profile}
	if st.Profile == "" {
		st.Profile = local.DefaultProfile
	}
	h.mu.Lock()
	for name := range h.sessions {
		st.Sessions = append(st.Sessions, name)
	}
	h.mu.Unlock()
	sort.Strings(st.Sessions)
	if s != nil && s.b != nil && s.b.Alive() {
		st.Running, st.Browser, st.Pid, st.Headed, st.Profile = true, s.lease.Browser, s.lease.Pid, s.lease.Headed, s.profile
		st.Tabs = s.tabRows()
	}
	return st
}

func (h *Host) statusText(r *local.RunRequest, s *session) string {
	st := h.statusData(r, s)
	var b strings.Builder
	fmt.Fprintf(&b, "session: %s (from %s)\n", st.Session, st.Why)
	if st.Running {
		mode := "headless"
		if st.Headed {
			mode = "headed"
		}
		fmt.Fprintf(&b, "browser: %s (pid %d, %s, profile %s)\n", st.Browser, st.Pid, mode, st.Profile)
		fmt.Fprintf(&b, "tabs: %d\n", len(st.Tabs))
		for _, t := range st.Tabs {
			b.WriteString("  " + t.line() + "\n")
		}
	} else {
		b.WriteString("browser: not started for this session (the next page command starts it)\n")
	}
	fmt.Fprintf(&b, "daemon: pid %d, %d session(s)", st.Daemon, len(st.Sessions))
	return b.String()
}

// session is one caller's browser context and what its commands remember:
// refs, the last snapshot, and the console and network marks.
type session struct {
	h         *Host
	name      string
	why       string
	anchor    int
	profile   string
	headed    bool
	offscreen bool // headed, with its windows off the screen
	// login is the saved login profile (--profile) the session keeps its
	// cookies and storage in, or ""; synced is what the session last read
	// from or wrote to it.
	login  string
	synced browser.State
	// plainNoted: the session said once that its login profile is saved
	// unencrypted.
	plainNoted bool
	used       time.Time // guarded by h.mu
	// handback ends the handoff the session waits on; guarded by h.mu.
	handback chan struct{}

	mu       sync.Mutex // one command at a time
	closed   bool
	client   *local.Client
	b        *browser.Browser
	lease    local.Reply
	refs     map[string]*refTable // per tab
	prev     map[string]string    // the last snapshot per tab, for -D
	lastSnap string               // the tab of the latest snapshot
	logMark  int64
	netMark  int64
	viewport *browser.Viewport
	// headers and userAgent are what the session's tabs send in place of
	// the browser's own (header, useragent).
	headers   map[string]string
	userAgent string
	// dialog is how the session answers JavaScript dialogs.
	dialog browser.DialogAnswer
}

// end closes the session's browser context and its lease, and returns how
// many tabs it had.
func (s *session) end() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	n := 0
	if s.b != nil && s.login != "" && s.b.Alive() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s.save(ctx)
		cancel()
	}
	if s.b != nil {
		tabs, _ := s.b.Tabs()
		n = len(tabs)
		s.b.Close()
		s.b = nil
	}
	if s.client != nil {
		s.client.Close()
		s.client = nil
	}
	return n
}

// ensure connects the session to its browser: on its first command, and
// again when the browser exited or crashed. notes say what happened.
func (s *session) ensure(ctx context.Context, r *local.RunRequest) ([]string, error) {
	if s.b != nil && s.b.Alive() {
		return nil, nil
	}
	var notes []string
	if s.b != nil {
		s.b.Close()
		s.b = nil
		s.refs, s.prev, s.logMark, s.netMark = map[string]*refTable{}, map[string]string{}, 0, 0
		notes = append(notes, "note: the browser had closed (it exited or crashed) and started again: this session's earlier tabs, cookies and refs are gone.")
	}
	var rep local.Reply
	for attempt := 0; ; attempt++ {
		if s.client == nil || !s.client.Alive() {
			c, err := local.Dial(ctx, local.ClientOptions{Dir: s.h.dir, NoSpawn: true, Name: "openbase b session " + s.name + " (" + s.why + ")"})
			if err != nil {
				return notes, err
			}
			s.client = c
		}
		var err error
		rep, err = s.client.LeaseOffscreen(ctx, s.profile, s.headed, s.offscreen, r.Browser)
		if err == nil {
			break
		}
		if r.Browser == "" && r.BrowserError != "" {
			return notes, fmt.Errorf("no browser to start: %s", r.BrowserError)
		}
		if s.client.Alive() || attempt > 0 {
			return notes, err
		}
	}
	b, err := browser.ConnectContext(ctx, "b-"+s.name, rep.Endpoint, s.h.logger)
	if err != nil {
		return notes, fmt.Errorf("connect to the local browser: %w", err)
	}
	if tabs, _ := b.Tabs(); len(tabs) == 0 {
		if _, err := b.NewTab(ctx, "about:blank"); err != nil {
			b.Close()
			return notes, fmt.Errorf("open a tab: %w", err)
		}
	}
	b.AnswerDialogs(&s.dialog)
	if s.login != "" {
		st, err := logins.Load(s.h.dir, s.login)
		if err == nil {
			err = restore(ctx, b, st)
		}
		if err != nil {
			b.Close()
			return notes, fmt.Errorf("login profile %s: %w", s.login, err)
		}
		s.synced = st
		notes = append(notes, fmt.Sprintf("note: login profile %s: %d cookie(s) and the storage of %d site(s) restored", s.login, len(st.Cookies), len(st.Origins)))
	}
	s.b, s.lease = b, rep
	if s.viewport != nil {
		_ = b.SetViewport(ctx, "", s.viewport)
	}
	if len(s.headers) > 0 || s.userAgent != "" {
		if err := b.SetOverrides(ctx, s.overrides()); err != nil {
			notes = append(notes, "note: the session's headers and user agent could not be set again: "+err.Error())
		}
	}
	if rep.Note != "" {
		notes = append(notes, "note: "+rep.Note)
	}
	return notes, nil
}

// opening is the page a command loads into the active tab in place of its
// own, so that a crashed page there is not reloaded first.
func opening(args []string) browser.Opening {
	switch {
	case args[0] == "goto" && len(args) == 2:
		return browser.Opening{URL: NormalizeURL(args[1])}
	case args[0] == "back" || args[0] == "forward":
		return browser.Opening{URL: args[0]}
	}
	return browser.Opening{}
}

// run runs a page command.
func (s *session) run(ctx context.Context, r *local.RunRequest) (result, error) {
	notes, err := s.ensure(ctx, r)
	if err != nil {
		return result{notes: notes}, err
	}
	for _, n := range s.b.Recover(ctx, opening(r.Args)) {
		notes = append(notes, "note: "+n)
	}
	mark := s.b.DialogSeq()
	res, err := commands[r.Args[0]](ctx, s, r, r.Args[1:])
	res.notes = append(notes, res.notes...)
	if s.b != nil {
		for _, d := range s.b.Dialogs(mark) {
			res.notes = append(res.notes, dialogNote(d))
		}
		if s.login != "" && s.b.Alive() {
			if n := s.save(ctx); n != "" {
				res.notes = append(res.notes, n)
			}
		}
	}
	if err != nil && errors.Is(err, browser.ErrClosed) {
		// The browser went away during the command; the next one starts it.
		s.b.Close()
	}
	return res, err
}

// errorWords put the browse commands in place of the MCP tools that the
// browser package's messages name.
var errorWords = strings.NewReplacer(
	" (localhost is the browser's own machine: run `openbase tunnel <port>` on yours and attach it with tunnel_attach)", "",
	"open one with tabs action=open", "open one with `openbase b newtab [url]` or `openbase b goto <url>`",
	"list tabs with the tabs tool", "list them with `openbase b tabs`",
	"take a new snapshot", "run `openbase b snapshot` again",
	"take a full snapshot", "run `openbase b snapshot`",
	"take a snapshot", "run `openbase b snapshot`",
	"use select_option", "use `openbase b select`",
	"use upload_file", "use `openbase b upload`",
	"call handle_dialog (accept true or false) to answer it", "answer it with `openbase b dialog accept` or `openbase b dialog dismiss`",
	"use click", "use `openbase b click`",
)

// explain words a failed command for the agent reading it, with what to do
// next.
func (s *session) explain(err error) string {
	if errors.Is(err, browser.ErrClosed) {
		return "the browser closed during the command (it exited or crashed); run the command again: the next command starts the browser again, with fresh tabs"
	}
	msg := errorWords.Replace(err.Error())
	switch {
	case strings.Contains(msg, "ERR_CONNECTION_REFUSED"):
		msg += ": nothing is listening there; start the server or check the port"
	case strings.Contains(msg, "ERR_NAME_NOT_RESOLVED"):
		msg += ": check the host name"
	}
	if s.b != nil {
		_, active := s.b.Tabs()
		if t := s.refs[active]; t != nil {
			msg = t.named(msg)
		}
	}
	return msg
}
