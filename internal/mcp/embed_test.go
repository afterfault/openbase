// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/store"
)

func TestDrives(t *testing.T) {
	for tool, want := range map[string]bool{"navigate": true, "click": true, "fill": true, "evaluate": true, "record_flow": true,
		"snapshot": false, "screenshot": false, "extract": false, "console_logs": false, "wait_for_human": false, "control_state": false, "session_info": false} {
		if drives(tool, nil) != want {
			t.Errorf("%s drives: %v", tool, !want)
		}
	}
	for args, want := range map[string]bool{`{}`: false, `{"action":"list"}`: false, `{"action":"open","url":"x"}`: true, `{"action":"close","tab":"t2"}`: true, `{"action":"switch"}`: true} {
		if drives("tabs", json.RawMessage(args)) != want {
			t.Errorf("tabs %s drives: %v", args, !want)
		}
	}
}

func TestHumanInControlNeverWaits(t *testing.T) {
	since := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	var err error = &humanInControl{session: "s1", ctl: store.Control{Holder: store.HolderHuman, By: "Ana", Since: &since}}
	err = fmt.Errorf("wrapped: %w", err)
	var hic *humanInControl
	if !errors.As(err, &hic) {
		t.Fatal("not a humanInControl")
	}
	msg := describe(err)
	for _, want := range []string{"human_in_control", "Ana", "wait_for_human", "retry", "snapshot"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q: %s", want, msg)
		}
	}
	st := hic.structured()
	if st["error"] != "human_in_control" || st["sessionId"] != "s1" || st["holder"] != store.HolderHuman {
		t.Fatalf("structured %v", st)
	}
	if !strings.Contains(controlLine(hic.ctl), "control: human (Ana") || controlLine(store.Control{Holder: store.HolderAgent}) != "control: agent" {
		t.Fatal("control line")
	}
}

func TestStepArgsHideFreeText(t *testing.T) {
	args := json.RawMessage(`{"selector":"#q","text":"hunter2 typed","expression":"document.cookie","url":"https://a.test/?q=1"}`)
	started := summary(args, nil, true)
	raw, _ := json.Marshal(started)
	if strings.Contains(string(raw), "hunter2") || strings.Contains(string(raw), "document.cookie") {
		t.Fatalf("step.started shows free text: %s", raw)
	}
	if started["selector"] != "#q" || started["url"] != "https://a.test/?q=1" {
		t.Fatalf("step.started lost the target: %s", raw)
	}
	finished := summary(json.RawMessage(`{"selector":"#pw","text":"S3cret-value"}`), []string{"S3cret-value"}, false)
	raw, _ = json.Marshal(finished)
	if strings.Contains(string(raw), "S3cret-value") {
		t.Fatalf("step.finished shows a secret: %s", raw)
	}
	if len(summary(json.RawMessage(`not json`), nil, true)) != 0 {
		t.Fatal("bad arguments")
	}
}

func TestMetaNamesTheSession(t *testing.T) {
	s := &Server{}
	if s.meta(t.Context(), &call{c: &conn{}}) != nil {
		t.Fatal("meta without a session")
	}
	m := s.meta(t.Context(), &call{c: &conn{}, session: "s1"})
	ob, _ := m["openbase"].(map[string]any)
	if ob["sessionId"] != "s1" || ob["connectRequest"] != nil {
		t.Fatalf("meta %v", m)
	}
	k := &call{c: &conn{}, session: "s1", verdict: judged{has: true, verdict: browser.VerdictLoginWall, doc: browser.Document{URL: "https://site.test/login", Status: 200}}}
	ob, _ = s.meta(t.Context(), k)["openbase"].(map[string]any)
	req, _ := ob["connectRequest"].(map[string]any)
	if req["url"] != "https://site.test/login" || !strings.Contains(req["reason"].(string), "account_connect") {
		t.Fatalf("connect request %v", ob)
	}
}
