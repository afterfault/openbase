// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/store"
)

func TestStuckLimit(t *testing.T) {
	for _, c := range []struct {
		tool string
		args string
		want time.Duration
	}{
		{"snapshot", `{}`, time.Minute},
		{"screenshot", ``, time.Minute},
		{"click", `{"ref":"e1","timeoutMs":5000}`, 65 * time.Second},
		{"navigate", `{"url":"https://a.example/"}`, 90 * time.Second},
		{"navigate", `{"url":"https://a.example/","timeoutMs":999999}`, 210 * time.Second},
		{"wait_for", `{"timeMs":5000,"timeoutMs":20000}`, 85 * time.Second},
		{"wait_for", `{"timeMs":-5}`, time.Minute},
		{"evaluate", `{"expression":"1"}`, 2 * time.Minute},
		{"check_page", `{}`, 4 * time.Minute},
		{"session_create", `{}`, 0},
		{"wait_for_human", `{}`, 0},
	} {
		if got := stuckLimit(c.tool, json.RawMessage(c.args)); got != c.want {
			t.Errorf("stuckLimit(%s, %s) = %v, want %v", c.tool, c.args, got, c.want)
		}
	}
}

// In ab50r3 four page tools in a row hung on a bot-check page until the
// client gave up after 180 s each, and the run hit its time limit. A page
// tool now ends at its deadline and says what to do.
func TestStuckPageEndsTheCall(t *testing.T) {
	old := stuckAfter["snapshot"]
	stuckAfter["snapshot"] = 50 * time.Millisecond
	t.Cleanup(func() { stuckAfter["snapshot"] = old })

	k := &call{tool: "snapshot"}
	run, done := k.watch(t.Context(), nil)
	defer done()
	// Starting the session is not counted: no deadline before arm.
	time.Sleep(150 * time.Millisecond)
	if run.Err() != nil {
		t.Fatalf("the deadline ran before the call had its browser: %v", run.Err())
	}
	k.armWatch()
	select {
	case <-run.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a call on a page that never answers did not end")
	}
	err := k.stuck(run, run.Err())
	var ps *pageStuck
	if !errors.As(err, &ps) {
		t.Fatalf("error %v is not the page deadline", err)
	}
	msg := describe(err)
	for _, want := range []string{"snapshot got no answer from the page", "session_create", "session_release"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
}

// What the error tells the agent depends on how the page was left: only a
// page nothing could help is worth a new session.
func TestStuckSaysWhatToDo(t *testing.T) {
	for page, want := range map[browser.PageState]string{
		browser.PageAnswers: "call it again",
		browser.PageBusy:    "wait a little, then call extract again",
		browser.PageKept:    "It was left running",
		browser.PageFreed:   "may be incomplete",
		browser.PageHung:    "tabs action=open",
	} {
		msg := (&pageStuck{tool: "extract", after: time.Minute, page: page}).Error()
		if !strings.Contains(msg, want) {
			t.Errorf("%s: %q lacks %q", pageStates[page], msg, want)
		}
		if page != browser.PageHung && strings.Contains(msg, "session_create") {
			t.Errorf("%s: %q gives up a session that still works", pageStates[page], msg)
		}
	}
}

// Stopping a page's script is driving, even for a call that only read the
// page: not while a person has control.
func TestAPersonsPageIsNotStopped(t *testing.T) {
	l, err := newLocal(LocalOptions{Dir: t.TempDir(), Mode: ModeLocal})
	if err != nil {
		t.Fatal(err)
	}
	k := &call{s: l.s, tool: "extract"}
	if !k.mayStop(t.Context()) {
		t.Fatal("an agent that has control may not free its page")
	}
	l.setControl(store.HolderHuman, "a person")
	if k.mayStop(t.Context()) {
		t.Fatal("a reading call may stop the page a person is using")
	}
	l.setControl(store.HolderAgent, "")
	if (&call{s: l.s, tool: "check_page"}).mayStop(t.Context()) {
		t.Fatal("check_page may stop the agent's own tab for a page in a throwaway one")
	}
	// Without a way to tell who has control, no.
	if (&call{s: &Server{}, tool: "extract"}).mayStop(t.Context()) {
		t.Fatal("a page may be stopped though control is unknown")
	}
}

// Every tool that acts on a page has a deadline: one without it (evaluate,
// before v0.3.8) can hold its tab for good.
func TestEveryLocalPageToolHasADeadline(t *testing.T) {
	exempt := map[string]bool{
		// They act on no page, or wait for a person.
		"session_create": true, "session_release": true, "permissions_grant": true,
		"console_logs": true, "network_requests": true, "list_pending_actions": true, "approve_action": true, "reject_action": true, "decide_action": true,
		"site_tools": true, "site_tool_call": true,
	}
	for tool := range localTools {
		if !exempt[tool] && stuckAfter[tool] == 0 {
			t.Errorf("%s has no page deadline", tool)
		}
	}
}

func TestStuckKeepsOtherErrors(t *testing.T) {
	k := &call{tool: "click"}
	run, done := k.watch(t.Context(), json.RawMessage(`{}`))
	k.armWatch()
	other := errors.New("element e5 is not visible")
	if got := k.stuck(run, other); !errors.Is(got, other) {
		t.Fatalf("stuck(%v) = %v", other, got)
	}
	done()
	if got := k.stuck(run, other); !errors.Is(got, other) {
		t.Fatalf("after done, stuck(%v) = %v", other, got)
	}
	if got := k.stuck(run, nil); got != nil {
		t.Fatalf("stuck(nil) = %v", got)
	}
	// A tool with no deadline keeps its context.
	k = &call{tool: "session_create"}
	ctx := t.Context()
	run, done = k.watch(ctx, nil)
	defer done()
	if run != ctx || k.arm != nil {
		t.Fatal("session_create got a page deadline")
	}
}

// In ab50r3, wait_for timeMs=5000 answered "condition met after 0s": the
// fixed wait came before the clock, so the agent could not tell it waited.
func TestWaitedNote(t *testing.T) {
	for _, c := range []struct {
		in    waitIn
		delay time.Duration
		note  string
		want  string
	}{
		{waitIn{TimeMs: 5000}, 5 * time.Second, "condition met after 0s", "waited 5s"},
		{waitIn{TimeMs: 2500, Text: "Results"}, 2500 * time.Millisecond, "condition met after 1.2s", "waited 2.5s, then condition met after 1.2s"},
		{waitIn{Text: "Results"}, 0, "condition met after 1.2s", "condition met after 1.2s"},
	} {
		if got := waitedNote(c.in, c.delay, c.note); got != c.want {
			t.Errorf("waitedNote(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Agents in ab50r3 passed observe=none on four actions in five, then took a
// snapshot right after 67 times: the description says what none costs.
func TestObserveDescriptionWarnsAboutNone(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[navigateIn](), reflect.TypeFor[clickIn](), reflect.TypeFor[dragIn](), reflect.TypeFor[targetIn](),
		reflect.TypeFor[typeIn](), reflect.TypeFor[fillIn](), reflect.TypeFor[selectIn](), reflect.TypeFor[pressIn](), reflect.TypeFor[scrollIn](),
	} {
		s, err := jsonschema.ForType(typ, &jsonschema.ForOptions{})
		if err != nil {
			t.Fatal(err)
		}
		p := s.Properties["observe"]
		if p == nil {
			t.Fatalf("%s has no observe", typ.Name())
		}
		if !strings.Contains(p.Description, "diff (default") || !strings.Contains(p.Description, "only when the next step does not depend on") {
			t.Errorf("%s observe description %q does not say when to use none", typ.Name(), p.Description)
		}
	}
}
