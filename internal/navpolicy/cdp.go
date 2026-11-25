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
// back on, exposing the protocol to page script, and wrapping any of those
// in Target.sendMessageToTarget.
//
// Every session also gets the browser-page rule: CDP navigations to
// chrome: pages (settings, flags, net-internals, inspect, ...) are refused.
// Web content cannot navigate there itself, and Chromium 156 drops its CDP
// connection when a managed-policy URLBlocklist entry blocks a chrome: URL,
// so the gateway, not the image policy, enforces this.
type CDPFilter struct {
	policy *Policy
	block  bool
	// full is set when p has URL rules or blocks downloads; otherwise only
	// commands that could name a chrome: page are parsed.
	full bool
}

// NewCDPFilter returns the filter for p (p may be nil).
func NewCDPFilter(p *contract.NavigationPolicy) (*CDPFilter, error) {
	policy, err := Compile(p)
	if err != nil {
		return nil, err
	}
	f := &CDPFilter{policy: policy, block: p.BlockDownloads()}
	f.full = policy.URLRules() || f.block
	return f, nil
}

// BrowserPageRule is the refusal rule for a CDP navigation to a chrome: page.
const BrowserPageRule = "chrome: pages"

// browserPage reports whether u names a chrome: or chrome-untrusted: page,
// also behind view-source: and spelled the ways a URL parser accepts
// (leading controls and spaces, tabs or newlines anywhere, any case).
func browserPage(u string) bool {
	u = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, u)
	u = strings.ToLower(strings.TrimLeftFunc(u, func(r rune) bool { return r <= ' ' }))
	for strings.HasPrefix(u, "view-source:") {
		u = strings.TrimLeftFunc(strings.TrimPrefix(u, "view-source:"), func(r rune) bool { return r <= ' ' })
	}
	return strings.HasPrefix(u, "chrome:") || strings.HasPrefix(u, "chrome-untrusted:")
}

// Oversize returns a check for a message too large to parse, or nil when
// such a message cannot be allowed (the session has URL rules or blocks
// downloads). The check is fed the message in order, piece by piece, and
// returns false once the pieces so far could name a chrome: page.
func (f *CDPFilter) Oversize() func(piece []byte) bool {
	if f.full {
		return nil
	}
	s := &pageScanner{}
	return s.ok
}

// pageScanner reads a JSON message as Chromium would see its strings: \uXXXX
// escapes decoded, tabs and newlines (escaped or raw) dropped as a URL parser
// drops them, case folded. It reports "chrome:" or "chrome-untrusted:".
type pageScanner struct {
	window []byte // the last normalized bytes, at most len("chrome-untrusted:")
	esc    int    // 0 outside an escape, 1 after a backslash, 2-5 in \uXXXX
	hex    uint16
	low    byte // the last two hex digits, the value when hex < 0x80
	found  bool
}

func (s *pageScanner) ok(piece []byte) bool {
	for _, b := range piece {
		if s.found {
			break
		}
		switch {
		case s.esc == 1:
			s.esc = 0
			switch b {
			case 'u':
				s.esc, s.hex, s.low = 2, 0, 0
			case 't', 'n', 'r':
			default:
				s.emit(b)
			}
		case s.esc >= 2:
			v, ok := hexValue(b)
			if !ok {
				s.esc = 0 // invalid JSON: Chromium refuses the message
				s.emit(0)
				continue
			}
			s.hex, s.low = s.hex<<4|uint16(v), s.low<<4|v
			if s.esc++; s.esc == 6 {
				s.esc = 0
				switch {
				case s.hex == '\t' || s.hex == '\n' || s.hex == '\r':
				case s.hex < 0x80:
					s.emit(s.low)
				default:
					s.emit(0)
				}
			}
		case b == '\\':
			s.esc = 1
		case b == '\t' || b == '\n' || b == '\r':
		default:
			s.emit(b)
		}
	}
	return !s.found
}

func (s *pageScanner) emit(b byte) {
	if b >= 'A' && b <= 'Z' {
		b += 'a' - 'A'
	}
	const keep = len("chrome-untrusted:")
	if len(s.window) == keep {
		copy(s.window, s.window[1:])
		s.window = s.window[:keep-1]
	}
	s.window = append(s.window, b)
	if bytes.HasSuffix(s.window, []byte("chrome:")) || bytes.HasSuffix(s.window, []byte("chrome-untrusted:")) {
		s.found = true
	}
}

func hexValue(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	}
	return 0, false
}

// mayNamePage is the cheap pre-check for sessions without URL rules: only a
// message that mentions "chrome" or has a JSON escape (which could spell it)
// is parsed.
func mayNamePage(msg []byte) bool {
	return bytes.Contains(bytes.ToLower(msg), []byte("chrome")) || bytes.IndexByte(msg, '\\') >= 0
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
// exactly as Chromium would (not a JSON object, duplicate keys) is refused,
// since a parser difference would let a command through unchecked.
func (f *CDPFilter) Message(msg []byte) (forward, reply []byte, refused *Refusal) {
	if !f.full && !mayNamePage(msg) {
		return msg, nil, nil
	}
	out, ref, err := f.command(msg, 0)
	if err == nil && !utf8.Valid(msg) {
		// encoding/json reads invalid bytes as U+FFFD; Chromium may not.
		out, ref, err = nil, nil, errMalformed
	}
	if err == nil && ref == nil {
		return out, nil, nil
	}
	id := json.RawMessage("0")
	session := ""
	if m, perr := object(msg); perr == nil {
		if v, ok := m["id"]; ok {
			id = v
		}
		_ = json.Unmarshal(m["sessionId"], &session)
	}
	text := "Blocked by the session's navigation policy"
	if ref != nil && ref.Rule == BrowserPageRule {
		text = "Blocked: chrome: pages are not available in OpenBase sessions"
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
	return nil, b, ref
}

func (f *CDPFilter) command(msg []byte, depth int) ([]byte, *Refusal, error) {
	m, err := object(msg)
	if err != nil {
		return nil, nil, err
	}
	var method string
	if raw, ok := m["method"]; ok && json.Unmarshal(raw, &method) != nil {
		return nil, nil, errMalformed
	}
	switch method {
	case "Page.navigate", "Target.createTarget":
		params, err := paramsOf(m)
		if err != nil {
			return nil, nil, err
		}
		raw, ok := params["url"]
		if !ok {
			return msg, nil, nil
		}
		var u string
		if json.Unmarshal(raw, &u) != nil {
			return nil, nil, errMalformed
		}
		if browserPage(u) {
			return nil, &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: BrowserPageRule}, Target: u}, nil
		}
		return msg, nil, nil
	case "Fetch.continueRequest", "Network.continueInterceptedRequest":
		if f.policy == nil {
			return msg, nil, nil
		}
		params, err := paramsOf(m)
		if err != nil {
			return nil, nil, err
		}
		raw, ok := params["url"]
		if !ok {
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
	case "Browser.setDownloadBehavior", "Page.setDownloadBehavior":
		if !f.block {
			return msg, nil, nil
		}
		params, err := paramsOf(m)
		if err != nil {
			return nil, nil, err
		}
		params["behavior"] = json.RawMessage(`"deny"`)
		delete(params, "downloadPath")
		return remarshal(m, params)
	case "Target.exposeDevToolsProtocol":
		// Page script with its own protocol binding bypasses this filter.
		return nil, &Refusal{Decision: Decision{Kind: contract.ViolationURL, Rule: "Target.exposeDevToolsProtocol"}}, nil
	case "Target.sendMessageToTarget":
		if depth >= nestLimit {
			return nil, nil, errMalformed
		}
		params, err := paramsOf(m)
		if err != nil {
			return nil, nil, err
		}
		var inner string
		if json.Unmarshal(params["message"], &inner) != nil {
			return nil, nil, errMalformed
		}
		out, ref, err := f.command([]byte(inner), depth+1)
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
	if !ok {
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
