// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// challengeWorld is the isolated world the detector runs in: the page's
// own scripts cannot see it, and running it needs no Runtime.enable.
const challengeWorld = "__openbase_challenges"

// challengeInterval is how often a stealth session's pages are checked.
const challengeInterval = 2 * time.Second

// detectSource finds the CAPTCHAs and bot challenges in a document from
// what the DOM shows (frames, widgets, interstitial markup); the page's
// globals are not visible from the isolated world it runs in.
const detectSource = `(() => {
  const out = [];
  const q = (s) => document.querySelector(s);
  const box = (el) => {
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0 ? { x: r.x, y: r.y, width: r.width, height: r.height } : null;
  };
  const add = (vendor, kind, el, siteKey) => out.push({ vendor, kind, box: box(el), siteKey: siteKey || "" });
  const frames = [...document.querySelectorAll("iframe")].map((f) => [f, f.src || f.getAttribute("src") || ""]);
  const frame = (re) => frames.find(([, s]) => re.test(s));
  const key = (s, name) => {
    try {
      const u = new URL(s, location.href);
      return u.searchParams.get(name) || new URLSearchParams(u.hash.slice(1)).get(name) || "";
    } catch (e) { return ""; }
  };
  const cfPage = q("#challenge-form, #challenge-running, #challenge-stage, #challenge-success-text, #cf-challenge-running") ||
    (/^(Just a moment|Attention Required|One more step)/i.test(document.title) && q("script[src*='/cdn-cgi/challenge-platform/']"));
  if (cfPage) add("cloudflare", "interstitial", q("#challenge-stage, #challenge-form, .main-content, main") || document.body, "");
  else {
    const t = q(".cf-turnstile, [data-sitekey][class*='turnstile']") || (q("input[name='cf-turnstile-response']") || {}).parentElement;
    const tf = frame(/challenges\.cloudflare\.com\/.*turnstile|challenges\.cloudflare\.com\/cdn-cgi\/challenge-platform/);
    if (t || tf) add("cloudflare", "widget", t || tf[0], (t && t.getAttribute && t.getAttribute("data-sitekey")) || (tf ? key(tf[1], "k") : ""));
  }
  const ra = frame(/\/recaptcha\/(api2|enterprise)\/anchor/);
  const rb = frame(/\/recaptcha\/(api2|enterprise)\/bframe/);
  const rw = q(".g-recaptcha[data-sitekey]");
  if (rb && box(rb[0]) && box(rb[0]).height > 100) add("recaptcha", "puzzle", rb[0], key(rb[1], "k") || (ra ? key(ra[1], "k") : ""));
  else if (ra && ra[0].closest(".grecaptcha-badge")) add("recaptcha", "invisible", null, key(ra[1], "k"));
  else if (ra || rw) add("recaptcha", "widget", ra ? ra[0] : rw, (ra && key(ra[1], "k")) || (rw && rw.getAttribute("data-sitekey")) || "");
  const hc = frames.filter(([, s]) => /hcaptcha\.com\/.*(frame=checkbox|frame=challenge|hcaptcha\.html)/.test(s));
  const hw = q(".h-captcha[data-sitekey]");
  const hp = hc.find(([f, s]) => /frame=challenge/.test(s) && box(f) && box(f).height > 100);
  if (hp) add("hcaptcha", "puzzle", hp[0], key(hp[1], "sitekey"));
  else if (hc.length || hw) {
    const cb = hc.find(([, s]) => /frame=checkbox/.test(s));
    add("hcaptcha", "widget", cb ? cb[0] : hw, (cb && key(cb[1], "sitekey")) || (hw && hw.getAttribute("data-sitekey")) || "");
  }
  const dd = frame(/captcha-delivery\.com\/(captcha|interstitial)/);
  if (dd) add("datadome", /interstitial/.test(dd[1]) ? "interstitial" : "puzzle", dd[0], "");
  const px = q("#px-captcha, #px-captcha-wrapper, [id^='px-captcha']") || (frame(/px-cdn\.net\/.*captcha|perimeterx\.net\/.*captcha|captcha\.px-cloud\.net/) || [])[0];
  if (px) add("perimeterx", /denied|blocked/i.test(document.title) || q("#px-captcha-wrapper") ? "interstitial" : "widget", px, "");
  return out;
})()`

// challenges detects CAPTCHAs and bot challenges on the session's pages
// (docs/stealth.md). For a stealth session it checks every few seconds
// and reports what appears and goes to the control plane, which sends the
// session.challenge webhooks; any session can be checked on demand.
type challenges struct {
	st       *state
	endpoint string

	mu       sync.Mutex
	mux      *cdpMux
	sessions map[string]string // targetID -> CDP session
	worlds   map[string]int    // targetID -> isolated execution context
	current  map[string]contract.Challenge
}

func newChallenges(st *state, endpoint string) *challenges {
	return &challenges{st: st, endpoint: endpoint, sessions: map[string]string{}, worlds: map[string]int{}, current: map[string]contract.Challenge{}}
}

// connect opens the detector's own CDP connection, once.
func (c *challenges) connect(ctx context.Context) (*cdpMux, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mux != nil {
		return c.mux, nil
	}
	conn, err := wsrelay.Dial(ctx, c.endpoint, "", nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(64 << 20)
	m := &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: c.event}
	go func() {
		_ = m.read(context.WithoutCancel(ctx))
		_ = conn.CloseNow()
		c.mu.Lock()
		if c.mux == m {
			c.mux, c.sessions, c.worlds = nil, map[string]string{}, map[string]int{}
		}
		c.mu.Unlock()
	}()
	c.mux = m
	return m, nil
}

func (c *challenges) event(_, method string, params json.RawMessage) {
	if method != "Target.detachedFromTarget" {
		return
	}
	var v struct{ TargetID string }
	if json.Unmarshal(params, &v) == nil {
		c.mu.Lock()
		delete(c.sessions, v.TargetID)
		delete(c.worlds, v.TargetID)
		c.mu.Unlock()
	}
}

type pageTarget struct {
	TargetID, Type, URL string
}

// detect checks every page now. shots adds a screenshot to challenges not
// seen before (and to all of them with all).
func (c *challenges) detect(ctx context.Context, shots, all bool) ([]contract.Challenge, error) {
	m, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	var targets struct{ TargetInfos []pageTarget }
	if err := m.call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
		return nil, err
	}
	var found []contract.Challenge
	for _, t := range targets.TargetInfos {
		if t.Type != "page" || !strings.HasPrefix(t.URL, "http") {
			continue
		}
		list, err := c.detectPage(ctx, m, t)
		if err != nil {
			continue
		}
		for _, ch := range list {
			c.mu.Lock()
			old, seen := c.current[ch.ID]
			c.mu.Unlock()
			if seen {
				ch.DetectedAt = old.DetectedAt
				ch.Screenshot = old.Screenshot
			}
			if shots && (ch.Screenshot == "" || all) && (!seen || all) {
				ch.Screenshot = c.screenshot(ctx, m, t.TargetID)
			}
			found = append(found, ch)
		}
	}
	return found, nil
}

func (c *challenges) session(ctx context.Context, m *cdpMux, target string) (string, error) {
	c.mu.Lock()
	s, ok := c.sessions[target]
	c.mu.Unlock()
	if ok {
		return s, nil
	}
	var v struct{ SessionID string }
	if err := m.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &v); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.sessions[target] = v.SessionID
	c.mu.Unlock()
	return v.SessionID, nil
}

func (c *challenges) detectPage(ctx context.Context, m *cdpMux, t pageTarget) ([]contract.Challenge, error) {
	s, err := c.session(ctx, m, t.TargetID)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Vendor, Kind, SiteKey string
		Box                   *contract.Box
	}
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		world, ok := c.worlds[t.TargetID]
		c.mu.Unlock()
		if !ok {
			// The main frame's ID is the page target's.
			var w struct{ ExecutionContextID int }
			if err := m.call(ctx, s, "Page.createIsolatedWorld", map[string]any{"frameId": t.TargetID, "worldName": challengeWorld}, &w); err != nil {
				return nil, err
			}
			world = w.ExecutionContextID
			c.mu.Lock()
			c.worlds[t.TargetID] = world
			c.mu.Unlock()
		}
		var r struct {
			Result           struct{ Value json.RawMessage }
			ExceptionDetails json.RawMessage
		}
		err := m.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": detectSource, "contextId": world, "returnByValue": true}, &r)
		if err == nil && r.ExceptionDetails == nil {
			if json.Unmarshal(r.Result.Value, &raw) != nil {
				return nil, errors.New("challenge detector returned no list")
			}
			break
		}
		// A navigation replaced the document and its world.
		c.mu.Lock()
		delete(c.worlds, t.TargetID)
		c.mu.Unlock()
		if attempt == 1 {
			if err == nil {
				err = errors.New("challenge detector failed")
			}
			return nil, err
		}
	}
	now := time.Now().UTC()
	out := make([]contract.Challenge, 0, len(raw))
	for _, x := range raw {
		ch := contract.Challenge{Vendor: x.Vendor, Kind: x.Kind, TargetID: t.TargetID, URL: t.URL, SiteKey: x.SiteKey, Box: x.Box, DetectedAt: now}
		ch.ID = challengeID(ch)
		out = append(out, ch)
	}
	return out, nil
}

// challengeID names a challenge by where it is and what it is, so the
// same one keeps its ID between checks. A puzzle opening over a widget is
// the same challenge.
func challengeID(ch contract.Challenge) string {
	kind := ch.Kind
	if kind == contract.ChallengePuzzle {
		kind = contract.ChallengeWidget
	}
	sum := sha256.Sum256([]byte(ch.TargetID + "\n" + ch.URL + "\n" + ch.Vendor + "\n" + kind + "\n" + ch.SiteKey))
	return "chl_" + hex.EncodeToString(sum[:8])
}

func (c *challenges) screenshot(ctx context.Context, m *cdpMux, target string) string {
	s, err := c.session(ctx, m, target)
	if err != nil {
		return ""
	}
	var v struct{ Data string }
	if m.call(ctx, s, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 70}, &v) != nil {
		return ""
	}
	return v.Data
}

// update records the latest check and returns what appeared and went.
func (c *challenges) update(found []contract.Challenge) (detected, resolved []contract.Challenge) {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := make(map[string]contract.Challenge, len(found))
	for _, ch := range found {
		next[ch.ID] = ch
		if _, ok := c.current[ch.ID]; !ok {
			detected = append(detected, ch)
		}
	}
	for id, ch := range c.current {
		if _, ok := next[id]; !ok {
			ch.Screenshot = ""
			resolved = append(resolved, ch)
		}
	}
	c.current = next
	return detected, resolved
}

// watch checks a stealth session's pages until ctx ends.
func (c *challenges) watch(ctx context.Context) {
	t := time.NewTicker(challengeInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		check, cancel := context.WithTimeout(ctx, 10*time.Second)
		found, err := c.detect(check, true, false)
		cancel()
		if err != nil {
			continue
		}
		detected, resolved := c.update(found)
		if len(detected) > 0 || len(resolved) > 0 {
			c.report(ctx, contract.ChallengeReport{Detected: detected, Resolved: resolved})
		}
	}
}

func (c *challenges) report(ctx context.Context, v contract.ChallengeReport) {
	who := c.st.who()
	target, err := c.st.controlURL("/internal/v1/sessions/" + who.ID + "/challenges")
	if err != nil {
		return
	}
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+who.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

// serve answers AgentPathChallenges requests.
func (c *challenges) serve(w http.ResponseWriter, r *http.Request, path string) {
	if path == contract.AgentPathChallenges {
		if r.Method != http.MethodGet {
			wsrelay.HTTPError(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		found, err := c.detect(r.Context(), r.URL.Query().Get("screenshots") == "1", true)
		if err != nil {
			wsrelay.HTTPError(w, http.StatusServiceUnavailable, "the browser could not be checked for challenges")
			return
		}
		c.update(found)
		if found == nil {
			found = []contract.Challenge{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(contract.ChallengeList{Challenges: found})
		return
	}
	wsrelay.HTTPError(w, http.StatusNotFound, "not found")
}
