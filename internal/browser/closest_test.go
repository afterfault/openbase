// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestSelectorWords(t *testing.T) {
	for _, c := range []struct {
		sel   string
		want  []string
		roles []string
	}{
		{`button:has-text("Sign in")`, []string{"sign", "in"}, []string{"button"}},
		{`#checkoutBtn`, []string{"checkout"}, []string{"button"}},
		{`role=link[name="Pricing"]`, []string{"pricing"}, []string{"link"}},
		{`input[name='email-address']`, []string{"email", "address"}, nil},
		{`div.product-card > span:nth-child(2)`, []string{"product", "card"}, nil},
		{`div > span:nth-child(3)`, nil, nil},
		{`text=Add to cart`, []string{"add", "cart"}, nil},
	} {
		got, roles := selectorWords(c.sel)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: words %q, want %q", c.sel, got, c.want)
		}
		for _, r := range c.roles {
			if !roles[r] {
				t.Errorf("%s: role %s missing from %v", c.sel, r, roles)
			}
		}
	}
}

func raw(s string) json.RawMessage { b, _ := json.Marshal(s); return b }

func tree(nodes ...[2]string) *axTree {
	t := &axTree{nodes: map[string]*axNode{}}
	for i, n := range nodes {
		role, name := n[0], n[1]
		node := &axNode{Role: &axValue{Value: raw(role)}, Name: &axValue{Value: raw(name)}, Backend: int64(i + 1)}
		t.order = append(t.order, node)
	}
	return t
}

func TestClosestNodes(t *testing.T) {
	page := tree(
		[2]string{"RootWebArea", "Shop"},
		[2]string{"link", "Sign up"},
		[2]string{"button", "Sign in"},
		[2]string{"link", "Sign in with Google"},
		[2]string{"heading", "Your cart"},
		[2]string{"button", "Proceed to checkout"},
		[2]string{"generic", "Sign in"},
		[2]string{"textbox", "Email address"},
	)
	names := func(ms []closeMatch) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.String())
		}
		return out
	}
	for _, c := range []struct {
		sel  string
		want []string
	}{
		// The exact name first, then the longer one; never the generic node.
		{`button:has-text("Sign In")`, []string{`button "Sign in" [ref=e3]`, `link "Sign in with Google" [ref=e4]`}},
		{`#signin`, []string{`button "Sign in" [ref=e3]`, `link "Sign in with Google" [ref=e4]`}},
		{`.checkout-btn`, []string{`button "Proceed to checkout" [ref=e6]`}},
		{`input[name=email]`, []string{`textbox "Email address" [ref=e8]`}},
		{`#newsletter-subscribe`, nil},
		{`div > span:nth-child(3)`, nil},
	} {
		if got := names(closestNodes(page, c.sel, maxClosest)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got  %q\n want %q", c.sel, got, c.want)
		}
	}
}

func TestNoMatchErrorListsClosest(t *testing.T) {
	e := &NoMatchError{Selector: "#signin", Closest: []string{`button "Sign in" [ref=e3]`}, Candidates: []string{"main"}}
	want := `no element matches selector "#signin"; closest on this page: button "Sign in" [ref=e3] (use one of these refs, or take a snapshot)`
	if got := e.Error(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if !strings.Contains((&NoMatchError{Selector: "x", Candidates: []string{"main"}}).Error(), "selectors that match on this page: main") {
		t.Fatal("landmarks are no longer listed when nothing is close")
	}
}
