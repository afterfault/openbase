// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
)

// TestReceipts is the receipt end to end (docs/receipts.md): a purchase
// held on the fixture shop is approved, the control plane issues a signed
// receipt with the order ID the shop answered, the verifier accepts it
// against the project's key directory, and a changed copy fails.
func TestReceipts(t *testing.T) {
	f, shop, _ := safeStack(t)
	ctx := t.Context()
	t.Setenv("OPENBASE_URL", f.base)
	t.Setenv("OPENBASE_API_KEY", f.key)
	t.Setenv("OPENBASE_HOME", t.TempDir())
	key := f.key

	b := f.create(t, key, obj(t, map[string]any{"keepAlive": true, "browserSettings": map[string]any{"safeActions": map[string]any{"mode": "hold"}}}))
	defer f.release(t, key, b.ID)
	safeAgentLog(t, f, b.ID)
	c := dial(t, b.ConnectURL)
	defer func() { _ = c.CloseNow() }()
	seq := 0
	p := safeOpen(t, c, &seq, shop.base+"/login?as=alice&next=/cart")
	p.title("Cart")

	receipts := func() []receipt.Envelope {
		var v struct{ Receipts []receipt.Envelope }
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/receipts", key, "").expect(t, 200, &v)
		return v.Receipts
	}

	t.Run("no key, no receipt, approval unchanged", func(t *testing.T) {
		p.click("#buy")
		a := f.heldFor(t, key, b.ID, "/checkout")
		if !strings.HasPrefix(a.RequestDigest, "sha256:") {
			t.Fatalf("record has no request digest: %+v", a)
		}
		f.json(ctx, "PUT", "/v1/x/sessions/"+b.ID+"/actions/"+a.ID+"/choice", key, `{"store":"https://shop.example"}`).expect(t, 409, nil)
		f.approveShown(t, key, b.ID, a.ID)
		p.title("Order placed")
		if list := receipts(); len(list) != 0 {
			t.Fatalf("receipts without a key: %+v", list)
		}
	})

	f.json(ctx, "PUT", "/v1/x/botauth/settings", key, `{"signatureAgent":"https://agent.example/","scope":["receipts.test"]}`).expect(t, 200, nil)
	f.json(ctx, "POST", "/v1/x/botauth/keys", key, `{}`).expect(t, 201, nil)
	dir := filepath.Join(t.TempDir(), "directory.json")
	r := f.json(ctx, "GET", "/v1/x/botauth/directories/"+f.project, "", "")
	r.expect(t, 200, nil)
	if err := os.WriteFile(dir, r.data, 0o600); err != nil {
		t.Fatal(err)
	}

	var issued receipt.Envelope
	t.Run("approved purchase gets a receipt", func(t *testing.T) {
		p.run("location.href = '/cart'")
		p.title("Cart")
		p.click("#buy")
		a := f.heldFor(t, key, b.ID, "/checkout")
		path := "/v1/x/sessions/" + b.ID + "/actions/" + a.ID + "/choice"
		f.json(ctx, "PUT", path, key, `{"store":"x\u0007"}`).expect(t, 400, nil)
		f.json(ctx, "PUT", path, f.otherKey, `{"store":"https://shop.example"}`).expect(t, 404, nil)
		var sealed receipt.SealedChoice
		f.json(ctx, "PUT", path, key, obj(t, map[string]any{"product": "Electric kettle", "store": shop.base, "url": shop.base + "/cart"})).expect(t, 201, &sealed)
		f.json(ctx, "PUT", path, key, `{"store":"https://elsewhere.example"}`).expect(t, 409, nil)
		// An approval of anything but the record as shown is refused.
		f.decideAction(t, key, b.ID, a.ID, "approve", `{"shownDigest":"sha256:0000"}`, 409)
		f.approveShown(t, key, b.ID, a.ID)
		p.title("Order placed")
		safeEventually(t, "the receipt", func() bool { return len(receipts()) == 1 })
		issued = receipts()[0]
		rc := issued.Receipt
		orders := shop.state(t).Orders
		want := ""
		if len(orders) > 0 {
			want = strconv.Itoa(orders[len(orders)-1].ID)
		}
		if rc.ActionID != a.ID || rc.Session != b.ID || rc.Confirmation.By != "api" || rc.Action.Method != "POST" ||
			rc.Action.Origin != shop.base || rc.Action.RequestDigest != a.RequestDigest || rc.Result.Status != 200 ||
			rc.Result.OrderID != want || rc.Result.OrderIDSource != receipt.OrderFromText || rc.Proof.Before == "" ||
			rc.Choice.Record.Source != receipt.SourceAgent || rc.Choice.Record.Product != "Electric kettle" ||
			rc.Choice.Signature != sealed.Signature || rc.Agent.SignatureAgent != "https://agent.example/.well-known/http-message-signatures-directory" {
			t.Fatalf("receipt %+v (order %q)", rc, want)
		}
		var one receipt.Envelope
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/receipts/"+rc.ID, key, "").expect(t, 200, &one)
		if one.Signature != issued.Signature {
			t.Fatalf("GET one = %+v", one)
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/receipts/"+rc.ID, f.otherKey, "").expect(t, 404, nil)
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/receipts", f.otherKey, "").expect(t, 404, nil)
	})
	if issued.Receipt.ID == "" {
		t.FailNow()
	}

	t.Run("the verifier accepts it and refuses a changed copy", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "receipt.json")
		cliOut(t, "receipts", "show", b.ID, issued.Receipt.ID, "--out", file)
		if out := cliOut(t, "receipts", "verify", file, "--key", dir); !strings.Contains(out, "Valid receipt "+issued.Receipt.ID) {
			t.Fatalf("verify: %s", out)
		}
		// Online, against the directory the control plane serves.
		if out := cliOut(t, "receipts", "verify", file, "--directory", f.base+"/v1/x/botauth/directories/"+f.project, "--allow-http"); !strings.Contains(out, "Valid receipt") {
			t.Fatalf("verify --directory: %s", out)
		}
		if out := cliOut(t, "receipts", "list", b.ID); !strings.Contains(out, issued.Receipt.ID) {
			t.Fatalf("list: %s", out)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for name, change := range map[string][2]string{
			"order":    {`"orderId": "`, `"orderId": "9`},
			"approver": {`"by": "api"`, `"by": "live-view"`},
			"store":    {`"store": "`, `"store": "x`},
		} {
			bad := bytes.Replace(data, []byte(change[0]), []byte(change[1]), 1)
			if bytes.Equal(bad, data) {
				t.Fatalf("%s: nothing changed", name)
			}
			changed := filepath.Join(t.TempDir(), name+".json")
			if err := os.WriteFile(changed, bad, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(ctx, []string{"receipts", "verify", changed, "--key", dir}, newOut()); err == nil {
				t.Errorf("verify accepted a receipt with its %s changed", name)
			}
		}
	})

	t.Run("a choice from the page, and no receipt for a rejection", func(t *testing.T) {
		p.run("location.href = '/cart'")
		p.title("Cart")
		p.click("#buy")
		a := f.heldFor(t, key, b.ID, "/checkout")
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		p.close()
		p = safeOpen(t, c, &seq, shop.base+"/cart")
		p.title("Cart")
		p.click("#buy")
		a = f.heldFor(t, key, b.ID, "/checkout")
		f.approveShown(t, key, b.ID, a.ID)
		p.title("Order placed")
		safeEventually(t, "the second receipt", func() bool { return len(receipts()) == 2 })
		rc := receipts()[1].Receipt
		if rc.ActionID != a.ID || rc.Choice.Record.Source != receipt.SourcePage || rc.Choice.Record.Product != "kettle" || rc.Choice.Record.Store != shop.base {
			t.Fatalf("page choice %+v", rc.Choice.Record)
		}
		raw, _ := json.Marshal(receipts()[1])
		file := filepath.Join(t.TempDir(), "page.json")
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		cliOut(t, "receipts", "verify", file, "--key", dir)
		if err := run(ctx, []string{"receipts", "verify", file}, newOut()); err == nil {
			t.Error("verify with no key to trust passed")
		}
	})

	t.Run("an owner deletes a receipt", func(t *testing.T) {
		gone := receipts()[0].Receipt.ID
		if out := cliOut(t, "receipts", "delete", b.ID, gone); !strings.Contains(out, "Deleted receipt "+gone) {
			t.Fatalf("delete: %s", out)
		}
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/receipts/"+gone, key, "").expect(t, 404, nil)
		f.json(ctx, "DELETE", "/v1/x/sessions/"+b.ID+"/receipts/"+gone, key, "").expect(t, 404, nil)
		if list := receipts(); len(list) != 1 || list[0].Receipt.ID == gone {
			t.Fatalf("after delete: %+v", list)
		}
	})
}

// approveShown approves an action as a client that shows it would: it
// reads the record once its page details are in and approves with the
// record's shown digest.
func (f *stack) approveShown(t *testing.T, key, id, actionID string) contract.Action {
	t.Helper()
	var a contract.Action
	safeEventually(t, "the action's page details", func() bool {
		f.json(t.Context(), "GET", "/v1/x/sessions/"+id+"/actions/"+actionID, key, "").expect(t, 200, &a)
		return a.PageURL != "" && a.ShownDigest != ""
	})
	return f.decideAction(t, key, id, actionID, "approve", `{"shownDigest":"`+a.ShownDigest+`"}`, 200)
}
