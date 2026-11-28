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
	"strings"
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
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	seed, err := takeSnapshot(ctx, v.Endpoint)
	if err != nil {
		s.state.log.Warn("fork snapshot failed", "error", err.Error())
		wsrelay.HTTPError(w, 502, "Browser state could not be read")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(seed)
}

func takeSnapshot(ctx context.Context, endpoint string) (contract.Seed, error) {
	var seed contract.Seed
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
	for _, t := range targets.TargetInfos {
		if t.Type != "page" || len(seed.Tabs) >= contract.MaxSeedTabs {
			continue
		}
		tab := contract.SeedTab{URL: t.URL}
		if origin, ok := webOrigin(t.URL); ok {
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
	}
	return seed, nil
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
	if err := json.NewDecoder(io.LimitReader(r.Body, seedLimit)).Decode(&seed); err != nil || seed.Validate() != nil {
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
	if err := applySeed(ctx, v.Endpoint, seed); err != nil {
		s.state.log.Warn("fork seed failed", "error", err.Error())
		wsrelay.HTTPError(w, 502, "Browser state could not be written")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func applySeed(ctx context.Context, endpoint string, seed contract.Seed) error {
	var jar []cdpCookie
	if len(seed.Cookies) > 0 {
		if err := json.Unmarshal(seed.Cookies, &jar); err != nil {
			return errors.New("invalid cookies")
		}
	}
	if err := setCookieJar(ctx, endpoint, jar, true); err != nil {
		return err
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	defer conn.CloseNow() //nolint:errcheck // private connection
	conn.SetReadLimit(wsrelay.ReadLimit)
	c := &cdpConn{conn: conn}
	var targets struct {
		TargetInfos []struct{ TargetID, Type string } `json:"targetInfos"`
	}
	if err := c.call(ctx, "", "Target.getTargets", map[string]any{}, &targets); err != nil {
		return err
	}
	var first string
	for _, t := range targets.TargetInfos {
		if t.Type == "page" {
			first = t.TargetID
			break
		}
	}
	for i, tab := range seed.Tabs {
		target := first
		if i > 0 || target == "" {
			var created struct{ TargetID string }
			if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
				return err
			}
			target = created.TargetID
		}
		var attach struct{ SessionID string }
		if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &attach); err != nil {
			return err
		}
		if err := c.seedTab(ctx, attach.SessionID, tab); err != nil {
			return err
		}
		_ = c.call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": attach.SessionID}, nil)
	}
	return nil
}

// seedTab writes a tab's storage under its origin, then starts loading its URL
// (without waiting for the page).
func (c *cdpConn) seedTab(ctx context.Context, session string, tab contract.SeedTab) error {
	origin, web := webOrigin(tab.URL)
	if web && len(tab.Local)+len(tab.Session) > 0 {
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
				return errors.New("Chromium rejected Page.navigate")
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
