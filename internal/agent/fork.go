// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// A live fork copies a running session's login state into new sessions
// without stopping it: the source's agent reads the cookie jar, and each open
// tab's URL with its origin's localStorage and the tab's sessionStorage
// (snapshot); each fork's agent writes them into its fresh browser and opens
// the tabs (seed). Nothing is read from or run in the pages: storage goes
// through the DOMStorage domain, and the origin a tab's storage is written
// under is a page the agent answers itself, so no request leaves the sandbox
// before the real URL loads.
const (
	seedLimit = 16 << 20
	seedPath  = "/__openbase_seed__"
)

// snapshot answers GET AgentPathSnapshot.
func (s *api) snapshot(w http.ResponseWriter, r *http.Request) {
	v := s.ready.Load()
	if v == nil {
		wsrelay.HTTPError(w, 503, "Chromium unavailable")
		return
	}
	// Page state is read only when the control plane names it: one that
	// does not know of it gets what it always got.
	var carry []string
	for c := range strings.SplitSeq(r.URL.Query().Get("carry"), ",") {
		if slices.Contains(contract.CarryItems, c) && !slices.Contains(carry, c) {
			carry = append(carry, c)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	seed, err := takeSnapshot(ctx, v.Endpoint, carry)
	if err != nil {
		s.state.log.Warn("fork snapshot failed", "error", err.Error())
		wsrelay.HTTPError(w, 502, "Browser state could not be read")
		return
	}
	b, err := contract.MarshalSeed(seed)
	if err != nil {
		wsrelay.HTTPError(w, 502, "Browser state could not be read")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// takeSnapshot reads the browser's cookies, then every tab's URL and DOM
// storage, as a fork without page state always did; then, when carry asks
// for it, each tab's page state, pageCaptureParallel tabs at a time, each
// within pageCaptureTimeout and the snapshot's deadline. A tab whose page
// state does not come back in time keeps its URL and storage; its page
// state is reported skipped (timeout).
func takeSnapshot(ctx context.Context, endpoint string, carry []string) (contract.Seed, error) {
	seed := contract.Seed{Carry: carry}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return seed, err
	}
	defer conn.CloseNow() //nolint:errcheck // private connection
	conn.SetReadLimit(seedLimit)
	c := &cdpConn{conn: conn}
	jar, err := cookieJar(ctx, conn, c.next())
	if err != nil {
		return seed, err
	}
	seed.Cookies = jar
	var targets struct {
		TargetInfos []struct{ TargetID, Type, URL string } `json:"targetInfos"`
	}
	if err := c.call(ctx, "", "Target.getTargets", map[string]any{}, &targets); err != nil {
		return seed, err
	}
	type page struct {
		target, origin string
	}
	var pages []page
	for _, t := range targets.TargetInfos {
		if t.Type != "page" || len(seed.Tabs) >= contract.MaxSeedTabs {
			continue
		}
		tab := contract.SeedTab{URL: t.URL}
		origin, ok := webOrigin(t.URL)
		if ok {
			var attach struct{ SessionID string }
			if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &attach); err != nil {
				continue // closed meanwhile
			}
			if err := c.call(ctx, attach.SessionID, "DOMStorage.enable", map[string]any{}, nil); err == nil {
				tab.Local = c.items(ctx, attach.SessionID, origin, true)
				tab.Session = c.items(ctx, attach.SessionID, origin, false)
			}
			_ = c.call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": attach.SessionID}, nil)
		}
		seed.Tabs = append(seed.Tabs, tab)
		pages = append(pages, page{target: t.TargetID, origin: origin})
	}
	if len(carry) > 0 {
		b := &captureBudget{idb: contract.MaxCarryIndexedDBBytes, forms: contract.MaxCarryFormBytes}
		skipped := make([][]contract.CarrySkip, len(seed.Tabs))
		slots := make(chan struct{}, pageCaptureParallel)
		var wg sync.WaitGroup
		for i, p := range pages {
			if p.origin == "" {
				continue
			}
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				skipped[i] = capture(ctx, endpoint, p.target, i, &seed.Tabs[i], p.origin, carry, b)
			})
		}
		wg.Wait()
		for _, s := range skipped {
			seed.Skipped = append(seed.Skipped, s...)
		}
	}
	fitSeed(&seed)
	seed.FitPageState()
	return seed, nil
}

// captureBudget is what is left of the page-state caps for the tabs still
// being read.
type captureBudget struct {
	mu         sync.Mutex
	idb, forms int
}

// capture adds a tab's page state to tab, within the budget left, and
// returns what it left out. It gives up at pageCaptureTimeout, or sooner
// when ctx's deadline less captureMargin comes first.
func capture(ctx context.Context, endpoint, target string, index int, tab *contract.SeedTab, origin string, carry []string, b *captureBudget) []contract.CarrySkip {
	timedOut := func() []contract.CarrySkip {
		var out []contract.CarrySkip
		for _, item := range carry {
			out = append(out, carrySkip(item, index, "", "timeout", 1))
		}
		return out
	}
	by := time.Now().Add(pageCaptureTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Add(-captureMargin).Before(by) {
		by = dl.Add(-captureMargin)
	}
	if time.Until(by) <= scriptMargin {
		return timedOut()
	}
	ctx, cancel := context.WithDeadline(ctx, by)
	defer cancel()
	b.mu.Lock()
	idbLeft, formsLeft := b.idb, b.forms
	b.mu.Unlock()
	page, err := capturePage(ctx, endpoint, target, index, tab.URL, origin, carry, idbLeft, formsLeft)
	if err != nil {
		if ctx.Err() != nil {
			return timedOut()
		}
		var out []contract.CarrySkip
		for _, item := range carry {
			out = append(out, carrySkip(item, index, "", "failed", 1))
		}
		return out
	}
	skipped := page.Skipped
	b.mu.Lock()
	if len(page.IndexedDB) > b.idb {
		skipped = append(skipped, carrySkip(contract.CarryIndexedDB, index, "", "limit", 1))
		page.IndexedDB = nil
	}
	if len(page.Forms) > b.forms {
		skipped = append(skipped, carrySkip(contract.CarryForms, index, "", "limit", 1))
		page.Forms = nil
	}
	b.idb -= len(page.IndexedDB)
	b.forms -= len(page.Forms)
	b.mu.Unlock()
	tab.IndexedDB, tab.Forms, tab.Scroll = page.IndexedDB, page.Forms, page.Scroll
	return skipped
}

// fitSeed keeps a seed with page state under seedLimit, as one without it
// always was: the largest page state goes first, reported as a limit.
func fitSeed(seed *contract.Seed) {
	for {
		b, err := contract.MarshalSeed(*seed)
		if err != nil || len(b) <= seedLimit-64<<10 {
			return
		}
		big, size := -1, 0
		for i, t := range seed.Tabs {
			if n := len(t.IndexedDB) + len(t.Forms); n > size {
				big, size = i, n
			}
		}
		if big < 0 {
			return
		}
		if len(seed.Tabs[big].IndexedDB) > 0 {
			seed.Skipped = append(seed.Skipped, carrySkip(contract.CarryIndexedDB, big, "", "limit", 1))
		}
		if len(seed.Tabs[big].Forms) > 0 {
			seed.Skipped = append(seed.Skipped, carrySkip(contract.CarryForms, big, "", "limit", 1))
		}
		seed.Tabs[big].IndexedDB, seed.Tabs[big].Forms = nil, nil
	}
}

func (c *cdpConn) items(ctx context.Context, session, origin string, local bool) [][2]string {
	var res struct {
		Entries [][]string `json:"entries"`
	}
	if c.call(ctx, session, "DOMStorage.getDOMStorageItems", map[string]any{"storageId": map[string]any{"securityOrigin": origin, "isLocalStorage": local}}, &res) != nil {
		return nil
	}
	out := make([][2]string, 0, len(res.Entries))
	for _, e := range res.Entries {
		if len(e) == 2 {
			out = append(out, [2]string{e[0], e[1]})
		}
	}
	return out
}

// webOrigin is the origin of an http or https URL.
func webOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// seed answers POST AgentPathSeed, once per sandbox.
func (s *api) seed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wsrelay.HTTPError(w, 405, "POST required")
		return
	}
	var seed contract.Seed
	if err := json.NewDecoder(io.LimitReader(r.Body, seedLimit)).Decode(&seed); err != nil {
		wsrelay.HTTPError(w, 400, "Invalid seed")
		return
	}
	// Page state over the caps is left out and reported, never refused.
	seed.FitPageState()
	if seed.Validate() != nil {
		wsrelay.HTTPError(w, 400, "Invalid seed")
		return
	}
	v := s.ready.Load()
	if v == nil {
		v = s.awaitReady(r)
	}
	if v == nil {
		wsrelay.HTTPError(w, 503, "Chromium unavailable")
		return
	}
	if !s.seeded.CompareAndSwap(false, true) {
		wsrelay.HTTPError(w, http.StatusConflict, "Sandbox already seeded")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	carried, err := applySeed(ctx, v.Endpoint, seed)
	if err != nil {
		s.state.log.Warn("fork seed failed", "error", err.Error())
		wsrelay.HTTPError(w, 502, "Browser state could not be written")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(carried)
}

// applySeed writes a seed into the browser and reports what it carried.
// Cookies, tabs, DOM storage and IndexedDB are in place before any tab
// loads its URL; form fields and scroll positions are set, best effort,
// once the tabs loaded.
func applySeed(ctx context.Context, endpoint string, seed contract.Seed) (contract.Carried, error) {
	var jar []cdpCookie
	if len(seed.Cookies) > 0 {
		if err := json.Unmarshal(seed.Cookies, &jar); err != nil {
			return contract.Carried{}, errors.New("invalid cookies")
		}
	}
	report := newCarriedReport(seed, len(jar))
	if err := setCookieJar(ctx, endpoint, jar, true); err != nil {
		return contract.Carried{}, err
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return contract.Carried{}, err
	}
	defer conn.CloseNow() //nolint:errcheck // private connection
	conn.SetReadLimit(wsrelay.ReadLimit)
	c := &cdpConn{conn: conn}
	var targets struct {
		TargetInfos []struct{ TargetID, Type string } `json:"targetInfos"`
	}
	if err := c.call(ctx, "", "Target.getTargets", map[string]any{}, &targets); err != nil {
		return contract.Carried{}, err
	}
	var first string
	for _, t := range targets.TargetInfos {
		if t.Type == "page" {
			first = t.TargetID
			break
		}
	}
	var later []formsTab
	for i, tab := range seed.Tabs {
		target := first
		if i > 0 || target == "" {
			var created struct{ TargetID string }
			if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
				return contract.Carried{}, err
			}
			target = created.TargetID
		}
		var attach struct{ SessionID string }
		if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &attach); err != nil {
			return contract.Carried{}, err
		}
		if err := c.seedTab(ctx, attach.SessionID, i, tab, report); err != nil {
			return contract.Carried{}, err
		}
		_ = c.call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": attach.SessionID}, nil)
		var fields []json.RawMessage
		if len(tab.Forms) > 0 && json.Unmarshal(tab.Forms, &fields) != nil {
			report.skip(carrySkip(contract.CarryForms, i, "", "failed", 1))
			fields = nil
		}
		if _, web := webOrigin(tab.URL); web && (len(fields) > 0 || tab.Scroll != nil) {
			later = append(later, formsTab{index: i, target: target, url: tab.URL, fields: fields, scroll: tab.Scroll})
		}
	}
	// Every tab is loading now; each one's fields are set as it is ready.
	var wg sync.WaitGroup
	for _, t := range later {
		wg.Go(func() { restoreForms(ctx, endpoint, t, report) })
	}
	wg.Wait()
	return report.result(), nil
}

// seedTab writes a tab's storage and IndexedDB under its origin, then starts
// loading its URL (without waiting for the page).
func (c *cdpConn) seedTab(ctx context.Context, session string, index int, tab contract.SeedTab, report *carriedReport) error {
	origin, web := webOrigin(tab.URL)
	if web && len(tab.Local)+len(tab.Session)+len(tab.IndexedDB) > 0 {
		pattern := origin + seedPath
		if err := c.call(ctx, session, "Fetch.enable", map[string]any{"patterns": []map[string]any{{"urlPattern": pattern, "requestStage": "Request"}}}, nil); err != nil {
			return err
		}
		if err := c.navigateAnswered(ctx, session, pattern); err != nil {
			return err
		}
		_ = c.call(ctx, session, "Fetch.disable", map[string]any{}, nil)
		if err := c.call(ctx, session, "DOMStorage.enable", map[string]any{}, nil); err != nil {
			return err
		}
		for _, set := range []struct {
			local bool
			items [][2]string
		}{{true, tab.Local}, {false, tab.Session}} {
			for _, kv := range set.items {
				if err := c.call(ctx, session, "DOMStorage.setDOMStorageItem", map[string]any{
					"storageId": map[string]any{"securityOrigin": origin, "isLocalStorage": set.local}, "key": kv[0], "value": kv[1]}, nil); err != nil {
					return err
				}
			}
		}
		_ = c.call(ctx, session, "DOMStorage.disable", map[string]any{}, nil)
		if len(tab.IndexedDB) > 0 {
			// Best effort: a database that cannot be written is reported,
			// and the fork goes on without it.
			if err := c.restoreIndexedDB(ctx, session, origin, index, tab.IndexedDB, report); err != nil {
				if ctx.Err() != nil {
					return err
				}
				report.skip(carrySkip(contract.CarryIndexedDB, index, "", "failed", 1))
			}
		}
	}
	if web || tab.URL == "about:blank" {
		return c.call(ctx, session, "Page.navigate", map[string]any{"url": tab.URL}, nil)
	}
	return nil
}

// navigateAnswered loads url in the tab and answers its request with an empty
// page, so the origin exists in the tab without any network request.
func (c *cdpConn) navigateAnswered(ctx context.Context, session, target string) error {
	id := c.next()
	if err := c.send(ctx, id, session, "Page.navigate", map[string]any{"url": target}); err != nil {
		return err
	}
	answered := false
	for {
		m, err := c.read(ctx)
		if err != nil {
			return err
		}
		switch {
		case m.Method == "Fetch.requestPaused" && m.SessionID == session && !answered:
			var ev struct {
				RequestID string `json:"requestId"`
			}
			if json.Unmarshal(m.Params, &ev) != nil {
				return errors.New("invalid requestPaused event")
			}
			answered = true
			body := base64.StdEncoding.EncodeToString([]byte("<!doctype html><title></title>"))
			if err := c.send(ctx, c.next(), session, "Fetch.fulfillRequest", map[string]any{"requestId": ev.RequestID, "responseCode": 200,
				"responseHeaders": []map[string]string{{"name": "Content-Type", "value": "text/html"}, {"name": "Cache-Control", "value": "no-store"}}, "body": body}); err != nil {
				return err
			}
		case m.ID == id:
			if m.Error != nil {
				return errors.New("chromium rejected Page.navigate")
			}
			var res struct {
				ErrorText string `json:"errorText"`
			}
			if json.Unmarshal(m.Result, &res) == nil && res.ErrorText != "" {
				return errors.New("seed page did not load: " + res.ErrorText)
			}
			return nil
		}
	}
}

// cdpConn is a browser-level CDP connection that also talks to attached
// (flattened) target sessions.
type cdpConn struct {
	conn *websocket.Conn
	id   int
}

type cdpMessage struct {
	ID        int             `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
}

func (c *cdpConn) next() int { c.id++; return c.id }

func (c *cdpConn) send(ctx context.Context, id int, session, method string, params any) error {
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return c.conn.Write(ctx, websocket.MessageText, b)
}

func (c *cdpConn) read(ctx context.Context) (cdpMessage, error) {
	var m cdpMessage
	_, data, err := c.conn.Read(ctx)
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(data, &m)
}

func (c *cdpConn) call(ctx context.Context, session, method string, params, out any) error {
	id := c.next()
	if err := c.send(ctx, id, session, method, params); err != nil {
		return err
	}
	for {
		m, err := c.read(ctx)
		if err != nil {
			return err
		}
		if m.ID != id || m.Method != "" {
			continue
		}
		if m.Error != nil {
			return errors.New("Chromium rejected " + strings.TrimPrefix(method, "Target."))
		}
		if out != nil {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	}
}
