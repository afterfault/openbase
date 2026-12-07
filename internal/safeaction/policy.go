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
	block bool
	rules []rule
	// floor is the compiled project minimum (contract.SafeActions.Minimum),
	// nil when there is none. Classify takes the stricter verdict of the
	// two.
	floor     *Policy
	Timeout   time.Duration
	OnTimeout Verdict // Allow (approve) or Block (reject)
	// Screenshots is whether each held request gets a screenshot.
	Screenshots bool
	// Mandates is whether the session names mandates: held requests get
	// their payment read (Transaction) and 402 responses are held as x402
	// payments (docs/mandates.md).
	Mandates bool
}

const sessionField = "browserSettings.safeActions"

func bad(format string, args ...any) error {
	return fmt.Errorf(sessionField+format, args...)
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
		if len(c.Rules) > 0 || c.TimeoutMS != 0 || c.OnTimeout != "" || c.MCPApprove || c.Screenshots != nil || c.Minimum != nil || len(c.Mandates) > 0 {
			return nil, bad(".mode must be hold or block when rules, timeoutMs, onTimeout, mcpApprove, screenshots, minimum or mandates are set")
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
	var err error
	if out.Rules, err = normalizeRules(sessionField, c.Rules); err != nil {
		return nil, err
	}
	if c.Minimum != nil {
		if out.Minimum, err = NormalizeMinimum(c.Minimum); err != nil {
			return nil, err
		}
		if out.Minimum.Mode == contract.SafeOff {
			out.Minimum = nil
		}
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

// normalizeRules validates rules and returns them in canonical form; field
// names the setting in error messages.
func normalizeRules(field string, rules []contract.SafeRule) ([]contract.SafeRule, error) {
	if len(rules) > MaxRules {
		return nil, fmt.Errorf("%s.rules accepts at most %d rules", field, MaxRules)
	}
	out := make([]contract.SafeRule, 0, len(rules))
	for i, r := range rules {
		n := contract.SafeRule{Action: strings.ToLower(strings.TrimSpace(r.Action)), URL: strings.TrimSpace(r.URL)}
		switch n.Action {
		case "allow", "hold", "block":
		default:
			return nil, fmt.Errorf("%s.rules[%d].action must be allow, hold or block", field, i)
		}
		if len(r.Methods) > maxMethodsInRule {
			return nil, fmt.Errorf("%s.rules[%d].methods accepts at most %d methods", field, i, maxMethodsInRule)
		}
		for _, m := range r.Methods {
			m = strings.ToUpper(strings.TrimSpace(m))
			if !token(m) {
				return nil, fmt.Errorf("%s.rules[%d].methods entry %q is not an HTTP method", field, i, m)
			}
			if !slices.Contains(n.Methods, m) {
				n.Methods = append(n.Methods, m)
			}
		}
		if n.URL != "" {
			if _, err := navpolicy.ParseURLPattern(n.URL); err != nil {
				return nil, fmt.Errorf("%s.rules[%d].url %s", field, i, err.Error())
			}
		}
		if n.URL == "" && len(n.Methods) == 0 {
			return nil, fmt.Errorf("%s.rules[%d] needs methods, a url, or both", field, i)
		}
		out = append(out, n)
	}
	return out, nil
}

// minimumField names a project minimum in error messages.
const minimumField = "minimum"

// NormalizeMinimum validates a project's minimum hold policy and returns it
// in canonical form. Mode is required: off, hold or block. A nil m returns
// nil (no minimum: every session chooses its own holds).
func NormalizeMinimum(m *contract.SafeActionsMinimum) (*contract.SafeActionsMinimum, error) {
	if m == nil {
		return nil, nil
	}
	out := *m
	out.Mode = strings.ToLower(strings.TrimSpace(m.Mode))
	switch out.Mode {
	case contract.SafeOff:
		if len(m.Rules) > 0 {
			return nil, errors.New(minimumField + ".rules need mode hold or block")
		}
	case contract.SafeHold, contract.SafeBlock:
	default:
		return nil, errors.New(minimumField + ".mode must be off, hold or block")
	}
	var err error
	if out.Rules, err = normalizeRules(minimumField, m.Rules); err != nil {
		return nil, err
	}
	if len(out.Rules) == 0 {
		out.Rules = nil
	}
	return &out, nil
}

// ErrBelowMinimum marks a session setting that the project's minimum hold
// policy does not allow (errors.Is).
var ErrBelowMinimum = errors.New("not allowed by the project's minimum hold policy")

type belowMinimum string

func (e belowMinimum) Error() string        { return string(e) }
func (e belowMinimum) Is(target error) bool { return target == ErrBelowMinimum }

// Effective layers a session's request s on its project's minimum m, both
// normalized (Normalize, NormalizeMinimum), and returns the session's
// policy. The session can only tighten the minimum:
//
//   - no minimum (nil) leaves s as it is: today's behaviour;
//   - mcpApprove, and onTimeout approve, are refused (ErrBelowMinimum)
//     unless the minimum allows them;
//   - a minimum with mode hold or block applies whatever s asks: a session
//     with no policy, or mode off, gets the minimum's, and a session with
//     its own keeps it and carries the minimum in Minimum, so a request is
//     decided by the stricter of the two (Policy.Classify). An allow rule of
//     the session's cannot release what the minimum holds.
//
// A session request that sets Minimum itself is refused.
func Effective(m *contract.SafeActionsMinimum, s *contract.SafeActions) (*contract.SafeActions, error) {
	if s != nil && s.Minimum != nil {
		return nil, bad(".minimum is the project's, set by the operator; a session cannot set it")
	}
	if m == nil {
		return s, nil
	}
	if s != nil && s.MCPApprove && !m.AllowMCPApprove {
		return nil, belowMinimum(sessionField + ".mcpApprove is not allowed: the project's minimum hold policy, set by the operator, does not let sessions approve their own held requests over MCP")
	}
	if s != nil && s.OnTimeout == "approve" && !m.AllowOnTimeoutApprove {
		return nil, belowMinimum(sessionField + ".onTimeout approve is not allowed: the project's minimum hold policy, set by the operator, does not let held requests be sent without a decision")
	}
	if m.Mode == contract.SafeOff {
		return s, nil
	}
	floor := *m
	floor.Rules = slices.Clone(m.Rules)
	if s == nil {
		return &contract.SafeActions{Mode: m.Mode, Rules: slices.Clone(m.Rules), TimeoutMS: DefaultTimeout.Milliseconds(), OnTimeout: "reject", Minimum: &floor}, nil
	}
	out := *s
	out.Minimum = &floor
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
	if m := n.Minimum; m != nil {
		if p.floor, err = Compile(&contract.SafeActions{Mode: m.Mode, Rules: m.Rules}); err != nil {
			return nil, err
		}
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
// classification. With a project minimum the stricter of the session's
// verdict and the minimum's wins; rule is then "minimum" or
// "minimum.rules[1]" when the minimum's is the stricter.
func (p *Policy) Classify(method, raw string) (v Verdict, rule string) {
	if p == nil || !Network(raw) {
		return Allow, ""
	}
	v, rule = p.classify(method, raw)
	if p.floor != nil {
		if fv, frule := p.floor.classify(method, raw); fv > v {
			v, rule = fv, minimumField
			if frule != "" {
				rule += "." + frule
			}
		}
	}
	return v, rule
}

// classify is Classify for this policy alone, without its floor.
func (p *Policy) classify(method, raw string) (v Verdict, rule string) {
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
	if p.floor.HoldsSafeMethods() {
		return true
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
