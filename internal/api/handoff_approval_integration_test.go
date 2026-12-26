// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// The agent has the links its own tools made, so holding one must not
// approve what the agent may not: that takes an API key of the project.
func TestAgentHandoffApprovalNeedsKey(t *testing.T) {
	f := mdSetup(t)
	ctx := t.Context()
	m := http.NewServeMux()
	f.a.actionRoutes(m)
	key := func(p string) string {
		k, err := auth.NewAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.db.CreateKey(ctx, p, "person", auth.Digest(k)); err != nil {
			t.Fatal(err)
		}
		return k
	}
	other, err := f.db.CreateProject(ctx, "other", 1)
	if err != nil {
		t.Fatal(err)
	}
	mine, theirs := key(f.p.ID), key(other)

	send := func(method, path, apiKey string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(""))
		if apiKey != "" {
			r.Header.Set("X-BB-API-Key", apiKey)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	// link is the query a live-view request of a handoff link carries.
	link := func(s store.Session, byAgent bool) string {
		h, u, err := f.a.CreateHandoff(ctx, store.Handoff{ProjectID: f.p.ID, SessionID: s.ID, Message: "m", AllowInput: true, ByAgent: byAgent}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		p, err := url.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		return url.Values{"handoff": {h.ID}, "token": {p.Query().Get("token")}}.Encode()
	}
	needsKey := func(s store.Session, credential string) bool {
		t.Helper()
		code, out := send("GET", "/live/"+s.ID+"/actions?"+credential, "")
		var v struct {
			CanApprove, ApproveNeedsKey bool
		}
		if err := json.Unmarshal([]byte(out), &v); code != 200 || err != nil || !v.CanApprove {
			t.Fatalf("actions: %d %s", code, out)
		}
		return v.ApproveNeedsKey
	}
	approve := func(s store.Session, credential, apiKey string, want int) {
		t.Helper()
		id := f.hold(t, s, "https://shop.test/send", checkout("1.00", "USD"))
		code, out := send("POST", "/live/"+s.ID+"/actions/"+id+"/approve?"+credential, apiKey)
		if code != want || (f.agent.count(id) > 0) != (want == 200) {
			t.Fatalf("approve: %d %s, decisions sent %d, want %d", code, out, f.agent.count(id), want)
		}
	}

	s := f.session(t, f.p, f.url)
	agent, person := link(s, true), link(s, false)
	if !needsKey(s, agent) || needsKey(s, person) {
		t.Fatal("only the agent's link should need a key")
	}
	approve(s, agent, "", 403)
	approve(s, agent, "wrong", 403)
	approve(s, agent, theirs, 403)
	approve(s, strings.Replace(agent, "agent_", "", 1), "", 401)
	approve(s, agent, mine, 200)
	approve(s, person, "", 200)
	id := f.hold(t, s, "https://shop.test/send", checkout("1.00", "USD"))
	if code, out := send("POST", "/live/"+s.ID+"/actions/"+id+"/reject?"+agent, ""); code != 200 {
		t.Fatalf("rejecting needs no key: %d %s", code, out)
	}

	// The signing key is the agent's where session_create hands it out.
	signing := "signingKey=" + url.QueryEscape(f.a.signer.SigningKey(s.ID))
	approve(s, signing, "", 200)
	if err := f.db.SetMCPEvaluate(ctx, f.p.ID, true); err != nil {
		t.Fatal(err)
	}
	approve(s, signing, "", 403)
	approve(s, signing, mine, 200)

	// An agent that may approve needs no key on its links.
	allowed, _, err := f.db.Admit(ctx, store.CreateParams{ProjectID: f.p.ID, Region: "us-west-2",
		Observe: store.ObserveOptions{SafeActions: &contract.SafeActions{Mode: "hold", MCPApprove: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err = f.db.Ready(ctx, allowed.ID, f.url); err != nil {
		t.Fatal(err)
	}
	free := link(allowed, true)
	if needsKey(allowed, free) {
		t.Fatal("a key is asked for although the agent may approve")
	}
	approve(allowed, free, "", 200)
}
