// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// A session request is layered on the project's minimum in params, which
// every create path (REST, MCP, forks, checkpoints) goes through.
func TestSessionParamsApplyTheHoldMinimum(t *testing.T) {
	params := func(t *testing.T, hold *contract.SafeActionsMinimum, settings string) (store.CreateParams, error) {
		t.Helper()
		var req createRequest
		if err := json.Unmarshal([]byte(`{"browserSettings":`+settings+`}`), &req); err != nil {
			t.Fatal(err)
		}
		return req.params(config.Config{}, store.Project{}, nil, hold)
	}
	hold := &contract.SafeActionsMinimum{Mode: "hold"}

	// No minimum: today's behaviour, self-approval included.
	in, err := params(t, nil, `{"safeActions":{"mode":"hold","mcpApprove":true,"onTimeout":"approve"}}`)
	if err != nil || !in.Observe.SafeActions.MCPApprove || in.Observe.SafeActions.Minimum != nil {
		t.Fatalf("no minimum: %+v, %v", in.Observe.SafeActions, err)
	}
	if in, err = params(t, nil, `{}`); err != nil || in.Observe.SafeActions != nil {
		t.Fatalf("no minimum, no request: %+v, %v", in.Observe.SafeActions, err)
	}

	// A holding minimum: a session that asks for nothing, or off, holds.
	for _, s := range []string{`{}`, `{"safeActions":{"mode":"off"}}`, `{"safeActions":{"mode":"hold","rules":[{"action":"allow","url":"*://*/*"}]}}`} {
		in, err := params(t, hold, s)
		if err != nil || in.Observe.SafeActions == nil || in.Observe.SafeActions.Minimum == nil || in.Observe.SafeActions.Minimum.Mode != "hold" {
			t.Errorf("%s: %+v, %v", s, in.Observe.SafeActions, err)
		}
	}

	// Loosening settings are a 403 naming the setting.
	for _, s := range []string{`{"safeActions":{"mode":"hold","mcpApprove":true}}`, `{"safeActions":{"mode":"hold","onTimeout":"approve"}}`} {
		_, err := params(t, hold, s)
		var p problem
		if !errors.As(err, &p) || p.code != http.StatusForbidden || !strings.HasPrefix(p.message, "browserSettings.safeActions.") {
			t.Errorf("%s: %v, want a 403", s, err)
		}
	}
	// So is a minimum the session brings itself, with or without one set.
	for _, h := range []*contract.SafeActionsMinimum{nil, hold} {
		_, err := params(t, h, `{"safeActions":{"mode":"hold","minimum":{"mode":"off","allowMcpApprove":true}}}`)
		var p problem
		if !errors.As(err, &p) || p.code != http.StatusBadRequest || !strings.Contains(p.message, "safeActions.minimum") {
			t.Errorf("minimum %+v: %v, want a 400", h, err)
		}
	}
}

// BugReportForkMinimum: a checkpoint fork's record got the minimum alone
// while its restored agent kept the source's policy. A fork gets its
// source's own policy with the project's current minimum on top, which the
// rebind gives the agent; one its restored browser cannot hold with, or
// whose source settings fall below the minimum, is refused.
func TestForkHoldsLayerTheMinimumOnTheSource(t *testing.T) {
	hold := &contract.SafeActionsMinimum{Mode: "hold"}
	allowAll := &contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", URL: "*://*/*"}}, TimeoutMS: 60000, OnTimeout: "reject",
		Minimum: &contract.SafeActionsMinimum{Mode: "off"}}

	out, err := forkHolds(hold, allowAll)
	if err != nil || out == nil || out.Minimum == nil || out.Minimum.Mode != "hold" || len(out.Rules) != 1 || out.TimeoutMS != 60000 {
		t.Fatalf("fork of an allow-all session: %+v, %v", out, err)
	}
	if allowAll.Minimum.Mode != "off" {
		t.Fatal("forkHolds changed the source's settings")
	}
	// No minimum now: the source's own policy, without its old minimum.
	if out, err = forkHolds(nil, allowAll); err != nil || out == nil || out.Minimum != nil {
		t.Fatalf("no minimum: %+v, %v", out, err)
	}
	if out, err = forkHolds(nil, nil); err != nil || out != nil {
		t.Fatalf("nothing held, no minimum: %+v, %v", out, err)
	}
	refused := func(t *testing.T, m *contract.SafeActionsMinimum, src *contract.SafeActions, want string) {
		t.Helper()
		_, err := forkHolds(m, src)
		var p problem
		if !errors.As(err, &p) || p.code != http.StatusForbidden || !strings.Contains(p.message, want) {
			t.Errorf("%+v: %v, want a 403 with %q", src, err, want)
		}
	}
	refused(t, hold, nil, "held none")
	self := *allowAll
	self.MCPApprove = true
	refused(t, hold, &self, "mcpApprove")
}
