// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/netguard"
)

// Failover (docs/mcp.md, "When the server stops answering"): when the OpenBase
// server stops answering a bridge, the bridge tries it again for about
// failoverWait, then serves the page tools on this machine's browser under the
// same names, and goes back to the server only at the next session_create.

// failoverWait bounds how long a call waits for the server to answer again
// before the bridge serves it on this machine's browser.
var failoverWait = 10 * time.Second

// failoverFirstPause is the first pause between attempts; it doubles.
var failoverFirstPause = 250 * time.Millisecond

// switchBackWait bounds the check, at session_create, that the server
// answers again.
var switchBackWait = 3 * time.Second

// callCheckAfter is how long a call waits for the server's answer before
// the bridge checks, with a ping on the same MCP session, that the server
// still answers at all; it checks again after each such interval.
// callCheckWait bounds that ping. A server that does not answer it is
// treated as gone: a half-open connection (the laptop slept, the network
// changed), a dead SSH forward or a wedged server. A long call (wait_for,
// wait_for_human) on a server that answers pings keeps waiting.
var (
	callCheckAfter = 20 * time.Second
	callCheckWait  = 10 * time.Second
)

// errStalled is a call cut short because the server stopped answering
// while it waited.
var errStalled = errors.New("the server stopped answering while the call waited (a ping on the same connection got no answer)")

// fallback serves calls on this machine while the server is unreachable.
type fallback interface {
	// ready is nil when it can serve: a browser is installed here.
	ready() error
	// tools are the tools it serves, with their schemas.
	tools() []*sdk.Tool
	serves(name string) bool
	call(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult
	// end ends its browser session, if one is open.
	end(ctx context.Context)
	close()
}

// failState says where the bridge serves the page tools.
type failState struct {
	on     bool   // on this machine's browser
	why    string // why it switched
	told   bool   // the agent was told
	reopen string // the server session's page, opened here before the first local call
	// exit is set when the switch came from the home exit being offline:
	// pages load here only as that exit would carry them (ports 80, 443).
	exit bool
	// startup is set when the server did not answer as the bridge started;
	// used once a call was served here. A start-up switch that served
	// nothing ends as soon as the server answers.
	startup, used bool
}

// localFallback is local mode serving the page and session tools for a
// bridge.
type localFallback struct{ l *localSide }

func newLocalFallback(o LocalOptions) (*localFallback, error) {
	o.Remote = nil
	if o.Mode == "" {
		o.Mode = ModeLocal
	}
	l, err := newLocal(o)
	if err != nil {
		return nil, err
	}
	return &localFallback{l: l}, nil
}

func (f *localFallback) ready() error {
	_, err := local.Find()
	return err
}

func (f *localFallback) serves(name string) bool {
	return (localTools[name] || localOwn[name]) && f.l.tools[name] != nil
}

func (f *localFallback) tools() []*sdk.Tool {
	var out []*sdk.Tool
	for _, name := range f.l.order {
		if f.serves(name) && f.l.listed[name] {
			out = append(out, listed(f.l.o.ToolProfile, f.l.tools[name].t))
		}
	}
	return out
}

func (f *localFallback) call(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult {
	r := *req
	p := sdk.CallToolParamsRaw{Name: name, Arguments: args}
	if req.Params != nil {
		p = *req.Params
		p.Name, p.Arguments = name, args
	}
	r.Params = &p
	res, err := f.l.handler(name)(ctx, &r)
	if err != nil {
		return stamp(toolText(true, err.Error()), ModeLocal, localModeLine)
	}
	return res
}

func (f *localFallback) end(ctx context.Context) { f.l.endLocal(ctx) }

func (f *localFallback) close() { f.l.close() }

// sendTool calls a tool on the server. ran is false when the call cannot
// have run there: its request was never written to a connection (the dial
// failed, or the MCP connection had already failed), or the server refused
// the MCP session it came on. Any other failure may have run it.
//
// While the call waits, sendTool pings the server every callCheckAfter; when
// a ping gets no answer it ends the call with errStalled, which counts as
// the server not answering.
func sendTool(ctx context.Context, remote *sdk.ClientSession, p *sdk.CallToolParams) (res *sdk.CallToolResult, ran bool, err error) {
	var wrote atomic.Bool
	tctx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) {
		if i.Err == nil {
			wrote.Store(true)
		}
	}})
	tctx, st := withStatus(tctx)
	cctx, cancel := context.WithCancelCause(tctx)
	defer cancel(nil)
	stopWatch := watchCall(ctx, remote, func() { cancel(errStalled) })
	res, err = remote.CallTool(cctx, p)
	stopWatch()
	if err == nil {
		return res, true, nil
	}
	if errors.Is(context.Cause(cctx), errStalled) && ctx.Err() == nil {
		err = fmt.Errorf("%w (%w)", errStalled, err)
	} else {
		err = answer(err, st)
	}
	return nil, wrote.Load() && !errors.Is(err, sdk.ErrSessionMissing), err
}

// watchCall pings the server every callCheckAfter while a call waits, and
// calls stall once a ping gets no answer. The returned stop ends the
// watching and waits for it.
func watchCall(ctx context.Context, remote *sdk.ClientSession, stall func()) (stop func()) {
	after, wait := callCheckAfter, callCheckWait
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(after)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-t.C:
			}
			if !answers(wctx, remote, wait) {
				if wctx.Err() == nil {
					stall()
				}
				return
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// answers reports whether the server answers a ping within wait. Any answer
// counts, an error status or a JSON-RPC error included.
func answers(ctx context.Context, remote *sdk.ClientSession, wait time.Duration) bool {
	pctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	pctx, st := withStatus(pctx)
	err := answer(remote.Ping(pctx, nil), st)
	if err == nil {
		return true
	}
	var a *answered
	var je *jsonrpc.Error
	return errors.As(err, &a) || (errors.As(err, &je) && je.Code != errRejected)
}

// statusKey carries an *httpStatus in a request's context: keyTransport
// records there the HTTP status the server answered the request with.
type statusKey struct{}

// httpStatus is the last error status (300 and up) a call's requests got.
type httpStatus struct{ code atomic.Int32 }

func withStatus(ctx context.Context) (context.Context, *httpStatus) {
	st := &httpStatus{}
	return context.WithValue(ctx, statusKey{}, st), st
}

// recordStatus notes an error status for the request's call, if it has a
// place for one.
func recordStatus(ctx context.Context, code int) {
	if code < 300 {
		return
	}
	if st, ok := ctx.Value(statusKey{}).(*httpStatus); ok {
		st.code.Store(int32(code)) // #nosec G115 -- an HTTP status
	}
}

// answered is a call the server, or a proxy in front of it, answered with
// an HTTP error status: an answer, not an outage, so the call is neither
// sent again nor served on this machine.
type answered struct {
	status int
	err    error
}

func (e *answered) Error() string {
	msg := fmt.Sprintf("the server answered HTTP %d %s", e.status, http.StatusText(e.status))
	if e.status == http.StatusRequestEntityTooLarge {
		msg += " (the call is too large for it: make it smaller; for upload_file, use a smaller file)"
	}
	return msg + ": " + e.err.Error()
}

func (e *answered) Unwrap() error { return e.err }

// answer is err as an *answered when its request got an error status, but
// not 502, 503 or 504: a gateway that could not reach the server, or a
// server that cannot serve, is an outage.
func answer(err error, st *httpStatus) error {
	if err == nil || errors.Is(err, sdk.ErrSessionMissing) {
		// The server forgot the MCP session (it restarted): not an answer.
		return err
	}
	c := int(st.code.Load())
	switch {
	case c == 0, c == http.StatusBadGateway, c == http.StatusServiceUnavailable, c == http.StatusGatewayTimeout:
		// No status, or a gateway with nothing behind it: the connection
		// broke rather than the server answering.
		return err
	case c == http.StatusNotFound && errors.Is(err, sdk.ErrConnectionClosed):
		// A closed connection after 404 is the server not knowing the
		// session, as after a restart.
		return err
	default:
		// The SDK closes the connection after an error status on a call,
		// so a closed connection with a status the server sent is still
		// the server's answer.
		return &answered{status: c, err: err}
	}
}

// unreachable reports whether a call's error means the server did not
// answer: a refused or reset connection, EOF, a timeout, a dropped MCP
// connection, a server that stopped answering pings while a call waited, or
// a gateway in front of it that could not reach it (502, 503, 504). A
// JSON-RPC error, any other HTTP status (a refused key, 429, 413, 500...)
// and the caller giving up are answers, not outages.
func unreachable(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var a *answered
	if errors.As(err, &a) {
		return false
	}
	var we *jsonrpc.Error
	if errors.As(err, &we) && we.Code != errRejected {
		return false
	}
	l := strings.ToLower(err.Error())
	if statusCode(l, "401") || statusCode(l, "403") || strings.Contains(l, "unauthorized") || strings.Contains(l, "forbidden") {
		return false
	}
	return true
}

// repeatable reports whether a call may be sent again after a failure that
// may have run it: it only reads (the server marks such tools read-only), or
// it loads a URL, which leaves the browser where one load would. back,
// forward and reload are not repeatable: twice is not once.
func repeatable(readOnly map[string]bool, name string, args json.RawMessage) bool {
	switch name {
	case "navigate":
		return plainURL(args) != ""
	case "tabs":
		return !drives(name, args)
	case "wait_for", statusName:
		return true
	}
	return readOnly[name]
}

// plainURL is navigate's url when it loads a web page (http, https or
// about:blank), "" otherwise: back, forward, reload, none, or a URL that
// runs code or reads something other than the web (javascript:, data:,
// file:...). Only such a load leaves the browser where one load would.
func plainURL(args json.RawMessage) string {
	var in struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(args, &in) != nil {
		return ""
	}
	u := strings.TrimSpace(in.URL)
	if !webPage(u) {
		return ""
	}
	return u
}

// webPage reports whether u is an http or https URL with a host, or
// about:blank. The check is an allowlist: anything it cannot read is not a
// web page.
func webPage(u string) bool {
	if strings.EqualFold(u, "about:blank") {
		return true
	}
	p, err := url.Parse(u)
	if err != nil {
		return false
	}
	switch strings.ToLower(p.Scheme) {
	case "http", "https":
		return p.Host != ""
	}
	return false
}

// errRejected is the code of the SDK's error for a message its transport
// could not deliver or get an answer to (jsonrpc2.ErrRejected): the HTTP
// request failed, which is not the server's answer.
const errRejected = -32005

// lostSession reports an error after which the MCP session cannot carry
// calls: the server forgot it (it restarted) or the connection broke.
func lostSession(err error) bool {
	return errors.Is(err, sdk.ErrSessionMissing) || errors.Is(err, sdk.ErrConnectionClosed)
}

// outcomeUnknown is a call that was sent to the server, may have run there
// and was not sent again, because running it twice could act twice.
type outcomeUnknown struct {
	name string
	err  error
	back bool // the server answers again
}

func (e *outcomeUnknown) Error() string {
	return fmt.Sprintf("the connection to the OpenBase server dropped after %s was sent (%v), so it may or may not have run. It was not sent again, because running it twice could act twice: take a snapshot to see the page before you repeat it", e.name, e.err)
}

func (e *outcomeUnknown) Unwrap() error { return e.err }

// retryRemote is called after a call failed because the server did not
// answer. It tries again with growing pauses for up to failoverWait, on the
// same MCP session while the server still knows it (so the connection keeps
// its current browser session), else on a new one. When the server answers
// again it sends the call again if that is safe (ran is false or the call is
// repeatable) and returns the result; else it returns an *outcomeUnknown.
// When the server stays silent it returns the last error.
func (br *bridge) retryRemote(ctx context.Context, remote *sdk.ClientSession, p *sdk.CallToolParams, args json.RawMessage, ran bool, first error) (*sdk.CallToolResult, error) {
	readOnly := br.readOnlyTools()
	again := !ran || repeatable(readOnly, p.Name, args)
	if lostSession(first) {
		remote = nil
	}
	last := first
	deadline := time.Now().Add(failoverWait)
	pause := failoverFirstPause
	for {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(pause, left)):
		}
		pause *= 2
		left = time.Until(deadline)
		if left <= 0 {
			break
		}
		cctx, cancel := context.WithTimeout(ctx, left)
		var err error
		switch {
		case remote == nil:
			remote, err = br.connect(cctx)
		case !again:
			// Whether the server answers, without sending the call. An
			// error status is an answer.
			pctx, st := withStatus(cctx)
			if err = answer(remote.Ping(pctx, nil), st); err != nil && lostSession(err) {
				remote = nil
			}
			var a *answered
			if errors.As(err, &a) {
				err = nil
			}
		}
		cancel()
		if err != nil {
			last = err
			continue
		}
		if !again {
			return nil, &outcomeUnknown{name: p.Name, err: last, back: true}
		}
		res, ran2, err := sendTool(ctx, remote, p)
		if err == nil {
			return res, nil
		}
		if !unreachable(ctx, err) {
			return nil, err
		}
		last = err
		if lostSession(err) {
			remote = nil
		}
		if ran2 && !repeatable(readOnly, p.Name, args) {
			// It may have run on this attempt.
			again = false
		}
	}
	if !again {
		return nil, &outcomeUnknown{name: p.Name, err: last}
	}
	return nil, last
}

// readOnlyTools are the server's tools marked read-only.
func (br *bridge) readOnlyTools() map[string]bool {
	br.mu.Lock()
	defer br.mu.Unlock()
	out := make(map[string]bool, len(br.readOnly))
	for k, v := range br.readOnly {
		out[k] = v
	}
	return out
}

// canFallBack is nil when the bridge can serve calls on this machine.
func (br *bridge) canFallBack() error {
	if br.fb == nil {
		return errors.New("OPENBASE_FALLBACK=off")
	}
	if err := br.fb.ready(); err != nil {
		return fmt.Errorf("no browser on this machine to fall back to: %w", err)
	}
	return nil
}

// switchLocal makes this machine's browser serve the page tools from now
// until the next session_create that finds the server answering.
func (br *bridge) switchLocal(why string) {
	br.mu.Lock()
	defer br.mu.Unlock()
	if br.fail.on {
		return
	}
	br.fail = failState{on: true, why: why, reopen: br.page}
	br.o.Logger.Warn("OpenBase server unreachable; serving on this machine's browser", "server", br.o.BaseURL, "why", why)
}

// switchNote is the one line that tells the agent about the switch, the
// first time a call is served here.
func (br *bridge) switchNote(why string) string {
	return fmt.Sprintf("Switched to this machine's browser: %s. The same tools work here, but the server session's tabs, cookies and logins are not here; the bridge goes back to the server at the next session_create once it answers.", why)
}

// serveLocal serves a call on this machine's browser, after a switch.
func (br *bridge) serveLocal(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult {
	br.mu.Lock()
	note, reopen, exitRules := "", "", br.fail.exit
	if !br.fail.told {
		br.fail.told = true
		note = br.switchNote(br.fail.why)
		reopen, br.fail.reopen = br.fail.reopen, ""
	}
	br.mu.Unlock()
	if name == "navigate" {
		var in struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(args, &in)
		if why := br.refusedHere(ctx, in.URL, exitRules); why != "" {
			return stamp(toolText(true, joinLines(note, "Not opened on this machine's browser: "+why+".")), ModeLocal, localModeLine)
		}
	}
	if reopen != "" && br.refusedHere(ctx, reopen, exitRules) != "" {
		reopen = ""
	}
	if !br.fb.serves(name) {
		// A server-only tool: the server may answer it by now.
		res, err := br.tryServer(ctx, req, name, args)
		if err != nil {
			msg := fmt.Sprintf("%s needs the OpenBase server", name)
			if why := RemoteOnly[name]; why != "" {
				msg += " (" + why + ")"
			}
			msg += fmt.Sprintf(", and the one at %s does not answer: %v. This machine's browser serves the page tools meanwhile.", br.o.BaseURL, err)
			return stamp(toolText(true, joinLines(note, msg)), ModeLocal, localModeLine)
		}
		return noteFirst(stamp(res, ModeRemote, "mode: remote (OpenBase server at "+br.o.BaseURL+")"), note)
	}
	args = localArgs(args)
	br.mu.Lock()
	br.fail.used = true
	br.mu.Unlock()
	if reopen != "" && name != "navigate" && name != "session_create" {
		raw, _ := json.Marshal(map[string]string{"url": reopen})
		if r := br.fb.call(ctx, req, "navigate", raw); r != nil && !r.IsError {
			note += " Reopened " + reopen + " here."
		}
	}
	return noteFirst(br.fb.call(ctx, req, name, args), note)
}

// tryServer sends a server-only tool to the server once, without waiting
// for it as callRemote does: the page tools already run here.
func (br *bridge) tryServer(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) (*sdk.CallToolResult, error) {
	p, err := br.params(req, name, args)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, switchBackWait)
	remote, err := br.connect(cctx)
	cancel()
	if err != nil {
		return nil, err
	}
	res, ran, err := sendTool(ctx, remote, p)
	if err != nil && ran && unreachable(ctx, err) && !repeatable(br.readOnlyTools(), name, args) {
		return nil, &outcomeUnknown{name: name, err: err}
	}
	return res, err
}

// short is the innermost part of an error's text: "connection refused"
// rather than the whole chain of what was being done.
func short(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && i+2 < len(s) {
		return strings.TrimSpace(s[i+2:])
	}
	return s
}

// exitErrName is the network error a navigate through an exit failed with.
func exitErrName(res *sdk.CallToolResult) string {
	if strings.Contains(contentText(res), "ERR_PROXY_CONNECTION_FAILED") {
		return "net::ERR_PROXY_CONNECTION_FAILED"
	}
	return "net::ERR_TUNNEL_CONNECTION_FAILED"
}

// localArgs drops what only the server understands: its session ids (local
// mode has one session) and session_create's where.
func localArgs(args json.RawMessage) json.RawMessage {
	var in map[string]json.RawMessage
	if json.Unmarshal(args, &in) != nil || in == nil {
		return args
	}
	_, sid := in["sessionId"]
	_, where := in["where"]
	if !sid && !where {
		return args
	}
	delete(in, "sessionId")
	delete(in, "where")
	out, err := json.Marshal(in)
	if err != nil {
		return args
	}
	return out
}

// noteFirst puts note first in a result.
func noteFirst(res *sdk.CallToolResult, note string) *sdk.CallToolResult {
	if note == "" || res == nil {
		return res
	}
	// Clients join text blocks with nothing between them: the note goes on
	// its own line at the head of the first one.
	if len(res.Content) > 0 {
		if t, ok := res.Content[0].(*sdk.TextContent); ok {
			t.Text = note + "\n" + t.Text
			return res
		}
	}
	res.Content = append([]sdk.Content{&sdk.TextContent{Text: note + "\n"}}, res.Content...)
	return res
}

// switchBack is called by session_create while the bridge serves locally:
// when the server answers again, it ends the local session and returns the
// note for the result, and ok; else ok is false and the session is local.
func (br *bridge) switchBack(ctx context.Context) (note string, ok bool) {
	cctx, cancel := context.WithTimeout(ctx, switchBackWait)
	defer cancel()
	br.mu.Lock()
	down := br.down
	br.mu.Unlock()
	if down != nil {
		if br.goOnline(cctx) != nil {
			return "", false
		}
	} else if _, err := br.connect(cctx); err != nil {
		return "", false
	}
	br.fb.end(ctx)
	br.mu.Lock()
	br.fail = failState{}
	br.mu.Unlock()
	br.stamped.Store(false)
	br.o.Logger.Warn("OpenBase server answers again; new sessions run there", "server", br.o.BaseURL)
	return fmt.Sprintf("Back on the OpenBase server at %s: this session runs there; the local session ended.", br.o.BaseURL), true
}

// exitDown reports a navigate that failed because the bridge's home exit is
// offline: the server says so in the result's metadata (exitStateMeta), as
// it knows which exits are connected. This machine is that exit's network,
// so its own browser can load the page from the same address. A paused exit,
// or one that refused the address or could not reach it, is not offline:
// those refusals are deliberate and stand, and a server that does not say
// is never read as offline.
func (br *bridge) exitDown(res *sdk.CallToolResult) bool {
	if br.o.Exit == "" || res == nil || !res.IsError {
		return false
	}
	m, _ := res.Meta[exitStateMeta].(map[string]any)
	return m != nil && m["name"] == br.o.Exit && m["state"] == exitOffline
}

// refusedHere says why this machine's browser does not load raw while the
// bridge serves for an unreachable server or exit, or "" when it may: only
// http and https pages (and about:blank, back, forward, reload), never a
// private, LAN, loopback, link-local or metadata address, nor an address of
// this machine, checked on every address the name resolves to; loopback is
// allowed for a port tunnel_open serves. With exitRules (the home exit is
// offline) also only ports 80 and 443, as the exit carries.
func (br *bridge) refusedHere(ctx context.Context, raw string, exitRules bool) string {
	u := strings.TrimSpace(raw)
	switch strings.ToLower(u) {
	case "", "back", "forward", "reload", "about:blank":
		return ""
	}
	if !strings.Contains(u, "://") {
		// The address alone, read as https; one that is not (javascript:,
		// data:) does not parse as a host.
		u = "https://" + u
	}
	p, err := url.Parse(u)
	if err != nil || p.Hostname() == "" {
		return "only http and https pages load here while the OpenBase server does not serve them"
	}
	scheme := strings.ToLower(p.Scheme)
	if scheme != "http" && scheme != "https" {
		return "only http and https pages load here while the OpenBase server does not serve them"
	}
	port := 443
	if scheme == "http" {
		port = 80
	}
	if s := p.Port(); s != "" {
		if port, err = strconv.Atoi(s); err != nil || port < 1 || port > 65535 {
			return "the port is not valid"
		}
	}
	if exitRules && port != 80 && port != 443 {
		return fmt.Sprintf("the home exit %q carries only ports 80 and 443, so this machine, its network, does not load port %d for it", br.o.Exit, port)
	}
	host := strings.TrimSuffix(p.Hostname(), ".")
	var ips []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else if numericHost(host) {
		// A browser reads 3232235777, 0xC0A80101 or 192.168.1 as an IPv4
		// address; only the plain dotted form is checked here.
		return fmt.Sprintf("%s is an IPv4 address in a form this machine's browser does not open for the OpenBase server", host)
	} else {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, err = br.lookup(lctx, host)
		cancel()
		if err != nil || len(ips) == 0 {
			return fmt.Sprintf("%s did not resolve on this machine", host)
		}
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if ip.IsLoopback() && !exitRules && br.tunnelled(port) {
			continue
		}
		if fallbackGuard.Denied(ip) || ip.IsLoopback() || ip.IsUnspecified() || br.ownAddress(ip) {
			return fmt.Sprintf("%s is a private, local or reserved address (%s), which this machine's browser does not open for the OpenBase server", host, ip)
		}
	}
	return ""
}

// numericHost reports whether a browser would read host as an IPv4
// address: its last label is a number (decimal, octal or hex), as the URL
// standard has it.
func numericHost(host string) bool {
	labels := strings.Split(host, ".")
	last := strings.ToLower(labels[len(labels)-1])
	if last == "" {
		return false
	}
	if h, ok := strings.CutPrefix(last, "0x"); ok {
		last = h
		return strings.Trim(last, "0123456789abcdef") == ""
	}
	return strings.Trim(last, "0123456789") == ""
}

// fallbackGuard holds the ranges refused to the fallback: the ones the
// server refuses for its own requests.
var fallbackGuard = func() *netguard.Guard {
	g, err := netguard.New(nil)
	if err != nil {
		panic(err)
	}
	return g
}()

// lookup resolves a host name for refusedHere.
func (br *bridge) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if br.o.lookup != nil {
		return br.o.lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// tunnelled reports whether tunnel_open serves port from this bridge.
func (br *bridge) tunnelled(port int) bool {
	br.mu.Lock()
	defer br.mu.Unlock()
	_, ok := br.tunnels[port]
	return ok
}

// ownAddress reports whether ip is an address of one of this machine's
// interfaces (its LAN address, say).
func (br *bridge) ownAddress(ip netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if own, ok := netip.AddrFromSlice(n.IP); ok && own.Unmap() == ip {
				return true
			}
		}
	}
	return false
}

// leaveStartupFallback ends a switch made because the server did not
// answer as the bridge started, once the server answers, when nothing was
// served here yet: there is no local state to keep. It reports whether it
// did.
func (br *bridge) leaveStartupFallback() bool {
	br.mu.Lock()
	ok := br.fail.on && br.fail.startup && !br.fail.used && br.down == nil
	if ok {
		br.fail = failState{}
	}
	br.mu.Unlock()
	if ok {
		br.o.Logger.Warn("OpenBase server answers; calls go there", "server", br.o.BaseURL)
	}
	return ok
}

// recovering turns a panic while serving a request into an error for that
// request, logged with its stack, so one bad call never ends the MCP server
// (an MCP client shows only "connection closed" and does not restart it).
func recovering(log *slog.Logger) sdk.Middleware {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (res sdk.Result, err error) {
			defer func() {
				p := recover()
				if p == nil {
					return
				}
				log.Error("recovered from a panic serving an MCP request", "method", method, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				if method == "tools/call" {
					res, err = toolText(true, fmt.Sprintf("OpenBase hit an internal error serving this call (%v) and recovered; the MCP server keeps running. Try the call again.", p)), nil
					return
				}
				res, err = nil, fmt.Errorf("internal error: %v", p)
			}()
			return next(ctx, method, req)
		}
	}
}

// logPanic, deferred at the top of a goroutine, logs a panic instead of
// ending the process.
func logPanic(log *slog.Logger, what string) {
	if p := recover(); p != nil {
		log.Error("recovered from a panic", "in", what, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
	}
}
