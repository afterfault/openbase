// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package onscreen

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func heldPost() contract.Action {
	exp := time.Now().Add(time.Minute)
	return contract.Action{ID: "act_1", Method: "POST", URL: "https://shop.test/buy?<script>x</script>", Host: "shop.test", PageURL: "https://shop.test/",
		ResourceType: "Document", Summary: "submits a form", ExpiresAt: &exp, OnTimeout: "reject",
		Body: &contract.ActionBody{Kind: "form", Bytes: 9, Fields: []contract.ActionField{{Name: "item", Value: "<img src=x onerror=alert(1)>"}}}}
}

// The page shows the daemon's record, every value escaped: the agent's
// pages wrote much of it.
func TestConfirmPageEscapes(t *testing.T) {
	page := confirmPage(ConfirmRequest{Action: heldPost(), Asked: "openbase b approve <b>"}, "__openbaseConfirm_x")
	for _, bad := range []string{"<script>x", "<img src=x", "<b>"} {
		if strings.Contains(page, bad) {
			t.Fatalf("unescaped %q in the page", bad)
		}
	}
	for _, want := range []string{"POST https://shop.test/buy?&lt;script&gt;", "item", "&lt;img src=x onerror=alert(1)&gt;", "submits a form", "refused automatically"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page does not show %q", want)
		}
	}
}

// A test may only reject: approve clicks need TestAllowClick, which only
// in-process tests set, and a script's click (not isTrusted) does nothing.
func TestConfirmOnScreen(t *testing.T) {
	w, ctx := openConsent(t)
	a, err := w.Confirm(ctx, ConfirmRequest{Action: heldPost(), Asked: "test", Timeout: 20 * time.Second, TestClick: "reject"})
	if err != nil || a.Decision != "reject" {
		page, _ := w.b.Evaluate(ctx, w.tab, `JSON.stringify({text: document.body.innerText.slice(0, 80), y: document.getElementById("reject") && document.getElementById("reject").getBoundingClientRect().top, h: innerHeight, focus: document.hasFocus(), bindings: Object.keys(window).filter(k => k.startsWith("__openbase"))})`)
		t.Fatalf("reject: %+v %v; page %s", a, err, page)
	}
	if _, err := w.Confirm(ctx, ConfirmRequest{Action: heldPost(), Asked: "test", Timeout: time.Minute, TestClick: "approve"}); err == nil || !strings.Contains(err.Error(), "can only be rejected") {
		t.Fatalf("test click approve without TestAllowClick: %v", err)
	}
	if _, err := w.Confirm(ctx, ConfirmRequest{Action: heldPost(), Asked: "test", Timeout: time.Minute, TestClick: "allow"}); err == nil {
		t.Fatal("test click allow accepted")
	}
	// A script clicking Send it decides nothing; the page ends when the
	// request is decided elsewhere.
	done := make(chan struct{})
	go func() {
		time.Sleep(2 * ArmDelay)
		_, _ = w.b.Evaluate(ctx, w.tab, `document.getElementById("approve").click(), 1`)
		time.Sleep(time.Second)
		close(done)
	}()
	a, err = w.Confirm(ctx, ConfirmRequest{Action: heldPost(), Asked: "test", Timeout: time.Minute, Done: done})
	if err != nil || a.Decision != "" || a.How != "decided" {
		t.Fatalf("a script's click on Send it: %+v %v", a, err)
	}
	if a, err = w.Confirm(ctx, ConfirmRequest{Action: heldPost(), Asked: "test", Timeout: 300 * time.Millisecond}); err != nil || a.Decision != "" || a.How != "timeout" {
		t.Fatalf("timeout: %+v %v", a, err)
	}
	// Every confirmation opens a window of its own (localsafe), as here.
	w2, ctx2 := openConsent(t)
	TestAllowClick = true
	defer func() { TestAllowClick = false }()
	if a, err = w2.Confirm(ctx2, ConfirmRequest{Action: heldPost(), Asked: "test", Timeout: time.Minute, TestClick: "approve"}); err != nil || a.Decision != "approve" {
		t.Fatalf("approve with TestAllowClick: %+v %v", a, err)
	}
}
