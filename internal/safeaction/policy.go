// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package safeaction decides which browser requests safe-action mode holds,
// and describes a held request for people: masked URL, headers and body, and
// a deterministic one-line summary (docs/safe-actions.md).
package safeaction

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/navpolicy"
)

// Limits of browserSettings.safeActions.
const (
	MaxRules         = 100
	DefaultTimeout   = 2 * time.Minute
	MinTimeout       = time.Second
	MaxTimeout       = time.Hour
	MaxPending       = 100
	maxMethodsInRule = 16
)

// Verdict is what happens to one request.
type Verdict int

// The verdicts: pass the request, hold it for a decision, or fail it.
const (
	Allow Verdict = iota
	Hold
	Block
)

func (v Verdict) String() string {
	switch v {
	case Hold:
		return "hold"
	case Block:
		return "block"
	}
	return "allow"
}

type rule struct {
	verdict Verdict
	methods []string
	url     *navpolicy.URLPattern
	label   string
}

// Policy is a compiled contract.SafeActions. A nil *Policy holds nothing.
type Policy struct {
	block     bool
	rules     []rule
	Timeout   time.Duration
	OnTimeout Verdict // Allow (approve) or Block (reject)
	// Screenshots is whether each held request gets a screenshot.
	Screenshots bool
	// Mandates is whether the session names mandates: held requests get
	// their payment read (Transaction) and 402 responses are held as x402
	// payments (docs/mandates.md).
	Mandates bool
}

func bad(format string, args ...any) error {
	return fmt.Errorf("browserSettings.safeActions"+format, args...)
}

// Normalize validates c and returns it in canonical form: mode lower case,
// methods upper case, the default timeout filled in. Mode off (or empty)
// returns nil: the session holds nothing. Error messages start with
// browserSettings.safeActions.
func Normalize(c *contract.SafeActions) (*contract.SafeActions, error) {
	if c == nil {
		return nil, nil
	}
	out := *c
	out.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	switch out.Mode {
	case "", contract.SafeOff:
		if len(c.Rules) > 0 || c.TimeoutMS != 0 || c.OnTimeout != "" || c.MCPApprove || c.Screenshots != nil || len(c.Mandates) > 0 {
			return nil, bad(".mode must be hold or block when rules, timeoutMs, onTimeout, mcpApprove, screenshots or mandates are set")
		}
		return nil, nil
	case contract.SafeHold, contract.SafeBlock:
	default:
		return nil, bad(".mode must be off, hold or block")
	}
	switch {
	case c.TimeoutMS == 0:
		out.TimeoutMS = DefaultTimeout.Milliseconds()
	case c.TimeoutMS < MinTimeout.Milliseconds() || c.TimeoutMS > MaxTimeout.Milliseconds():
		return nil, bad(".timeoutMs must be between %d and %d", MinTimeout.Milliseconds(), MaxTimeout.Milliseconds())
	}
	switch out.OnTimeout = strings.ToLower(strings.TrimSpace(c.OnTimeout)); out.OnTimeout {
	case "":
		out.OnTimeout = "reject"
	case "reject", "approve":
	default:
		return nil, bad(".onTimeout must be reject or approve")
	}
	if len(c.Rules) > MaxRules {
		return nil, bad(".rules accepts at most %d rules", MaxRules)
	}
	out.Rules = make([]contract.SafeRule, 0, len(c.Rules))
	for i, r := range c.Rules {
		n := contract.SafeRule{Action: strings.ToLower(strings.TrimSpace(r.Action)), URL: strings.TrimSpace(r.URL)}
		switch n.Action {
		case "allow", "hold", "block":
		default:
			return nil, bad(".rules[%d].action must be allow, hold or block", i)
		}
		if len(r.Methods) > maxMethodsInRule {
			return nil, bad(".rules[%d].methods accepts at most %d methods", i, maxMethodsInRule)
		}
		for _, m := range r.Methods {
			m = strings.ToUpper(strings.TrimSpace(m))
			if !token(m) {
				return nil, bad(".rules[%d].methods entry %q is not an HTTP method", i, m)
			}
			if !slices.Contains(n.Methods, m) {
				n.Methods = append(n.Methods, m)
			}
		}
		if n.URL != "" {
			if _, err := navpolicy.ParseURLPattern(n.URL); err != nil {
				return nil, bad(".rules[%d].url %s", i, err.Error())
			}
		}
		if n.URL == "" && len(n.Methods) == 0 {
			return nil, bad(".rules[%d] needs methods, a url, or both", i)
		}
		out.Rules = append(out.Rules, n)
	}
	if len(c.Mandates) > 0 {
		switch {
		case out.Mode != contract.SafeHold:
			return nil, bad(".mandates needs mode hold")
		case out.OnTimeout == "approve":
			return nil, bad(".mandates cannot be combined with onTimeout approve: a timeout would approve payments no mandate allows")
		case len(c.Mandates) > MaxMandates:
			return nil, bad(".mandates accepts at most %d mandates", MaxMandates)
		}
		out.Mandates = make([]string, 0, len(c.Mandates))
		for _, id := range c.Mandates {
			if !mandateID.MatchString(id) {
				return nil, bad(".mandates entry %q is not a mandate ID (mdt_ and 32 hex digits)", id)
			}
			if !slices.Contains(out.Mandates, id) {
				out.Mandates = append(out.Mandates, id)
			}
		}
	}
	return &out, nil
}

// MaxMandates is the most mandates one session names.
const MaxMandates = 10

var mandateID = regexp.MustCompile(`^mdt_[0-9a-f]{32}$`)

// token reports whether m is an HTTP method token (RFC 9110 tchar, upper
// cased), at most 32 characters.
func token(m string) bool {
	if m == "" || len(m) > 32 {
		return false
	}
	for _, c := range m {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("!#$%&'*+-.^_|", c) {
			return false
		}
	}
	return true
}

// Compile normalizes and compiles c; nil, or mode off, compiles to nil.
func Compile(c *contract.SafeActions) (*Policy, error) {
	n, err := Normalize(c)
	if err != nil || n == nil {
		return nil, err
	}
	p := &Policy{block: n.Mode == contract.SafeBlock, Timeout: time.Duration(n.TimeoutMS) * time.Millisecond, OnTimeout: Block, Screenshots: n.Screenshots == nil || *n.Screenshots,
		Mandates: len(n.Mandates) > 0}
	if n.OnTimeout == "approve" {
		p.OnTimeout = Allow
	}
	for i, r := range n.Rules {
		cr := rule{methods: r.Methods, label: fmt.Sprintf("rules[%d]", i)}
		switch r.Action {
		case "allow":
			cr.verdict = Allow
		case "hold":
			cr.verdict = Hold
		default:
			cr.verdict = Block
		}
		if r.URL != "" {
			u, err := navpolicy.ParseURLPattern(r.URL)
			if err != nil {
				return nil, errors.New("unreachable: normalized rule did not parse")
			}
			cr.url = &u
		}
		p.rules = append(p.rules, cr)
	}
	return p, nil
}

// safeMethods pass unless a rule says otherwise.
var safeMethods = []string{"GET", "HEAD", "OPTIONS"}

// PausedTypes are the CDP resource types safe-action mode pauses when
// nothing else needs every request: the ones that can carry a write or a
// side effect. Image, Font, Stylesheet, Script, Media, TextTrack, Manifest
// and Preflight requests are always GET, HEAD or OPTIONS, so a hold rule
// for a GET path does not reach them (an image pixel URL, say).
// They are exactly the types Chromium accepts in a Fetch filter, less the
// always-GET ones: it refuses WebSocket, Prefetch, SignedExchange and FedCM
// there ("Unknown resource type in fetch filter"), and an unknown type makes
// Fetch.enable fail, which ends the session at start (docs/safe-actions.md).
var PausedTypes = []string{"Document", "XHR", "Fetch", "Ping", "EventSource", "CSPViolationReport", "Other"}

// Network reports whether raw is a URL that leaves the browser (http or
// https). data:, blob: and the like are never held.
func Network(raw string) bool {
	l := strings.ToLower(raw)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// Classify decides one request: the first matching rule, else hold every
// method but GET, HEAD and OPTIONS. In block mode a hold becomes a block.
// rule names the rule that decided ("rules[2]"), empty for the built-in
// classification.
func (p *Policy) Classify(method, raw string) (v Verdict, rule string) {
	if p == nil || !Network(raw) {
		return Allow, ""
	}
	method = strings.ToUpper(method)
	v = Hold
	if slices.Contains(safeMethods, method) {
		v = Allow
	}
	for _, r := range p.rules {
		if len(r.methods) > 0 && !slices.Contains(r.methods, method) {
			continue
		}
		if r.url != nil && !r.url.Match(raw) {
			continue
		}
		v, rule = r.verdict, r.label
		break
	}
	if v == Hold && p.block {
		v = Block
	}
	return v, rule
}

// ClassifyRequest is Classify for a request with its headers: one that asks
// the server to treat it as another method (MethodOverride) gets the
// stricter verdict of the two, and a warning naming the override.
func (p *Policy) ClassifyRequest(method, raw string, h map[string]string) (v Verdict, rule string, warnings []string) {
	v, rule = p.Classify(method, raw)
	m := MethodOverride(h, raw)
	if p == nil || !Network(raw) || m == "" || m == strings.ToUpper(method) {
		return v, rule, nil
	}
	if ov, orule := p.Classify(m, raw); ov > v {
		v, rule = ov, orule
	}
	return v, rule, []string{"asks the site to treat it as " + m + " (method override)"}
}

// HoldsSafeMethods reports whether a rule can hold or block a GET, HEAD or
// OPTIONS request. Those can be any resource type (an image, a script, a
// stylesheet, a prefetch), so the interceptor then pauses every request,
// not only PausedTypes.
func (p *Policy) HoldsSafeMethods() bool {
	if p == nil {
		return false
	}
	for _, r := range p.rules {
		if r.verdict == Allow {
			continue
		}
		if len(r.methods) == 0 {
			return true
		}
		for _, m := range r.methods {
			if slices.Contains(safeMethods, m) {
				return true
			}
		}
	}
	return false
}
