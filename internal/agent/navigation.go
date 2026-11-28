// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/resmap"
)

// navHooks connects applyNavigation to the session: where to report refused
// requests and what to do when enforcement stops while the session runs.
type navHooks struct {
	report func(contract.NavigationViolation)
	lost   func(error)
}

type navHooksKey struct{}

func withNavHooks(ctx context.Context, h navHooks) context.Context {
	return context.WithValue(ctx, navHooksKey{}, h)
}

func hooksFrom(ctx context.Context) navHooks {
	h, _ := ctx.Value(navHooksKey{}).(navHooks)
	if h.report == nil {
		h.report = func(contract.NavigationViolation) {}
	}
	if h.lost == nil {
		h.lost = func(error) {}
	}
	return h
}

// interceptTypes are the targets whose requests the interceptor pauses.
// Workers and service workers fetch on their own, outside any page.
var interceptTypes = map[string]bool{"page": true, "iframe": true, "worker": true, "shared_worker": true, "service_worker": true, "webview": true}

// navigator holds one private CDP connection that enforces the parts of a
// navigation policy the proxy cannot see: URL paths of HTTPS requests and
// downloads.
type navigator struct {
	policy    *navpolicy.Policy
	pin       *pinned
	sign      *botSigner
	block     bool
	max       int64
	hooks     navHooks
	mux       *cdpMux
	ctx       context.Context
	mu        sync.Mutex
	downloads map[string]string // guid -> suggested file name
	canceled  map[string]bool
}

// applyNavigation enforces p on the browser at cdpEndpoint until ctx ends:
// it auto-attaches to every target (pages, frames, workers, service workers),
// pauses each request with the Fetch domain and fails the ones p refuses, and
// cancels downloads p blocks or that grow past its size cap. It returns once
// enforcement is in place. Call it again with a fresh ctx, after canceling
// the previous one, to apply a new policy. A nil p, or one with nothing for
// the browser to enforce, connects nothing.
func applyNavigation(ctx context.Context, cdpEndpoint string, p *contract.NavigationPolicy) error {
	return applyInterception(ctx, cdpEndpoint, p, nil, nil)
}

// applyInterception is applyNavigation with a resource map: the same Fetch
// interceptor checks the policy first, then answers mapped requests from pin
// (or records responses in record mode). One interceptor keeps the order of
// the two fixed; two CDP clients pausing the same request would not. sign,
// when set, signs the requests in its scope that continue to the network,
// last, after the policy and the map.
func applyInterception(ctx context.Context, cdpEndpoint string, p *contract.NavigationPolicy, pin *pinned, sign *botSigner) error {
	policy, err := navpolicy.Compile(p)
	if err != nil {
		return err
	}
	n := &navigator{policy: policy, pin: pin, sign: sign, block: p.BlockDownloads(), max: p.MaxDownloadBytes(), hooks: hooksFrom(ctx), ctx: ctx,
		downloads: map[string]string{}, canceled: map[string]bool{}}
	if !policy.URLRules() && !n.block && n.max == 0 && pin == nil && sign == nil {
		return nil
	}
	conn, err := wsrelay.Dial(ctx, cdpEndpoint, "", nil)
	if err != nil {
		return fmt.Errorf("navigation policy: %w", err)
	}
	conn.SetReadLimit(64 << 20)
	n.mux = &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: n.event}
	go func() {
		err := n.mux.read(ctx)
		_ = conn.CloseNow()
		if ctx.Err() == nil {
			n.hooks.lost(err)
		}
	}()
	setup := func() error {
		if n.block || n.max > 0 {
			behavior := "default"
			if n.block {
				behavior = "deny"
			}
			if err := n.mux.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": behavior, "eventsEnabled": true}, nil); err != nil {
				return err
			}
		}
		if policy.URLRules() || pin != nil || sign != nil {
			if err := n.mux.call(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
				return err
			}
			// The browser session's own interception covers what a target
			// requests before auto-attach reaches it: the first document
			// of Target.createTarget({url}) is fetched as the target is
			// created. A request is paused once, by one of the two.
			return n.mux.call(ctx, "", "Fetch.enable", map[string]any{"patterns": n.patterns()}, nil)
		}
		return nil
	}
	if err := setup(); err != nil {
		_ = conn.CloseNow()
		return fmt.Errorf("navigation policy: %w", err)
	}
	return nil
}

// event runs on the read loop, so anything that calls back into the
// browser continues on its own goroutine.
func (n *navigator) event(session, method string, params json.RawMessage) {
	switch method {
	case "Target.attachedToTarget":
		var v struct {
			SessionID          string
			TargetInfo         struct{ TargetID, Type string }
			WaitingForDebugger bool
		}
		if json.Unmarshal(params, &v) == nil {
			go n.attach(v.SessionID, v.TargetInfo.TargetID, v.TargetInfo.Type, v.WaitingForDebugger)
		}
	case "Fetch.requestPaused":
		var v pausedRequest
		if json.Unmarshal(params, &v) == nil {
			go n.paused(session, v)
		}
	case "Browser.downloadWillBegin":
		var v struct{ GUID, URL, SuggestedFilename string }
		if json.Unmarshal(params, &v) == nil {
			n.mu.Lock()
			n.downloads[v.GUID] = v.SuggestedFilename
			n.mu.Unlock()
			if n.block {
				go n.cancel(v.GUID, "downloads")
			}
		}
	case "Browser.downloadProgress":
		var v struct {
			GUID                      string
			TotalBytes, ReceivedBytes float64
			State                     string
		}
		if json.Unmarshal(params, &v) == nil && v.State == "inProgress" && n.max > 0 && (v.ReceivedBytes > float64(n.max) || v.TotalBytes > float64(n.max)) {
			go n.cancel(v.GUID, "maxDownloadBytes")
		}
	}
}

// patterns are the Fetch stages the interceptor pauses requests at.
func (n *navigator) patterns() []map[string]string {
	var patterns []map[string]string
	if n.policy.URLRules() || n.pin.serving() {
		patterns = append(patterns, map[string]string{"urlPattern": "*", "requestStage": "Request"})
	} else {
		// Signing alone pauses only the hosts it may sign for.
		patterns = append(patterns, n.sign.patterns()...)
	}
	if n.pin.recording() {
		patterns = append(patterns, map[string]string{"urlPattern": "*", "requestStage": "Response"})
	}
	return patterns
}

func (n *navigator) attach(session, target, kind string, waiting bool) {
	if interceptTypes[kind] {
		if err := n.mux.call(n.ctx, session, "Fetch.enable", map[string]any{"patterns": n.patterns()}, nil); err != nil {
			// A target that refused interception must not run unchecked. One
			// that already closed makes no requests, and closing fails then.
			_ = n.mux.call(n.ctx, "", "Target.closeTarget", map[string]any{"targetId": target}, nil)
			return
		}
		_ = n.mux.call(n.ctx, session, "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil)
	}
	if waiting {
		_ = n.mux.call(n.ctx, session, "Runtime.runIfWaitingForDebugger", nil, nil)
	}
}

// pausedRequest is the part of Fetch.requestPaused the interceptor reads.
// A response-stage pause carries the response status or error.
type pausedRequest struct {
	RequestID string
	Request   struct {
		URL, Method     string
		HasPostData     bool
		PostDataEntries []struct{ Bytes string }
		Headers         map[string]string
	}
	ResourceType        string
	ResponseStatusCode  int
	ResponseStatusText  string
	ResponseErrorReason string
	ResponseHeaders     []resmap.Header
}

func (n *navigator) paused(session string, v pausedRequest) {
	id, raw := v.RequestID, v.Request.URL
	if v.ResponseStatusCode != 0 || v.ResponseErrorReason != "" {
		// Response stage: only record mode asks for it.
		if !n.pin.capture(n.ctx, n.mux, session, v) {
			_ = n.mux.call(n.ctx, session, "Fetch.continueRequest", map[string]any{"requestId": id}, nil)
		}
		return
	}
	// Every rule of the policy applies here, domain rules included: a map
	// answer never reaches the proxy, which checks domains otherwise.
	if n.policy != nil {
		if d := n.policy.Check(raw); !d.Allowed() {
			// Report first, so the violation is recorded before the page sees the failure.
			n.hooks.report(contract.NavigationViolation{At: time.Now().UTC(), Kind: d.Kind, Source: contract.SourceBrowser, Target: reportURL(raw), Rule: d.Rule})
			_ = n.mux.call(n.ctx, session, "Fetch.failRequest", map[string]any{"requestId": id, "errorReason": "BlockedByClient"}, nil)
			return
		}
	}
	if n.pin.serving() && n.pin.answer(n.ctx, n.mux, session, v, n.hooks.report) {
		return
	}
	// Only a request that leaves for the network is signed. The headers
	// replace the request's own, so they carry them too; a redirect's next
	// hop is paused, checked and signed again on its own.
	if headers := n.sign.headers(raw, v.Request.Headers); headers != nil {
		if n.mux.call(n.ctx, session, "Fetch.continueRequest", map[string]any{"requestId": id, "headers": headers}, nil) == nil {
			return
		}
		// Chromium refused the headers: the request goes as it was, unsigned,
		// rather than staying paused.
	}
	_ = n.mux.call(n.ctx, session, "Fetch.continueRequest", map[string]any{"requestId": id}, nil)
}

func (n *navigator) cancel(guid, rule string) {
	n.mu.Lock()
	if n.canceled[guid] {
		n.mu.Unlock()
		return
	}
	n.canceled[guid] = true
	name := n.downloads[guid]
	n.mu.Unlock()
	_ = n.mux.call(n.ctx, "", "Browser.cancelDownload", map[string]any{"guid": guid}, nil)
	n.hooks.report(contract.NavigationViolation{At: time.Now().UTC(), Kind: contract.ViolationDownload, Source: contract.SourceDownload, Target: name, Rule: rule})
}

// defaultCDPFilter applies the rules every session gets (chrome: pages and the
// refused methods) when the policy has none of its own, or there is no egress
// proxy to hold one.
var defaultCDPFilter, _ = navpolicy.NewCDPFilter(nil)

// currentCDPFilter is the filter for the policy in force now. A capped
// session's downloads are pointed at the directory the agent collects from.
func (st *state) currentCDPFilter() *navpolicy.CDPFilter {
	f := defaultCDPFilter
	if st != nil && st.egress != nil {
		if r := st.egress.rules.Load(); r != nil && r.filter != nil {
			f = r.filter
		}
	}
	if st != nil && st.downloads != "" {
		f = f.WithDownloadDir(st.downloads)
	}
	return f
}

// cdpFilter returns the command filter for CDP clients. Every session gets
// one, egress proxy or not. Each message is checked against the policy current
// when it arrives; onDownload, when set, hears the download behavior each
// forwarded setDownloadBehavior command sets, as the filter decoded it.
// timing is the connection's wire timer, nil for none.
func (st *state) cdpFilter(onDownload func(string), timing *connTiming) wsrelay.Filter {
	return func(msg []byte) ([]byte, []byte) {
		if st != nil {
			if name := cdpMethod(msg); name != "" {
				st.methods.add(name)
			}
			if t := timing.get(true); t != nil {
				t.command(msg)
			}
		}
		forward, reply, refused, download := st.currentCDPFilter().Inspect(msg)
		if refused != nil && st != nil && st.violations != nil {
			st.violations.add(contract.NavigationViolation{At: time.Now().UTC(), Kind: refused.Kind, Source: contract.SourceBrowser, Target: reportURL(refused.Target), Rule: refused.Rule})
		}
		if download != "" && onDownload != nil {
			onDownload(download)
		}
		return forward, reply
	}
}

// cdpOversize checks a client message too large to parse against the policy
// current when it arrives (see navpolicy.CDPFilter.Oversize).
func (st *state) cdpOversize() func([]byte) bool {
	return st.currentCDPFilter().Oversize()
}

// reportURL drops credentials, query and fragment, which can carry secrets.
func reportURL(raw string) string {
	if u, err := navpolicy.ParseURL(raw); err == nil {
		return u.String()
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	if scheme, rest, ok := strings.Cut(raw, "://"); ok {
		if at := strings.IndexByte(rest, '@'); at >= 0 && at < strings.IndexByte(rest+"/", '/') {
			rest = rest[at+1:]
		}
		raw = scheme + "://" + rest
	}
	return raw
}

const (
	violationLimit = 1000
	violationBatch = 100
	targetLimit    = 2048
)

// violations queues refused destinations and sends them to the control
// plane in batches. Past violationLimit per session it only counts.
type violations struct {
	st      *state
	url     string
	mu      sync.Mutex
	pending []contract.NavigationViolation
	queued  int
	dropped int64
	send    sync.Mutex
}

func newViolations(st *state, target string) *violations {
	return &violations{st: st, url: target}
}

// target is where reports go: a claimed pooled agent reports for the session
// that claimed it, since it was started without one.
func (v *violations) target() string {
	if u := v.st.who().ViolationsURL; u != "" {
		return u
	}
	return v.url
}

func (v *violations) add(x contract.NavigationViolation) {
	if v == nil {
		return
	}
	x.Target = truncate(x.Target, targetLimit)
	x.Rule = truncate(x.Rule, targetLimit)
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, p := range v.pending {
		if p.Kind == x.Kind && p.Source == x.Source && p.Target == x.Target && p.Rule == x.Rule {
			return
		}
	}
	if v.queued >= violationLimit {
		v.dropped++
		return
	}
	v.queued++
	v.pending = append(v.pending, x)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// flush sends everything queued. On failure the batch stays queued.
func (v *violations) flush(ctx context.Context) error {
	if v == nil || v.target() == "" {
		return nil
	}
	v.send.Lock()
	defer v.send.Unlock()
	for {
		v.mu.Lock()
		batch := v.pending[:min(len(v.pending), violationBatch)]
		dropped := v.dropped
		v.mu.Unlock()
		if len(batch) == 0 && dropped == 0 {
			return nil
		}
		if err := v.post(ctx, batch, dropped); err != nil {
			return err
		}
		v.mu.Lock()
		v.pending = v.pending[len(batch):]
		v.dropped -= dropped
		v.mu.Unlock()
	}
}

func (v *violations) post(ctx context.Context, batch []contract.NavigationViolation, dropped int64) error {
	target, err := v.st.controlURL(v.target())
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"violations": batch, "dropped": dropped})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+v.st.who().Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("violation report failed")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("violation report returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (v *violations) run(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			// Reports stay queued on failure; log each change of state once.
			err := v.flush(ctx)
			if err != nil && !failing && ctx.Err() == nil {
				v.st.log.Warn("navigation violations could not be reported; retrying", "error", err)
			} else if err == nil && failing {
				v.st.log.Info("navigation violations reported again")
			}
			failing = err != nil
		}
	}
}
