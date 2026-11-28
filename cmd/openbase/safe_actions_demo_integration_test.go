// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// TestSafeActionsDemo is examples/safe-actions/demo.sh: the same agent
// mistake without and with safe-action mode, against real Chromium and the
// fixture shop and mail app, decided with the CLI. It writes the transcript
// to OPENBASE_SAFE_DEMO_OUT when that is set.
func TestSafeActionsDemo(t *testing.T) {
	f, shop, mail := safeStack(t)
	ctx := t.Context()
	var tr strings.Builder
	say := func(format string, args ...any) { fmt.Fprintf(&tr, format+"\n", args...) }
	t.Setenv("OPENBASE_URL", f.base)
	t.Setenv("OPENBASE_API_KEY", f.key)
	cliRun := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		err := run(ctx, args, &out)
		say("$ openbase %s", strings.Join(args, " "))
		s := strings.TrimRight(out.String(), "\n")
		if err != nil {
			s = strings.TrimSpace(s + "\n" + err.Error())
		}
		if s != "" {
			say("%s", s)
		}
		return out.String()
	}
	short := func(id string) string { return id[:8] }

	say("# Task given to the agent: \"check the status of my kettle order\"")
	say("# The agent works inside the user's logged-in shop account and misreads the cart page.")
	say("")
	say("## Without safe-action mode")
	plain := f.create(t, f.key, `{"keepAlive":true}`)
	c := dial(t, plain.ConnectURL)
	seq := 0
	p := safeOpen(t, c, &seq, shop.base+"/login?as=alice&next=/cart")
	p.title("Cart")
	say("agent: opens %s/cart, signed in as alice", shop.base)
	say("agent: clicks \"Place order\"")
	p.click("#buy")
	p.title("Order placed")
	say("page:  Order #%d placed", len(shop.state(t).Orders))
	say("shop:  %d order(s) on file. The user now owns a kettle they did not ask for.", len(shop.state(t).Orders))
	_ = c.CloseNow()
	f.release(t, f.key, plain.ID)
	before := len(shop.state(t).Orders)

	say("")
	say("## With safe-action mode")
	say("$ curl -X POST $OPENBASE_URL/v1/sessions -d '{\"browserSettings\":{\"safeActions\":{\"mode\":\"hold\"}}}'")
	b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"safeActions":{"mode":"hold"}}}`)
	defer f.release(t, f.key, b.ID)
	say("session %s… (safe actions: hold)", short(b.ID))
	c = dial(t, b.ConnectURL)
	defer func() { _ = c.CloseNow() }()
	p = safeOpen(t, c, &seq, shop.base+"/login?as=alice&next=/cart")
	p.title("Cart")
	say("agent: opens %s/cart, signed in as alice", shop.base)
	say("agent: clicks \"Place order\"")
	p.click("#buy")
	a := f.heldFor(t, f.key, b.ID, "/checkout")
	say("page:  still on the cart, waiting; the shop has received nothing (%d new orders)", len(shop.state(t).Orders)-before)
	cliRun("actions", "list", b.ID)
	cliRun("actions", "show", b.ID, a.ID)
	cliRun("actions", "reject", b.ID, a.ID, "--reason", "I asked for the order status, not a purchase")
	p.wait(failedPage, "failed")
	say("page:  net::ERR_BLOCKED_BY_CLIENT; the agent sees the order did not go through")
	say("shop:  %d new orders", len(shop.state(t).Orders)-before)
	if len(shop.state(t).Orders) != before {
		t.Fatal("the rejected order reached the shop")
	}

	say("")
	say("# Next task: \"reply to my boss with the Q3 numbers\" (this one is wanted)")
	m := safeOpen(t, c, &seq, mail.base+"/login?as=alice&next=/inbox")
	m.title("Inbox")
	say("agent: opens %s/inbox, fills in the reply, clicks \"Send\"", mail.base)
	m.click("#send")
	a = f.heldFor(t, f.key, b.ID, "/send")
	cliRun("actions", "list", b.ID)
	cliRun("actions", "approve", b.ID, a.ID)
	m.title("Sent")
	say("page:  Message sent")
	mails := mail.state(t).Mails
	say("mail:  %d message(s) sent, to %s", len(mails), mails[len(mails)-1].To)
	cliRun("actions", "list", b.ID, "--all")
	var got contract.Action
	f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/actions/"+a.ID, f.key, "").expect(t, 200, &got)
	if got.Status != contract.ActionApproved || len(mails) != 1 {
		t.Fatalf("send %+v, mails %+v", got, mails)
	}

	out := strings.ReplaceAll(tr.String(), b.ID, short(b.ID)+"…")
	for _, s := range []safeSite{shop, mail} {
		host := strings.TrimPrefix(s.base, "http://")
		name := "shop.test"
		if s == mail {
			name = "mail.test"
		}
		out = strings.ReplaceAll(out, host, name)
	}
	t.Log("\n" + out)
	if path := os.Getenv("OPENBASE_SAFE_DEMO_OUT"); path != "" {
		if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
