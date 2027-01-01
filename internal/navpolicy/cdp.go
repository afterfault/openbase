// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
)

// CDPFilter checks commands a CDP client sends to the browser for ways
// around the navigation policy that the request interceptor cannot see:
// continuing an intercepted request to a different URL, turning downloads
// back on, exposing the protocol to page script, giving a browser context its
// own proxy, and wrapping any of those in Target.sendMessageToTarget.
//
// Every session also gets the browser-page rule: CDP commands that name a
// chrome: page (settings, flags, net-internals, inspect, ...) in a URL
// parameter are refused. Web content cannot navigate there itself, and
// Chromium 156 drops its CDP connection when a managed-policy URLBlocklist
// entry blocks a chrome: URL, so the gateway and the agent, not the image
// policy, enforce this.
//
// Every message is decoded before it is judged: method names and URLs are
// read as Chromium reads them, escapes included, never by sniffing bytes.
type CDPFilter struct {
	policy *Policy
	block  bool
	// capped is set when the policy limits download size; downloadDir, when
	// set, is where every download a client allows must then be saved.
	capped      bool
	downloadDir string
	// full is set when p has URL rules or blocks downloads; an oversize
	// message is then refused outright.
	full bool
	// safe is set in safe-action mode: a client may not continue a request
	// as a different method, body or URL, which would turn a request the
	// session agent let through (a GET) into one it would have held.
	safe bool
}

// SafeActionRule is the refusal rule for a request override in safe-action mode.
const SafeActionRule = "safe-action request override"

// NewCDPFilter returns the filter for p (p may be nil).
func NewCDPFilter(p *contract.NavigationPolicy) (*CDPFilter, error) {
	policy, err := Compile(p)
	if err != nil {
		return nil, err
	}
	f := &CDPFilter{policy: policy, block: p.BlockDownloads(), capped: p.MaxDownloadBytes() > 0}
	f.full = policy.URLRules() || f.block
	return f, nil
}

// WithDownloadDir returns a copy of f that, when the policy caps download
// size, points every download a client allows at dir: the directory the
// session agent collects from and checks against the cap.
func (f *CDPFilter) WithDownloadDir(dir string) *CDPFilter {
	c := *f
	c.downloadDir = dir
	return &c
}

// WithSafeActions returns a copy of f that refuses Fetch.continueRequest and
// Network.continueInterceptedRequest overrides of url, method or postData.
func (f *CDPFilter) WithSafeActions() *CDPFilter {
	c := *f
	c.safe, c.full = true, true
	return &c
}

// BrowserPageRule is the refusal rule for a CDP command naming a chrome: page.
const BrowserPageRule = "chrome: pages"

// LocalFileRule is the refusal rule for a CDP command naming a local file
// (file:, or filesystem: wrapping one). The default image also blocks file:
// by managed policy, but chromium-headless-shell reads no policy, so the
// gateway and the agent enforce it for every image.
const LocalFileRule = "file: pages"

// refusedMethods are commands no client may send. Each gives a client a way
// to reach the browser that this filter cannot see or check:
//   - Target.exposeDevToolsProtocol gives page script its own protocol binding;
//   - Target.openDevTools opens a DevTools window, which has one too;
//   - Target.setRemoteLocations makes the browser connect to other hosts'
//     debugging endpoints;
//   - Browser.executeBrowserCommand opens browser UI pages (tab search);
//   - Extensions.loadUnpacked installs an extension, which can open chrome:
//     pages and has its own network access rules.
var refusedMethods = map[string]bool{
	"Target.exposeDevToolsProtocol": true,
	"Target.openDevTools":           true,
	"Target.setRemoteLocations":     true,
	"Browser.executeBrowserCommand": true,
	"Extensions.loadUnpacked":       true,
}

// inspected are the methods the filter reads or rewrites. An oversize
// message (wsrelay.FilterLimit) that names one is refused, since it cannot be
// read whole.
var inspected = map[string]bool{
	"Page.navigate":                      true,
	"Target.createTarget":                true,
	"Target.createBrowserContext":        true,
	"Target.sendMessageToTarget":         true,
	"Fetch.continueRequest":              true,
	"Network.continueInterceptedRequest": true,
	"Browser.setDownloadBehavior":        true,
	"Page.setDownloadBehavior":           true,
}

func init() {
	for m := range refusedMethods {
		inspected[m] = true
	}
}

// NormalizeURL reads a URL string the way the WHATWG URL parser (and
// Chromium's GURL) does before it looks at the scheme: ASCII tab, LF and CR
// removed anywhere, leading and trailing C0 controls and spaces trimmed, and
// the scheme lower-cased.
func NormalizeURL(u string) string {
	u = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, u)
	u = strings.TrimFunc(u, func(r rune) bool { return r <= ' ' })
	if i := strings.IndexByte(u, ':'); i > 0 {
		u = strings.ToLower(u[:i]) + u[i:]
	}
	return u
}

// viewed is u as NormalizeURL reads it, without any view-source: in front.
func viewed(u string) string {
	u = NormalizeURL(u)
	for {
		rest, ok := strings.CutPrefix(u, "view-source:")
		if !ok {
			return u
		}
		u = NormalizeURL(rest)
	}
}

// LocalFile reports whether opening u in a browser on this machine reads a
// local file: a file: URL in any spelling localRule catches, or a Windows
// path (C:\dir, \\host\share), which Chromium on Windows takes for one.
// Neither path form is a valid URL elsewhere, so it is refused everywhere.
func LocalFile(u string) bool {
	if localRule(u) == LocalFileRule {
		return true
	}
	u = viewed(u)
	if len(u) < 2 {
		return false
	}
	slash := func(c byte) bool { return c == '/' || c == '\\' }
	letter := u[0] >= 'a' && u[0] <= 'z' || u[0] >= 'A' && u[0] <= 'Z'
	return letter && (u[1] == ':' || u[1] == '|') || slash(u[0]) && slash(u[1])
}

// localRule reports the rule a URL breaks when it names a browser-internal
// page (chrome:, chrome-untrusted:, devtools:) or a local file (file:,
// filesystem:file:), also behind view-source:, in any spelling a URL parser
// accepts; "" when it names neither.
func localRule(u string) string {
	u = viewed(u)
	if rest, ok := strings.CutPrefix(u, "filesystem:"); ok {
		u = NormalizeURL(rest)
	}
	switch {
	case strings.HasPrefix(u, "chrome:"), strings.HasPrefix(u, "chrome-untrusted:"), strings.HasPrefix(u, "devtools:"):
		return BrowserPageRule
	case strings.HasPrefix(u, "file:"):
		return LocalFileRule
	}
	return ""
}

// GuardsLocalFiles reports whether the filter refuses a CDP navigation to a
// local file. An image whose browser ignores the managed policy (the
// headless-shell flavor) relies on it, so its agent checks this at start.
func GuardsLocalFiles() bool {
	f, err := NewCDPFilter(nil)
	if err != nil {
		return false
	}
	for _, u := range []string{"file:///etc/passwd", "FILE:/etc/passwd", "view-source:file:///etc/passwd"} {
		out, reply, ref := f.Message([]byte(`{"id":1,"method":"Page.navigate","params":{"url":` + strconvQuote(u) + `}}`))
		if out != nil || reply == nil || ref == nil || ref.Rule != LocalFileRule {
			return false
		}
	}
	return true
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Refusal describes a command the filter would not forward.
type Refusal struct {
	Decision
	// Target is the URL a command tried to reach, if it named one.
	Target string
}

const nestLimit = 4

var errMalformed = errors.New("CDP message must be a JSON object with unique keys")

// Message returns what to forward for one client message, or the error
// reply to send back to the client instead. A message the filter cannot read
// exactly as Chromium would (not a JSON object, duplicate keys, raw control
// characters in strings, invalid UTF-8) is refused, since a parser difference
// would let a command through unchecked.
func (f *CDPFilter) Message(msg []byte) (forward, reply []byte, refused *Refusal) {
	forward, reply, refused, _ = f.Inspect(msg)
	return forward, reply, refused
}

// Inspect is Message that also reports the download behavior a forwarded
// setDownloadBehavior command sets, after any rewrite ("" when it sets none).
func (f *CDPFilter) Inspect(msg []byte) (forward, reply []byte, refused *Refusal, download string) {
	if !utf8.Valid(msg) {
		// encoding/json reads invalid bytes as U+FFFD; Chromium may not.
		return f.refuse(msg, nil, errMalformed)
	}
	out, ref, err := f.command(msg, 0, &download)
	if err == nil && ref == nil {
		return out, nil, nil, download
	}
	return f.refuse(msg, ref, err)
}

func (f *CDPFilter) refuse(msg []byte, ref *Refusal, err error) ([]byte, []byte, *Refusal, string) {
	id := json.RawMessage("0")
	session := ""
	if m, perr := object(msg); perr == nil {
		if v, ok := m["id"]; ok {
			id = v
		}
		_ = json.Unmarshal(m["sessionId"], &session)
	}
	text := "Blocked by the session's navigation policy"
	switch {
	case ref != nil && ref.Rule == BrowserPageRule:
		text = "Blocked: chrome: pages are not available in OpenBase sessions"
	case ref != nil && ref.Rule == LocalFileRule:
		text = "Blocked: file: pages are not available in OpenBase sessions"
	case ref != nil && ref.Rule == SafeActionRule:
		text = "Blocked: safe-action mode does not allow changing a request's URL, method or body"
	}
	if err != nil {
		text = err.Error()
		ref = &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: "malformed CDP message"}}
	}
	r := map[string]any{"id": id, "error": map[string]any{"code": -32000, "message": text}}
	if session != "" {
		r["sessionId"] = session
	}
	b, _ := json.Marshal(r)
	return nil, b, ref, ""
}

func (f *CDPFilter) command(msg []byte, depth int, download *string) ([]byte, *Refusal, error) {
	m, err := object(msg)
	if err != nil {
		return nil, nil, err
	}
	var method string
	if raw, ok := m["method"]; ok && json.Unmarshal(raw, &method) != nil {
		return nil, nil, errMalformed
	}
	if refusedMethods[method] {
		return nil, &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: method}}, nil
	}
	params, err := paramsOf(m)
	if err != nil {
		return nil, nil, err
	}
	// Any URL parameter of any command (Page.navigate, Target.createTarget,
	// Fetch.continueRequest, PWA.launch, ...) is checked for chrome: pages
	// and local files.
	for k, raw := range params {
		if !strings.Contains(strings.ToLower(k), "url") {
			continue
		}
		var u string
		if json.Unmarshal(raw, &u) != nil {
			continue
		}
		if rule := localRule(u); rule != "" {
			return nil, &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: rule}, Target: u}, nil
		}
	}
	switch method {
	case "Fetch.continueRequest", "Network.continueInterceptedRequest":
		if f.safe {
			for _, k := range []string{"url", "method", "postData"} {
				if raw, ok := params[k]; ok && string(raw) != "null" {
					return nil, &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: SafeActionRule}}, nil
				}
			}
			if overridesMethod(params["headers"]) {
				return nil, &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: SafeActionRule}}, nil
			}
		}
		raw, ok := params["url"]
		if f.policy == nil || !ok {
			return msg, nil, nil
		}
		var u string
		if json.Unmarshal(raw, &u) != nil {
			return nil, nil, errMalformed
		}
		if d := f.policy.Check(u); !d.Allowed() {
			return nil, &Refusal{Decision: d, Target: u}, nil
		}
		return msg, nil, nil
	case "Target.createBrowserContext":
		// A context with its own proxy would send its traffic around the
		// session's egress proxy, and with it every destination check.
		for _, k := range []string{"proxyServer", "proxyBypassList"} {
			if raw, ok := params[k]; ok && string(raw) != "null" && string(raw) != `""` {
				return nil, &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: "Target.createBrowserContext " + k}}, nil
			}
		}
		return msg, nil, nil
	case "Browser.setDownloadBehavior", "Page.setDownloadBehavior":
		var behavior string
		known := json.Unmarshal(params["behavior"], &behavior) == nil
		switch {
		case f.block:
			params["behavior"] = json.RawMessage(`"deny"`)
			delete(params, "downloadPath")
			*download = "deny"
			return remarshal(m, params)
		case known && f.capped && f.downloadDir != "" && (behavior == "allow" || behavior == "allowAndName"):
			// Elsewhere the agent could not see the files to enforce the cap.
			params["downloadPath"], _ = json.Marshal(f.downloadDir)
			*download = behavior
			return remarshal(m, params)
		}
		if known {
			*download = behavior
		}
		return msg, nil, nil
	case "Target.sendMessageToTarget":
		if depth >= nestLimit {
			return nil, nil, errMalformed
		}
		var inner string
		if json.Unmarshal(params["message"], &inner) != nil {
			return nil, nil, errMalformed
		}
		out, ref, err := f.command([]byte(inner), depth+1, download)
		if err != nil || ref != nil {
			return nil, ref, err
		}
		if bytes.Equal(out, []byte(inner)) {
			return msg, nil, nil
		}
		s, _ := json.Marshal(string(out))
		params["message"] = s
		return remarshal(m, params)
	}
	return msg, nil, nil
}

func paramsOf(m map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	raw, ok := m["params"]
	if !ok || string(raw) == "null" {
		return map[string]json.RawMessage{}, nil
	}
	return object(raw)
}

func remarshal(m, params map[string]json.RawMessage) ([]byte, *Refusal, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return nil, nil, err
	}
	m["params"] = p
	b, err := json.Marshal(m)
	return b, nil, err
}

// Object is object for other readers of client CDP messages, so they read
// a message exactly as this filter and Chromium do.
func Object(b []byte) (map[string]json.RawMessage, error) { return object(b) }

// object reads one JSON object with exact, unique keys. encoding/json
// matches struct fields without regard to case and keeps the last duplicate;
// Chromium does neither, so commands are read this way instead.
func object(b []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errMalformed
	}
	m := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, errMalformed
		}
		k, ok := t.(string)
		if !ok {
			return nil, errMalformed
		}
		if _, dup := m[k]; dup {
			return nil, errMalformed
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, errMalformed
		}
		m[k] = v
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, errMalformed
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformed
	}
	return m, nil
}

// overridesMethod reports whether continue-request headers ask the site to
// treat the request as another method (X-HTTP-Method-Override and the like),
// which would turn a request safe-action mode let through into one it holds.
// Fetch passes headers as a list of name/value pairs, the older Network
// domain as an object.
func overridesMethod(raw json.RawMessage) bool {
	var names []string
	var list []struct{ Name string }
	var obj map[string]json.RawMessage
	switch {
	case len(raw) == 0:
		return false
	case json.Unmarshal(raw, &list) == nil:
		for _, h := range list {
			names = append(names, h.Name)
		}
	case json.Unmarshal(raw, &obj) == nil:
		for k := range obj {
			names = append(names, k)
		}
	}
	for _, n := range names {
		switch strings.ToLower(strings.TrimSpace(n)) {
		case "x-http-method-override", "x-http-method", "x-method-override":
			return true
		}
	}
	return false
}
