// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func minimum(t *testing.T, m contract.SafeActionsMinimum) *contract.SafeActionsMinimum {
	t.Helper()
	n, err := NormalizeMinimum(&m)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func session(t *testing.T, s *contract.SafeActions) *contract.SafeActions {
	t.Helper()
	n, err := Normalize(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNormalizeMinimum(t *testing.T) {
	for _, c := range []struct {
		in   contract.SafeActionsMinimum
		want string // error substring, "" for valid
	}{
		{contract.SafeActionsMinimum{Mode: " HOLD "}, ""},
		{contract.SafeActionsMinimum{Mode: "off", AllowMCPApprove: true}, ""},
		{contract.SafeActionsMinimum{Mode: "block", Rules: []contract.SafeRule{{Action: "Allow", Methods: []string{"post"}, URL: "*://a.test/*"}}}, ""},
		{contract.SafeActionsMinimum{}, "minimum.mode must be off, hold or block"},
		{contract.SafeActionsMinimum{Mode: "maybe"}, "minimum.mode must be off, hold or block"},
		{contract.SafeActionsMinimum{Mode: "off", Rules: []contract.SafeRule{{Action: "hold", Methods: []string{"GET"}}}}, "minimum.rules need mode hold or block"},
		{contract.SafeActionsMinimum{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow"}}}, "minimum.rules[0] needs methods, a url, or both"},
		{contract.SafeActionsMinimum{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", URL: "x"}}}, "minimum.rules[0].url"},
	} {
		got, err := NormalizeMinimum(&c.in)
		if c.want == "" {
			if err != nil {
				t.Errorf("%+v: %v", c.in, err)
			} else if got.Mode != strings.ToLower(strings.TrimSpace(c.in.Mode)) {
				t.Errorf("%+v: mode %q", c.in, got.Mode)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: error %v, want %q", c.in, err, c.want)
		}
	}
	if got, _ := NormalizeMinimum(&contract.SafeActionsMinimum{Mode: "block", Rules: []contract.SafeRule{{Action: "Allow", Methods: []string{"post", "POST"}}}}); got.Rules[0].Action != "allow" || len(got.Rules[0].Methods) != 1 || got.Rules[0].Methods[0] != "POST" {
		t.Errorf("rules not canonical: %+v", got.Rules)
	}
}

// TestEffective covers each way a session request could loosen the minimum:
// no policy, mode off, allow rules, mcpApprove, onTimeout approve, and a
// minimum of its own.
func TestEffective(t *testing.T) {
	const post, page = "POST", "https://shop.test/checkout"
	verdict := func(t *testing.T, s *contract.SafeActions) Verdict {
		t.Helper()
		v, _ := compile(t, *s).Classify(post, page)
		return v
	}
	allowAll := &contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", URL: "*://*/*"}}}
	selfApprove := &contract.SafeActions{Mode: "hold", MCPApprove: true}
	approveOnTimeout := &contract.SafeActions{Mode: "hold", OnTimeout: "approve"}

	t.Run("no minimum keeps today's behaviour", func(t *testing.T) {
		for _, s := range []*contract.SafeActions{nil, allowAll, selfApprove, approveOnTimeout} {
			n := session(t, s)
			got, err := Effective(nil, n)
			if err != nil || got != n {
				t.Errorf("%+v: got %+v, %v; want the request unchanged", s, got, err)
			}
		}
	})

	t.Run("mcpApprove and onTimeout approve need the minimum's leave", func(t *testing.T) {
		for _, mode := range []string{"off", "hold", "block"} {
			strict := minimum(t, contract.SafeActionsMinimum{Mode: mode})
			for _, s := range []*contract.SafeActions{selfApprove, approveOnTimeout} {
				_, err := Effective(strict, session(t, s))
				if !errors.Is(err, ErrBelowMinimum) || !strings.HasPrefix(err.Error(), "browserSettings.safeActions.") {
					t.Errorf("%s minimum, %+v: %v, want ErrBelowMinimum", mode, s, err)
				}
			}
			lenient := minimum(t, contract.SafeActionsMinimum{Mode: mode, AllowMCPApprove: true, AllowOnTimeoutApprove: true})
			got, err := Effective(lenient, session(t, &contract.SafeActions{Mode: "hold", MCPApprove: true, OnTimeout: "approve"}))
			if err != nil || !got.MCPApprove || got.OnTimeout != "approve" {
				t.Errorf("%s minimum that allows both: %+v, %v", mode, got, err)
			}
			// Allowing one does not allow the other.
			if _, err := Effective(minimum(t, contract.SafeActionsMinimum{Mode: mode, AllowMCPApprove: true}), session(t, approveOnTimeout)); !errors.Is(err, ErrBelowMinimum) {
				t.Errorf("%s minimum allowing mcpApprove only let onTimeout approve through: %v", mode, err)
			}
			if _, err := Effective(minimum(t, contract.SafeActionsMinimum{Mode: mode, AllowOnTimeoutApprove: true}), session(t, selfApprove)); !errors.Is(err, ErrBelowMinimum) {
				t.Errorf("%s minimum allowing onTimeout approve only let mcpApprove through: %v", mode, err)
			}
		}
	})

	t.Run("a minimum in mode off leaves the holds to the session", func(t *testing.T) {
		m := minimum(t, contract.SafeActionsMinimum{Mode: "off"})
		for _, s := range []*contract.SafeActions{nil, allowAll} {
			n := session(t, s)
			if got, err := Effective(m, n); err != nil || got != n {
				t.Errorf("%+v: %+v, %v", s, got, err)
			}
		}
	})

	t.Run("a holding minimum applies whatever the session asks", func(t *testing.T) {
		for _, mode := range []string{"hold", "block"} {
			want := map[string]Verdict{"hold": Hold, "block": Block}[mode]
			m := minimum(t, contract.SafeActionsMinimum{Mode: mode})
			for _, s := range []*contract.SafeActions{nil, {Mode: "off"}, {Mode: "hold"}, allowAll, {Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", Methods: []string{"POST"}}}}} {
				got, err := Effective(m, session(t, s))
				if err != nil {
					t.Fatalf("%s, %+v: %v", mode, s, err)
				}
				if got == nil || got.Minimum == nil || got.Minimum.Mode != mode {
					t.Fatalf("%s, %+v: effective %+v carries no minimum", mode, s, got)
				}
				if v := verdict(t, got); v != want {
					t.Errorf("%s minimum, session %+v: POST is %v, want %v", mode, s, v, want)
				}
				if got.MCPApprove || got.OnTimeout != "reject" {
					t.Errorf("%s, %+v: mcpApprove %v, onTimeout %q", mode, s, got.MCPApprove, got.OnTimeout)
				}
			}
		}
		// The session can tighten: block mode over a hold minimum blocks.
		got, _ := Effective(minimum(t, contract.SafeActionsMinimum{Mode: "hold"}), session(t, &contract.SafeActions{Mode: "block"}))
		if v := verdict(t, got); v != Block {
			t.Errorf("block session over a hold minimum: %v", v)
		}
		// The operator's own exemption applies to sessions with no policy.
		m := minimum(t, contract.SafeActionsMinimum{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", Methods: []string{"POST"}, URL: "*://shop.test/checkout"}}})
		got, _ = Effective(m, nil)
		if v := verdict(t, got); v != Allow {
			t.Errorf("the minimum's allow rule: %v", v)
		}
		if v, rule := compile(t, *got).Classify(post, "https://mail.test/send"); v != Hold || rule != "" {
			t.Errorf("POST elsewhere under the minimum: %v %q", v, rule)
		}
		// A session that holds what the operator exempted still holds it.
		got, _ = Effective(m, session(t, &contract.SafeActions{Mode: "hold"}))
		if v := verdict(t, got); v != Hold {
			t.Errorf("a session hold over the minimum's exemption: %v", v)
		}
	})

	t.Run("a session cannot bring its own minimum", func(t *testing.T) {
		s := &contract.SafeActions{Mode: "hold", Minimum: &contract.SafeActionsMinimum{Mode: "hold", AllowMCPApprove: true}}
		_, err := Effective(nil, session(t, s))
		if err == nil || errors.Is(err, ErrBelowMinimum) || !strings.Contains(err.Error(), "minimum") {
			t.Errorf("got %v", err)
		}
	})
}

// TestFloorIsTheStricterOfTwo checks the merged policy against a reference
// on random policies and requests: every request gets exactly the stricter
// of the verdicts the session's policy and the minimum would give on their
// own, after the trip to the agent as JSON.
func TestFloorIsTheStricterOfTwo(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	urls := []string{"https://shop.test/checkout", "https://shop.test/cart", "https://mail.test/send", "http://shop.test:8080/checkout", "https://cdn.test/a.png", "data:text/plain,x"}
	patterns := []string{"", "*://shop.test/*", "https://shop.test/checkout", "*://mail.test/*", "*://*/*", "https://cdn.test/*"}
	methods := []string{"GET", "POST", "PUT", "DELETE", "HEAD", "OPTIONS", "PATCH"}
	actions := []string{"allow", "hold", "block"}
	rules := func() []contract.SafeRule {
		var out []contract.SafeRule
		for range r.IntN(5) {
			rl := contract.SafeRule{Action: actions[r.IntN(3)], URL: patterns[r.IntN(len(patterns))]}
			for range r.IntN(3) {
				rl.Methods = append(rl.Methods, methods[r.IntN(len(methods))])
			}
			if rl.URL == "" && len(rl.Methods) == 0 {
				rl.Methods = []string{"POST"}
			}
			out = append(out, rl)
		}
		return out
	}
	for i := range 3000 {
		m := minimum(t, contract.SafeActionsMinimum{Mode: []string{"off", "hold", "block"}[r.IntN(3)], AllowMCPApprove: true, AllowOnTimeoutApprove: true})
		if m.Mode != "off" {
			m = minimum(t, contract.SafeActionsMinimum{Mode: m.Mode, Rules: rules(), AllowMCPApprove: true, AllowOnTimeoutApprove: true})
		}
		var s *contract.SafeActions
		if r.IntN(4) > 0 {
			s = session(t, &contract.SafeActions{Mode: []string{"hold", "block"}[r.IntN(2)], Rules: rules()})
		}
		eff, err := Effective(m, s)
		if err != nil {
			t.Fatal(err)
		}
		// The agent gets the policy as JSON in its configuration.
		raw, err := json.Marshal(eff)
		if err != nil {
			t.Fatal(err)
		}
		var sent *contract.SafeActions
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Fatal(err)
		}
		got, err := Compile(sent)
		if err != nil {
			t.Fatal(err)
		}
		alone, err := Compile(s)
		if err != nil {
			t.Fatal(err)
		}
		var floor *Policy
		if m.Mode != "off" {
			floor = compile(t, contract.SafeActions{Mode: m.Mode, Rules: m.Rules})
		}
		if got.HoldsSafeMethods() != (alone.HoldsSafeMethods() || floor.HoldsSafeMethods()) {
			t.Fatalf("case %d: HoldsSafeMethods %v, session %v, minimum %v", i, got.HoldsSafeMethods(), alone.HoldsSafeMethods(), floor.HoldsSafeMethods())
		}
		for _, u := range urls {
			for _, meth := range methods {
				sv, _ := alone.Classify(meth, u)
				fv, frule := floor.Classify(meth, u)
				want := max(sv, fv)
				v, rule := got.Classify(meth, u)
				if v != want {
					t.Fatalf("case %d: %s %s: %v, want %v (session %v, minimum %v)\nminimum %+v\nsession %+v", i, meth, u, v, want, sv, fv, m, s)
				}
				if s != nil && fv > sv && rule != strings.TrimSuffix("minimum."+frule, ".") {
					t.Fatalf("case %d: %s %s decided by the minimum, rule %q (minimum's %q)", i, meth, u, rule, frule)
				}
			}
		}
	}
}
