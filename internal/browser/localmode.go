// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// What local mode (openbase b and the local MCP tools) needs beyond the
// server's tools: a context's logins as data, dialogs answered by a policy,
// pages of OpenBase's own on a person's screen, and elements a snapshot does
// not list.

// StateCookie is one cookie of a browser context. Domain starts with a dot
// for a cookie sent to subdomains too; without one the cookie is host-only.
type StateCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires,omitempty"` // Unix seconds; 0 for a session cookie
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	SameSite string  `json:"sameSite,omitempty"`
}

// Key names a cookie: two cookies with one key cannot both exist.
func (c StateCookie) Key() string { return c.Name + "\x00" + c.Domain + "\x00" + c.Path }

// Expired reports a cookie whose expiry has passed.
func (c StateCookie) Expired(now time.Time) bool {
	return c.Expires > 0 && c.Expires < float64(now.Unix())
}

// Param is the cookie as a CDP CookieParam. A host-only cookie is set
// through a URL so it stays host-only.
func (c StateCookie) Param() map[string]any {
	p := map[string]any{"name": c.Name, "value": c.Value, "path": c.Path, "secure": c.Secure, "httpOnly": c.HTTPOnly}
	if p["path"] == "" {
		p["path"] = "/"
	}
	if strings.HasPrefix(c.Domain, ".") {
		p["domain"] = c.Domain
	} else {
		scheme := "http"
		if c.Secure {
			scheme = "https"
		}
		p["url"] = scheme + "://" + c.Domain + p["path"].(string)
	}
	if c.SameSite != "" {
		p["sameSite"] = c.SameSite
	}
	if c.Expires > 0 {
		p["expires"] = c.Expires
	}
	return p
}

// OriginStorage is one origin's localStorage, in key order as the page
// listed it.
type OriginStorage struct {
	Origin       string      `json:"origin"`
	LocalStorage [][2]string `json:"localStorage"`
}

// State is what a browser context keeps of a login: its cookies and the
// localStorage of the origins its pages had open.
type State struct {
	Cookies []StateCookie   `json:"cookies"`
	Origins []OriginStorage `json:"origins,omitempty"`
}

// withContext adds the connection's browser context to Storage params.
func (b *Browser) withContext(p map[string]any) map[string]any {
	if b.browserContext != "" {
		p["browserContextId"] = b.browserContext
	}
	return p
}

// StateCookies returns every cookie of the connection's browser context.
// Partitioned (CHIPS) cookies belong to one top-level site and are left out.
func (b *Browser) StateCookies(ctx context.Context) ([]StateCookie, error) {
	var r struct {
		Cookies []struct {
			StateCookie
			Session      bool            `json:"session"`
			PartitionKey json.RawMessage `json:"partitionKey"`
		} `json:"cookies"`
	}
	if err := b.c.call(ctx, "", "Storage.getCookies", b.withContext(map[string]any{}), &r); err != nil {
		return nil, err
	}
	out := make([]StateCookie, 0, len(r.Cookies))
	for _, c := range r.Cookies {
		if len(c.PartitionKey) > 0 && string(c.PartitionKey) != "null" {
			continue
		}
		if c.Session || c.Expires < 0 {
			c.Expires = 0
		}
		out = append(out, c.StateCookie)
	}
	return out, nil
}

// SetStateCookies writes cookies into the connection's browser context;
// with clear, it first removes every cookie the context has.
func (b *Browser) SetStateCookies(ctx context.Context, list []StateCookie, reset bool) error {
	if reset {
		if err := b.c.call(ctx, "", "Storage.clearCookies", b.withContext(map[string]any{}), nil); err != nil {
			return err
		}
	}
	params := make([]map[string]any, 0, len(list))
	now := time.Now()
	for _, c := range list {
		if !c.Expired(now) {
			params = append(params, c.Param())
		}
	}
	return b.SetCookies(ctx, params)
}

// SetCookies writes CDP CookieParams into the connection's browser context.
func (b *Browser) SetCookies(ctx context.Context, params []map[string]any) error {
	if len(params) == 0 {
		return nil
	}
	if err := b.c.call(ctx, "", "Storage.setCookies", b.withContext(map[string]any{"cookies": params}), nil); err != nil {
		return fmt.Errorf("set cookies: %w", err)
	}
	return nil
}

// LocalStorage reads the localStorage of each origin the context's tabs
// show. A tab that does not answer within a few seconds (a dialog, a busy
// page) is skipped.
func (b *Browser) LocalStorage(ctx context.Context) []OriginStorage {
	tabs, _ := b.Tabs()
	seen := map[string]bool{}
	var out []OriginStorage
	for _, t := range tabs {
		origin := originOf(t.URL)
		if origin == "" || seen[origin] {
			continue
		}
		seen[origin] = true
		tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		raw, err := b.Evaluate(tctx, t.ID, `(() => { try { const o = []; for (let i = 0; i < localStorage.length; i++) { const k = localStorage.key(i); o.push([k, localStorage.getItem(k)]); } return {origin: location.origin, items: o}; } catch (e) { return null; } })()`)
		cancel()
		if err != nil {
			continue
		}
		var v *struct {
			Origin string      `json:"origin"`
			Items  [][2]string `json:"items"`
		}
		if json.Unmarshal(raw, &v) != nil || v == nil || v.Origin != origin {
			continue
		}
		if v.Items == nil {
			v.Items = [][2]string{}
		}
		out = append(out, OriginStorage{Origin: origin, LocalStorage: v.Items})
	}
	return out
}

// originOf is an http(s) URL's origin, or "".
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// RestoreLocalStorage writes each origin's localStorage from tab tabID. A
// page can only reach the storage of its own origin, so the tab visits each
// origin once; the visits never reach the sites: OpenBase answers them with
// an empty page of its own. The tab is left on the last origin's empty
// page: navigate it on afterwards.
func (b *Browser) RestoreLocalStorage(ctx context.Context, tabID string, origins []OriginStorage) error {
	var todo []OriginStorage
	for _, o := range origins {
		if originOf(o.Origin) == o.Origin && len(o.LocalStorage) > 0 {
			todo = append(todo, o)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	paused := make(chan string, 16)
	off := b.hook(tab, "Fetch.requestPaused", func(p json.RawMessage) {
		var v struct {
			RequestID string `json:"requestId"`
		}
		if json.Unmarshal(p, &v) == nil {
			select {
			case paused <- v.RequestID:
			default:
			}
		}
	})
	defer off()
	if err := b.call(ctx, tab, "Fetch.enable", map[string]any{"patterns": []map[string]any{{"urlPattern": "*", "requestStage": "Request"}}}, nil); err != nil {
		return err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = b.call(dctx, tab, "Fetch.disable", nil, nil)
	}()
	empty := base64.StdEncoding.EncodeToString([]byte("<!doctype html><title></title>"))
	for _, o := range todo {
		nav := make(chan error, 1)
		go func() { nav <- b.call(ctx, tab, "Page.navigate", map[string]any{"url": o.Origin + "/"}, nil) }()
	wait:
		for {
			select {
			case id := <-paused:
				_ = b.call(ctx, tab, "Fetch.fulfillRequest", map[string]any{"requestId": id, "responseCode": 200,
					"responseHeaders": []map[string]string{{"name": "Content-Type", "value": "text/html"}}, "body": empty}, nil)
			case err := <-nav:
				if err != nil {
					return fmt.Errorf("restore the storage of %s: %w", o.Origin, err)
				}
				break wait
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		items, _ := json.Marshal(o.LocalStorage)
		origin, _ := json.Marshal(o.Origin)
		set := fmt.Sprintf(`(() => { if (location.origin !== %s) return false; for (const [k, v] of %s) localStorage.setItem(k, v); return true; })()`, origin, items)
		for try := 0; ; try++ {
			var ok bool
			if err := b.eval(ctx, tab, set, &ok); err == nil && ok {
				break
			}
			if try == 40 {
				return fmt.Errorf("restore the storage of %s: its page did not load", o.Origin)
			}
			select {
			case id := <-paused:
				_ = b.call(ctx, tab, "Fetch.fulfillRequest", map[string]any{"requestId": id, "responseCode": 200, "body": empty}, nil)
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

// hook calls fn with the params of each event method the tab sends, until
// the returned func is called. fn runs with b.mu held: it must not block.
func (b *Browser) hook(tab *Tab, method string, fn func(json.RawMessage)) func() {
	b.mu.Lock()
	if tab.hooks == nil {
		tab.hooks = map[string]func(json.RawMessage){}
	}
	tab.hooks[method] = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(tab.hooks, method)
		b.mu.Unlock()
	}
}

// DialogAnswer is how a dialog policy answers JavaScript dialogs.
type DialogAnswer struct {
	Accept bool
	// Prompt is the text a prompt() gets; "" gives its default.
	Prompt string
}

// DialogRecord is a JavaScript dialog a policy answered.
type DialogRecord struct {
	Seq      int64     `json:"seq"`
	Tab      string    `json:"tab"`
	Type     string    `json:"type"`
	Message  string    `json:"message"`
	Accepted bool      `json:"accepted"`
	Prompt   string    `json:"prompt,omitempty"`
	At       time.Time `json:"at"`
}

// maxDialogs bounds the dialogs a connection remembers.
const maxDialogs = 100

// AnswerDialogs sets how dialogs are answered from now on: a, as soon as
// one opens (the page never blocks), or with nil left open for
// HandleDialog.
func (b *Browser) AnswerDialogs(a *DialogAnswer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a == nil {
		b.autoDialog = nil
		return
	}
	v := *a
	b.autoDialog = &v
}

// Dialogs returns the dialogs the policy answered after sequence number
// after (0: all it remembers).
func (b *Browser) Dialogs(after int64) []DialogRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []DialogRecord
	for _, d := range b.dialogs {
		if d.Seq > after {
			out = append(out, d)
		}
	}
	return out
}

// DialogSeq is the sequence number of the latest dialog the policy answered.
func (b *Browser) DialogSeq() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dialogSeq
}

// ClearDialogs forgets the dialogs answered so far.
func (b *Browser) ClearDialogs() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dialogs = nil
}

// autoAnswer answers a dialog that just opened by the policy. b.mu is held.
func (b *Browser) autoAnswer(tab *Tab, typ, message, defaultPrompt string) bool {
	a := b.autoDialog
	if a == nil {
		return false
	}
	params := map[string]any{"accept": a.Accept}
	rec := DialogRecord{Tab: tab.ID, Type: typ, Message: message, Accepted: a.Accept, At: time.Now()}
	if typ == "prompt" && a.Accept {
		text := a.Prompt
		if text == "" {
			text = defaultPrompt
		}
		params["promptText"], rec.Prompt = text, text
	}
	b.c.send(tab.session, "Page.handleJavaScriptDialog", params)
	b.dialogSeq++
	rec.Seq = b.dialogSeq
	b.dialogs = append(b.dialogs, rec)
	if len(b.dialogs) > maxDialogs {
		b.dialogs = b.dialogs[len(b.dialogs)-maxDialogs:]
	}
	verb := "dismissed"
	if a.Accept {
		verb = "accepted"
	}
	b.addLog(LogEntry{Tab: tab.ID, Level: "info", Source: "dialog", Text: typ + " dialog (" + verb + "): " + message})
	return true
}

// Expose makes a function named name callable by the scripts of world (""
// for the page's own) in tab tabID, now and after it navigates; each call's
// argument is sent on calls (dropped when calls is full). A function in an
// isolated world is out of the page's own scripts' reach.
func (b *Browser) Expose(ctx context.Context, tabID, name, world string, calls chan<- string) (func(), error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	off := b.hook(tab, "Runtime.bindingCalled", func(p json.RawMessage) {
		var v struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(p, &v) == nil && v.Name == name {
			select {
			case calls <- v.Payload:
			default:
			}
		}
	})
	params := map[string]any{"name": name}
	if world != "" {
		params["executionContextName"] = world
	}
	if err := b.call(ctx, tab, "Runtime.addBinding", params, nil); err != nil {
		off()
		return nil, err
	}
	return off, nil
}

// AddInitScript runs source in world ("" for the page's own) of every
// document tab tabID loads from now on, and in the one it shows.
func (b *Browser) AddInitScript(ctx context.Context, tabID, source, world string) error {
	tab, err := b.tab(tabID)
	if err != nil {
		return err
	}
	params := map[string]any{"source": source, "runImmediately": true}
	if world != "" {
		params["worldName"] = world
	}
	return b.call(ctx, tab, "Page.addScriptToEvaluateOnNewDocument", params, nil)
}

// SetContent replaces the document of tab tabID with html.
func (b *Browser) SetContent(ctx context.Context, tabID, html string) error {
	tab, err := b.tab(tabID)
	if err != nil {
		return err
	}
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := b.call(ctx, tab, "Page.getFrameTree", nil, &tree); err != nil {
		return err
	}
	return b.call(ctx, tab, "Page.setDocumentContent", map[string]any{"frameId": tree.FrameTree.Frame.ID, "html": html}, nil)
}

// ClickAt clicks the left mouse button at viewport point (x, y) of tab
// tabID, as a person's click: the page sees a trusted event.
func (b *Browser) ClickAt(ctx context.Context, tabID string, x, y float64) error {
	tab, err := b.tab(tabID)
	if err != nil {
		return err
	}
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		p := map[string]any{"type": typ, "x": x, "y": y}
		if typ != "mouseMoved" {
			p["button"], p["clickCount"] = "left", 1
		}
		if err := b.call(ctx, tab, "Input.dispatchMouseEvent", p, nil); err != nil {
			return err
		}
	}
	return nil
}

// BringToFront shows tab tabID's window in front of the person's other
// windows.
func (b *Browser) BringToFront(ctx context.Context, tabID string) error {
	tab, err := b.tab(tabID)
	if err != nil {
		return err
	}
	return b.call(ctx, tab, "Page.bringToFront", nil, nil)
}

// UploadedFile is a file an <input type=file> holds.
type UploadedFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type,omitempty"`
}

// InputFiles returns the files a file input holds, as the page sees them.
func (b *Browser) InputFiles(ctx context.Context, tabID string, t Target) ([]UploadedFile, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return nil, err
	}
	defer b.release(tab)
	id, err := b.node(ctx, tab, t)
	if err != nil {
		return nil, err
	}
	var out []UploadedFile
	err = b.callOn(ctx, tab, id, `function() { return Array.from(this.files || []).map(f => ({name: f.name, size: f.size, type: f.type})); }`, nil, &out)
	return out, err
}

// CursorElement is an element a person can click that has no accessible
// role a snapshot lists: a div with an onclick handler or a pointer cursor.
type CursorElement struct {
	Ref   string `json:"ref"`
	Label string `json:"label"`
}

// cursorJS finds clickable elements with no interactive role: an onclick
// handler, cursor: pointer of their own (not inherited from a clickable
// parent) or a tabindex, outside links, buttons and form controls.
const cursorJS = `(() => {
  const native = new Set(["A", "BUTTON", "INPUT", "SELECT", "TEXTAREA", "SUMMARY", "OPTION", "LABEL", "VIDEO", "AUDIO", "IFRAME", "HTML", "BODY"]);
  const roles = /^(button|link|checkbox|radio|tab|menuitem|menuitemcheckbox|menuitemradio|option|switch|textbox|combobox|slider|spinbutton|searchbox|treeitem|gridcell)$/;
  const scope = SCOPE;
  const root = scope ? document.querySelector(scope) : document.body;
  const els = [], labels = [];
  if (!root) return {els, labels};
  for (const e of root.querySelectorAll("*")) {
    if (els.length >= LIMIT) break;
    if (native.has(e.tagName) || roles.test(e.getAttribute("role") || "")) continue;
    if (e.closest("a[href], button, [role=button], [role=link], label")) continue;
    const st = getComputedStyle(e);
    const parent = e.parentElement;
    const ownPointer = st.cursor === "pointer" && !(parent && getComputedStyle(parent).cursor === "pointer");
    const tab = e.hasAttribute("tabindex") && e.tabIndex >= 0;
    if (!e.hasAttribute("onclick") && !ownPointer && !tab) continue;
    const r = e.getBoundingClientRect();
    if (r.width === 0 || r.height === 0 || st.visibility === "hidden") continue;
    const text = (e.getAttribute("aria-label") || e.innerText || e.getAttribute("title") || "").trim().replace(/\s+/g, " ").slice(0, 80);
    const why = e.hasAttribute("onclick") ? "onclick" : ownPointer ? "cursor:pointer" : "tabindex";
    els.push(e);
    labels.push(e.tagName.toLowerCase() + " " + JSON.stringify(text) + " (" + why + ")");
  }
  return {els, labels};
})()`

// CursorInteractive lists up to limit clickable elements of tab tabID that
// have no accessible role (snapshot -C), inside the element selector
// matches ("": the whole page).
func (b *Browser) CursorInteractive(ctx context.Context, tabID, selector string, limit int) ([]CursorElement, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return nil, err
	}
	defer b.release(tab)
	const group = "openbase-cursor"
	defer func() {
		cctx, cancel := cleanup(ctx)
		defer cancel()
		_ = b.call(cctx, tab, "Runtime.releaseObjectGroup", map[string]any{"objectGroup": group}, nil)
	}()
	var r struct {
		Result           remoteObject    `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	scope, _ := json.Marshal(selector)
	expr := strings.Replace(strings.Replace(cursorJS, "LIMIT", fmt.Sprint(limit), 1), "SCOPE", string(scope), 1)
	if err := b.call(ctx, tab, "Runtime.evaluate", map[string]any{"expression": expr, "objectGroup": group}, &r); err != nil {
		return nil, err
	}
	if len(r.ExceptionDetails) > 0 || r.Result.ObjectID == "" {
		return nil, errors.New("could not list the page's clickable elements")
	}
	props := func(id string) (map[string]string, error) {
		var p struct {
			Result []struct {
				Name  string       `json:"name"`
				Value remoteObject `json:"value"`
			} `json:"result"`
		}
		if err := b.call(ctx, tab, "Runtime.getProperties", map[string]any{"objectId": id, "ownProperties": true}, &p); err != nil {
			return nil, err
		}
		out := map[string]string{}
		for _, v := range p.Result {
			out[v.Name] = v.Value.ObjectID
		}
		return out, nil
	}
	top, err := props(r.Result.ObjectID)
	if err != nil {
		return nil, err
	}
	var labels []string
	var lv struct {
		Result remoteObject `json:"result"`
	}
	if err := b.call(ctx, tab, "Runtime.callFunctionOn", map[string]any{"objectId": top["labels"], "functionDeclaration": "function() { return this; }", "returnByValue": true}, &lv); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(lv.Result.Value, &labels); err != nil {
		return nil, err
	}
	els, err := props(top["els"])
	if err != nil {
		return nil, err
	}
	out := make([]CursorElement, 0, len(labels))
	for i, label := range labels {
		id := els[fmt.Sprint(i)]
		if id == "" {
			continue
		}
		var d struct {
			Node struct {
				BackendNodeID int64 `json:"backendNodeId"`
			} `json:"node"`
		}
		if err := b.call(ctx, tab, "DOM.describeNode", map[string]any{"objectId": id}, &d); err != nil || d.Node.BackendNodeID == 0 {
			continue
		}
		out = append(out, CursorElement{Ref: Ref(d.Node.BackendNodeID), Label: label})
	}
	return out, nil
}
