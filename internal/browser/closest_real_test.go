// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

const closestHTML = `<!doctype html><title>Shop</title>
<nav><a href="#up">Sign up</a></nav>
<main><h1>Your cart</h1>
<button id="go" onclick="document.title='signed in'">Sign in</button>
<label>Email address <input name="mail"></label></main>`

// TestRealMissSuggestsClosest: a selector that matches nothing returns the
// elements closest to what it asked for, with refs the next call can use.
func TestRealMissSuggestsClosest(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/shop": closestHTML})
	open(t, b, base+"/shop")
	err := b.Click(t.Context(), "", Target{Selector: `button:has-text("Log in"), #signin`, Wait: 100 * time.Millisecond}, ClickOptions{})
	var nm *NoMatchError
	if !errors.As(err, &nm) {
		t.Fatalf("got %v", err)
	}
	m := regexp.MustCompile(`closest on this page: button "Sign in" \[ref=(e[0-9]+)\]`).FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("the miss did not offer the Sign in button: %v", err)
	}
	if strings.Contains(err.Error(), "Sign up") {
		t.Fatalf("the miss offered Sign up for a sign-in selector: %v", err)
	}
	if err := b.Click(t.Context(), "", Target{Ref: m[1]}, ClickOptions{}); err != nil {
		t.Fatalf("the suggested ref did not work: %v", err)
	}
	// A selector with no words to go on still lists the landmarks.
	err = b.Click(t.Context(), "", Target{Selector: "div > span:nth-child(9)", Wait: 100 * time.Millisecond}, ClickOptions{})
	if err == nil || !strings.Contains(err.Error(), "selectors that match on this page: main") {
		t.Fatalf("got %v", err)
	}
}
