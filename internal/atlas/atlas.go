// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package atlas turns what OpenBase sees on a site into structure the site
// atlas may keep: path templates, element locators built from attribute
// names it trusts, response shape hashes and header-derived auth kinds. Page
// content is untrusted, so nothing here keeps prose, values or anything that
// looks like a secret, a token or personal data.
package atlas

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The kinds of entry the atlas keeps.
const (
	KindAffordance = "affordance"
	KindEndpoint   = "endpoint"
	KindLimit      = "limit"
	KindSkill      = "skill"
)

// Provenance: how an entry was learned.
const (
	SourceObserved   = "observed"   // seen in a page or its traffic
	SourceUsed       = "used"       // an agent's action went through it
	SourceRegistered = "registered" // registered over the API (compiled skills)
)

// Kinds lists the entry kinds.
var Kinds = []string{KindAffordance, KindEndpoint, KindLimit, KindSkill}

// ValidKind reports whether k is an entry kind.
func ValidKind(k string) bool {
	for _, v := range Kinds {
		if v == k {
			return true
		}
	}
	return false
}

// TTL is how long an entry of a kind stays without being seen again.
func TTL(kind string) time.Duration {
	switch kind {
	case KindAffordance:
		return 30 * 24 * time.Hour
	case KindEndpoint:
		return 14 * 24 * time.Hour
	case KindLimit:
		return 7 * 24 * time.Hour
	default:
		return 60 * 24 * time.Hour
	}
}

// Origin returns scheme://host[:port] of an http or https URL, in lower
// case, with the default port dropped.
func Origin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	out := u.Scheme + "://" + host
	if port != "" {
		out += ":" + port
	}
	if len(out) > 300 {
		return "", false
	}
	return out, true
}

var (
	emailRe   = regexp.MustCompile(`(?i)[a-z0-9._%+-]+(@|%40)[a-z0-9.-]+\.[a-z]{2,}`)
	digitsRe  = regexp.MustCompile(`[0-9]{6,}`)
	hexRe     = regexp.MustCompile(`(?i)[0-9a-f]{16,}`)
	jwtRe     = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{6,}`)
	tokenRe   = regexp.MustCompile(`[A-Za-z0-9+/_=-]{24,}`)
	prefixRe  = regexp.MustCompile(`(?i)(^|[^a-z])(sk|pk|rk)[-_](live|test|proj|ant)?|ghp_|gho_|github_pat_|xox[abpr]-|AKIA[0-9A-Z]{8}|bearer\s|basic\s`)
	phoneRe   = regexp.MustCompile(`\+?[0-9][0-9 ().-]{8,}[0-9]`)
	identRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_:.-]{0,63}$`)
	uuidRe    = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	segmentRe = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,40}$`)
)

// Sensitive reports whether s looks like it carries a secret or personal
// data: an email address, a long digit run (phone, card, account number), a
// long hex or base64-like token, a JWT, a known key prefix or an auth scheme.
func Sensitive(s string) bool {
	if emailRe.MatchString(s) || digitsRe.MatchString(s) || hexRe.MatchString(s) || jwtRe.MatchString(s) || prefixRe.MatchString(s) || phoneRe.MatchString(s) {
		return true
	}
	for _, m := range tokenRe.FindAllString(s, -1) {
		if mixed(m) {
			return true
		}
	}
	return false
}

// mixed: a run with both letters and digits, the mark of generated tokens.
func mixed(s string) bool {
	var l, d bool
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			d = true
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			l = true
		}
	}
	return l && d
}

// Ident reports whether s is safe to keep as an attribute value in a
// locator or as a parameter name: a short identifier that carries no
// secret.
func Ident(s string) bool { return identRe.MatchString(s) && !Sensitive(s) }

// PathTemplate turns a URL path into a template: segments that look like
// ids, tokens or personal data become {id}, and anything that is not a plain
// short segment becomes {x}. ok is false for a path too long to keep.
func PathTemplate(p string) (string, bool) {
	if p == "" {
		p = "/"
	}
	if len(p) > 2000 {
		return "", false
	}
	parts := strings.Split(p, "/")
	if len(parts) > 16 {
		parts = append(parts[:16], "{rest}")
	}
	for i, seg := range parts {
		if seg == "" || seg == "{rest}" {
			continue
		}
		switch {
		case uuidRe.MatchString(seg), isDigits(seg), hexRe.MatchString(seg), Sensitive(seg):
			parts[i] = "{id}"
		case !segmentRe.MatchString(seg):
			parts[i] = "{x}"
		case mixed(seg) && len(seg) >= 8:
			parts[i] = "{id}"
		}
	}
	return strings.Join(parts, "/"), true
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// QueryNames returns the sorted names of a query string's parameters that
// are safe to keep, at most 8. Values are never kept.
func QueryNames(raw string) []string {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil
	}
	var out []string
	for k := range q {
		if Ident(k) && len(k) <= 40 {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

// Element is what the page reported about an element: attribute values,
// untrusted. Text is never reported.
type Element struct {
	Tag          string `json:"tag"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	Role         string `json:"role"`
	Autocomplete string `json:"ac"`
	Rel          string `json:"rel"`
}

var (
	locTags  = set("input", "textarea", "select", "button", "form", "a", "link", "nav", "search")
	locTypes = set("search", "text", "email", "password", "submit", "checkbox", "radio", "tel", "number")
	locRoles = set("search", "searchbox", "navigation", "button", "combobox")
	locAC    = set("username", "email", "current-password", "new-password", "one-time-code")
)

func set(v ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range v {
		m[s] = true
	}
	return m
}

// Locator builds a durable CSS locator for an element from the attributes
// the atlas trusts: id, name, type, role, autocomplete and rel=next, each
// checked with Ident. It is "" when none is usable.
func Locator(e *Element) string {
	if e == nil {
		return ""
	}
	tag := strings.ToLower(e.Tag)
	if !locTags[tag] {
		return ""
	}
	switch {
	case e.ID != "" && Ident(e.ID) && !strings.ContainsAny(e.ID, ":."):
		return tag + "#" + e.ID
	case e.Name != "" && Ident(e.Name):
		return tag + `[name="` + e.Name + `"]`
	case tag == "a" && hasWord(e.Rel, "next"):
		return `a[rel="next"]`
	case locRoles[strings.ToLower(e.Role)]:
		return tag + `[role="` + strings.ToLower(e.Role) + `"]`
	case locAC[strings.ToLower(e.Autocomplete)]:
		return tag + `[autocomplete="` + strings.ToLower(e.Autocomplete) + `"]`
	case locTypes[strings.ToLower(e.Type)]:
		return tag + `[type="` + strings.ToLower(e.Type) + `"]`
	case tag == "search":
		return "search"
	}
	return ""
}

func hasWord(s, w string) bool {
	for _, f := range strings.Fields(strings.ToLower(s)) {
		if f == w {
			return true
		}
	}
	return false
}

// Affordance is a learned way to do something on a site.
type Affordance struct {
	Type      string            `json:"type"`             // search, login, pagination or filter
	Locator   string            `json:"locator"`          // the element to act on (or the form)
	Parts     map[string]string `json:"parts,omitempty"`  // named sub-elements: user, password, submit, form, next, filter names
	Page      string            `json:"page"`             // path template of the page it was seen on
	Action    string            `json:"action,omitempty"` // form action path template
	Method    string            `json:"method,omitempty"` // form method
	Confirmed string            `json:"confirmed"`        // observed or used
}

// Found is one affordance as the page's detection script reported it.
type Found struct {
	Type   string              `json:"type"`
	El     *Element            `json:"el"`
	Parts  map[string]*Element `json:"parts"`
	Action string              `json:"action"`
	Method string              `json:"method"`
	Active bool                `json:"active"`
}

var affTypes = set("search", "login", "pagination", "filter")

// Affordance turns a detection into an entry, with its key, or ok false when
// it has no durable locator. page is the path the page was on.
func (f Found) Affordance(page string) (key string, a Affordance, ok bool) {
	if !affTypes[f.Type] {
		return "", a, false
	}
	loc := Locator(f.El)
	if loc == "" && (f.Type == "login" || f.Type == "filter") {
		// A form with no id or name: its password field, or first filter,
		// stands for it.
		names := []string{"password"}
		if f.Type == "filter" {
			names = names[:0]
			for n := range f.Parts {
				names = append(names, n)
			}
			sort.Strings(names)
		}
		for _, n := range names {
			if loc = Locator(f.Parts[n]); loc != "" {
				break
			}
		}
	}
	if loc == "" {
		return "", a, false
	}
	a = Affordance{Type: f.Type, Locator: loc, Confirmed: SourceObserved}
	if f.Active {
		a.Confirmed = SourceUsed
	}
	a.Page, _ = PathTemplate(page)
	names := make([]string, 0, len(f.Parts))
	for n := range f.Parts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if len(a.Parts) == 8 {
			break
		}
		if l := Locator(f.Parts[n]); l != "" && Ident(n) && len(n) <= 32 {
			if a.Parts == nil {
				a.Parts = map[string]string{}
			}
			a.Parts[n] = l
		}
	}
	if f.Action != "" {
		if u, err := url.Parse(f.Action); err == nil && u.Path != "" {
			a.Action, _ = PathTemplate(u.Path)
		}
	}
	if m := strings.ToUpper(f.Method); m == "GET" || m == "POST" {
		a.Method = m
	}
	return f.Type + ":" + loc, a, true
}

// Endpoint is a verified request a site's pages make.
type Endpoint struct {
	Method  string   `json:"method"`
	Path    string   `json:"path"`
	Query   []string `json:"query,omitempty"`
	Auth    string   `json:"auth"`
	Status  int      `json:"status"`
	Mime    string   `json:"mime"`
	Shape   string   `json:"shape,omitempty"`
	Samples int      `json:"samples"`
}

// Key is the endpoint's key in the atlas.
func (e Endpoint) Key() string { return e.Method + " " + e.Path }

var methods = set("GET", "POST", "PUT", "PATCH", "DELETE")

// NewEndpoint describes a request, or ok false when it is not one to keep.
func NewEndpoint(method, rawURL string, status int, mime string, headers map[string]string) (Endpoint, bool) {
	method = strings.ToUpper(method)
	u, err := url.Parse(rawURL)
	if err != nil || !methods[method] {
		return Endpoint{}, false
	}
	p, ok := PathTemplate(u.EscapedPath())
	if !ok {
		return Endpoint{}, false
	}
	mime = strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	if len(mime) > 60 || Sensitive(mime) {
		mime = ""
	}
	return Endpoint{Method: method, Path: p, Query: QueryNames(u.RawQuery), Auth: AuthKind(headers), Status: status, Mime: mime, Samples: 1}, true
}

// AuthKind names how a request authenticated, from its header names and
// the scheme word of Authorization. Header values are never kept. Cookies
// are not looked at: "none" means no auth header.
func AuthKind(h map[string]string) string {
	for k, v := range h {
		switch strings.ToLower(k) {
		case "authorization":
			s := strings.ToLower(strings.TrimSpace(v))
			switch {
			case strings.HasPrefix(s, "bearer "):
				return "bearer"
			case strings.HasPrefix(s, "basic "):
				return "basic"
			}
			return "authorization"
		case "x-api-key", "api-key", "apikey", "x-auth-token":
			return "api-key-header"
		}
	}
	return "none"
}

// Shape hashes a JSON body's structure: object keys and value types, never
// values. The first element of an array stands for it. ok is false for a
// body that is not JSON.
func Shape(body []byte) (string, bool) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return "", false
	}
	var sb strings.Builder
	shape(&sb, v, 0)
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:8]), true
}

func shape(sb *strings.Builder, v any, depth int) {
	if depth > 8 {
		sb.WriteString("…")
		return
	}
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > 64 {
			keys = keys[:64]
		}
		sb.WriteString("{")
		for _, k := range keys {
			sb.WriteString(k + ":")
			shape(sb, t[k], depth+1)
			sb.WriteString(",")
		}
		sb.WriteString("}")
	case []any:
		sb.WriteString("[")
		if len(t) > 0 {
			shape(sb, t[0], depth+1)
		}
		sb.WriteString("]")
	case string:
		sb.WriteString("s")
	case float64:
		sb.WriteString("n")
	case bool:
		sb.WriteString("b")
	default:
		sb.WriteString("0")
	}
}

// Limit is what a site did when it blocked or slowed this project's
// browsers.
type Limit struct {
	Status        string `json:"status"`        // 429, 403 or challenge
	Count         int    `json:"count"`         // times seen
	RetryAfterSec int    `json:"retryAfterSec"` // largest Retry-After the site sent
	GapMs         int64  `json:"gapMs"`         // smallest gap since the previous load on the site that was blocked
	SafePaceMs    int64  `json:"safePaceMs"`    // suggested gap between loads
}

// Merge folds a new block into what was known.
func (l Limit) Merge(retryAfterSec int, gapMs int64) Limit {
	l.Count++
	l.RetryAfterSec = max(l.RetryAfterSec, min(max(retryAfterSec, 0), 3600))
	if gapMs > 0 && (l.GapMs == 0 || gapMs < l.GapMs) {
		l.GapMs = gapMs
	}
	pace := int64(l.RetryAfterSec) * 1000
	if l.GapMs > 0 {
		pace = max(pace, l.GapMs*2)
	}
	l.SafePaceMs = min(max(pace, 1000), 60000)
	return l
}

// Skill is a compiled micro-skill registered for an origin (see the
// compile contract).
type Skill struct {
	Name    string          `json:"name"`
	Ref     string          `json:"ref"`
	Version int             `json:"version"`
	Params  []string        `json:"params,omitempty"`
	Hash    string          `json:"hash"`
	Program json.RawMessage `json:"program,omitempty"`
}

var (
	skillNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	refRe       = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	paramRe     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,39}$`)
	hashRe      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	placeholder = regexp.MustCompile(`\{\{\s*[A-Za-z][A-Za-z0-9_]{0,39}\s*\}\}`)
)

// MaxProgram bounds a registered skill's program, in bytes.
const MaxProgram = 32 << 10

// CheckSkill validates a skill registration. The ref is the compiler's id
// and may look like a token, so it is checked for shape only.
func CheckSkill(origin string, s Skill) error {
	if o, ok := Origin(origin); !ok || o != origin {
		return errors.New("origin must be scheme://host[:port], like https://shop.example.com")
	}
	if !skillNameRe.MatchString(s.Name) {
		return errors.New("name must match ^[a-z][a-z0-9_-]{0,39}$, like login, search or export")
	}
	if !refRe.MatchString(s.Ref) {
		return errors.New("ref must be 1-128 letters, digits or _ . : -")
	}
	if s.Version < 1 {
		return errors.New("version must be 1 or more")
	}
	if len(s.Params) > 16 {
		return errors.New("at most 16 params")
	}
	for _, p := range s.Params {
		if !paramRe.MatchString(p) {
			return fmt.Errorf("param %q must match ^[A-Za-z][A-Za-z0-9_]{0,39}$", p)
		}
	}
	if !hashRe.MatchString(s.Hash) {
		return errors.New("hash must be the program's sha256 in lower-case hex")
	}
	if len(s.Program) > 0 {
		if len(s.Program) > MaxProgram {
			return fmt.Errorf("program is over %d bytes", MaxProgram)
		}
		var v any
		if err := json.Unmarshal(s.Program, &v); err != nil {
			return errors.New("program must be JSON")
		}
		if err := structural(v, "", 0); err != nil {
			return err
		}
	}
	return nil
}

var secretKeys = regexp.MustCompile(`(?i)pass(word|wd)?|secret|token|cookie|session|auth|api[-_]?key|otp|ssn|card|cvv|email|phone`)

// structural checks that a program carries structure, not data: no string
// that looks like a secret or personal data, and fields named like secrets
// hold only {{param}} placeholders.
func structural(v any, key string, depth int) error {
	if depth > 32 {
		return errors.New("program is nested too deeply")
	}
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			if Sensitive(k) {
				return fmt.Errorf("program has a key that looks like a secret or personal data")
			}
			if err := structural(c, k, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for _, c := range t {
			if err := structural(c, key, depth+1); err != nil {
				return err
			}
		}
	case string:
		rest := placeholder.ReplaceAllString(t, "")
		if secretKeys.MatchString(key) && strings.TrimSpace(rest) != "" && !isLocatorKey(key) {
			return fmt.Errorf("program field %q holds a literal; secrets and personal data must be {{params}}", key)
		}
		if Sensitive(rest) {
			return fmt.Errorf("program field %q holds a value that looks like a secret or personal data; make it a {{param}}", key)
		}
	}
	return nil
}

// isLocatorKey: a field naming where to act (a selector) may mention
// password or email, as in input[type=password].
func isLocatorKey(k string) bool {
	k = strings.ToLower(k)
	return strings.Contains(k, "selector") || strings.Contains(k, "locator") || strings.HasSuffix(k, "ref") || k == "target"
}
