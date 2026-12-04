// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/safefile"
	"github.com/afterfault/openbase/internal/term"
)

const receiptsUsage = `usage: openbase receipts list SESSION_ID [--json]
       openbase receipts show SESSION_ID RECEIPT_ID [--out FILE]
       openbase receipts delete SESSION_ID RECEIPT_ID
       openbase receipts verify FILE (--key KEY_FILE | --directory URL | --expect-agent URL) [--mandate-key KEY_FILE] [--json]

A receipt is the signed record of one held request a person approved: who
approved it and when, the request, the order ID the site answered with and
the agent's sealed choice. verify checks it against a key you trust: a
public key file (a JWK or key directory), a key directory URL, or the key
directory of the Signature-Agent you expect, which the receipt must name.
The receipt's own Signature-Agent is never trusted on its own. A payment
a mandate approved (docs/mandates.md) also carries the signed mandate, the
charge and the transaction; verify checks the payment was within the
mandate's bounds, and --mandate-key checks the mandate was signed by the
key in KEY_FILE (yours: the private key file, or its public JWK). See
docs/receipts.md`

func receiptsCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 {
		return errors.New(receiptsUsage)
	}
	verb := args[0]
	f := flag.NewFlagSet("receipts "+verb, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	asJSON := f.Bool("json", false, "print JSON")
	file := f.String("out", "", "save the receipt to FILE")
	key := f.String("key", "", "verify offline with the public key in KEY_FILE (a JWK or a key directory)")
	dir := f.String("directory", "", "verify with the key directory at URL")
	expect := f.String("expect-agent", "", "verify with the key directory of Signature-Agent URL, which the receipt must name")
	allowHTTP := f.Bool("allow-http", false, "allow a key directory over plain http (tests only)")
	mandateKey := f.String("mandate-key", "", "require the mandate to be signed by the key in KEY_FILE")
	rest := args[1:]
	var first, second string
	switch verb {
	case "list", "verify":
		first, rest = rest[0], rest[1:]
	case "show", "delete":
		if len(rest) < 2 || strings.HasPrefix(rest[1], "-") {
			return errors.New(receiptsUsage)
		}
		first, second, rest = rest[0], rest[1], rest[2:]
	default:
		return errors.New(receiptsUsage)
	}
	if strings.HasPrefix(first, "-") {
		return errors.New(receiptsUsage)
	}
	if err := f.Parse(rest); err != nil || f.NArg() != 0 {
		return errors.New(receiptsUsage)
	}
	if verb == "verify" {
		if *key != "" && *dir != "" {
			return errors.New("give --key or --directory, not both")
		}
		return verifyReceipt(ctx, out, first, verifyAnchor{key: *key, dir: *dir, agent: *expect, mandate: *mandateKey}, *allowHTTP, *asJSON)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	base := "/v1/x/sessions/" + url.PathEscape(first) + "/receipts"
	if verb == "delete" {
		if err := c.Send(ctx, http.MethodDelete, base+"/"+url.PathEscape(second), "", nil, nil); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Deleted receipt %s.\n", term.Clean(second))
		return err
	}
	if verb == "list" {
		var list struct {
			Receipts []receipt.Envelope `json:"receipts"`
		}
		if err := c.Send(ctx, http.MethodGet, base, "", nil, &list); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(out, list)
		}
		return printReceipts(out, list.Receipts)
	}
	var raw json.RawMessage
	if err := c.Send(ctx, http.MethodGet, base+"/"+url.PathEscape(second), "", nil, &raw); err != nil {
		return err
	}
	var e receipt.Envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	if *file != "" {
		b, err := json.MarshalIndent(raw, "", "  ")
		if err != nil {
			return err
		}
		if err := safefile.WriteAtomic(*file, append(b, '\n'), 0o600); err != nil { // the receipt file the user names
			return err
		}
	}
	return printJSON(out, e)
}

func printReceipts(out io.Writer, list []receipt.Envelope) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(out, "No receipts yet. A receipt is issued when a person approves a held request and the site answers.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tACTION\tISSUED\tORDER\tREQUEST")
	for _, e := range list {
		r := e.Receipt
		order := r.Result.OrderID
		if order == "" {
			order = "-"
		}
		if t := r.Transaction; t != nil {
			order += " (" + t.Amount + " " + t.Currency + ", " + r.Confirmation.By + ")"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s %s\n", r.ID, r.ActionID, r.IssuedAt, term.Clean(order), r.Action.Method, term.Clean(r.Action.Origin))
	}
	return tw.Flush()
}

// verifyAnchor is what a receipt is checked against: a key file, a key
// directory URL, or the Signature-Agent the receipt must name (its key
// directory is fetched). At least one is required.
// mandate, when set, is the key file a mandate in the receipt must be
// signed by.
type verifyAnchor struct{ key, dir, agent, mandate string }

func verifyReceipt(ctx context.Context, out io.Writer, path string, anchor verifyAnchor, allowHTTP, asJSON bool) error {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- the receipt file the user names
	if err != nil {
		return err
	}
	invalid := func(reason string) error {
		if asJSON {
			if err := printJSON(out, map[string]any{"valid": false, "reason": reason}); err != nil {
				return err
			}
			return errReported
		}
		return errors.New("not a valid receipt: " + reason)
	}
	if anchor.key == "" && anchor.dir == "" && anchor.agent == "" {
		return invalid("no key to trust: give --key, --directory or --expect-agent (a receipt's own Signature-Agent proves nothing on its own, since anyone can sign a receipt that names their own directory)")
	}
	if anchor.key != "" && anchor.dir != "" {
		return errors.New("give --key or --directory, not both")
	}
	if anchor.agent != "" {
		e, err := receipt.Decode(data)
		if err != nil {
			return invalid(err.Error())
		}
		if got := strings.TrimSuffix(e.Receipt.Agent.SignatureAgent, "/"); got != strings.TrimSuffix(anchor.agent, "/") {
			return invalid("the receipt names Signature-Agent " + term.Clean(e.Receipt.Agent.SignatureAgent) + ", not " + term.Clean(anchor.agent))
		}
	}
	var keys receipt.KeySet
	source := anchor.key
	switch {
	case anchor.key != "":
		b, err := os.ReadFile(anchor.key) // #nosec G304 G703 -- the key file the user names
		if err != nil {
			return err
		}
		if keys, err = receipt.ParseKeys(b); err != nil {
			return err
		}
	default:
		source = anchor.dir
		if source == "" {
			source = anchor.agent
		}
		if keys, err = receipt.FetchKeys(ctx, nil, source, allowHTTP); err != nil {
			return err
		}
	}
	v, err := receipt.Verify(data, keys)
	if err != nil {
		return invalid(err.Error())
	}
	r := v.Receipt
	if anchor.mandate != "" {
		want, err := mandateKeyID(anchor.mandate)
		if err != nil {
			return err
		}
		switch {
		case r.Mandate == nil:
			return invalid("the receipt has no mandate")
		case r.Mandate.Signature.KeyID != want:
			return invalid("the mandate is signed by key " + term.Clean(r.Mandate.Signature.KeyID) + ", not " + want)
		}
	}
	if asJSON {
		return printJSON(out, map[string]any{"valid": true, "receipt": r, "keyId": v.KeyID, "keys": source})
	}
	order := "no order ID found"
	if r.Result.OrderID != "" {
		order = "order " + term.Clean(r.Result.OrderID) + " (from the " + r.Result.OrderIDSource + ")"
	}
	choice := term.Clean(r.Choice.Record.Store)
	if r.Choice.Record.Product != "" {
		choice = term.Clean(r.Choice.Record.Product) + " at " + choice
	}
	_, err = fmt.Fprintf(out, "Valid receipt %s\n  %s %s answered %d, %s\n  approved by %s at %s\n  choice      %s (sealed %s, from the %s)\n  signed by   %s, key %s\n",
		r.ID, r.Action.Method, term.Clean(r.Action.Origin), r.Result.Status, order, term.Clean(r.Confirmation.By), r.Confirmation.At,
		choice, r.Choice.Record.SealedAt, r.Choice.Record.Source, term.Clean(r.Agent.SignatureAgent), v.KeyID)
	if err != nil || r.Mandate == nil {
		return err
	}
	m, t, c := r.Mandate.Mandate, r.Transaction, r.Charge
	pinned := "not checked: give --mandate-key to require your key"
	if anchor.mandate != "" {
		pinned = "your key"
	}
	_, err = fmt.Fprintf(out, "  mandate     %s, signed by key %s (%s)\n  payment     %s %s to %s (%s, from %s), within the mandate\n  charge      payment %d of %d, spent %s of %s %s after it\n",
		m.ID, r.Mandate.Signature.KeyID, pinned, t.Amount, t.Currency, term.Clean(t.MerchantOrigin), t.Kind, t.Source,
		c.Use, m.Scope.MaxCount, c.SpentAfter, m.Scope.MaxAmount, m.Scope.Currency)
	if err == nil && t.Settlement != nil {
		_, err = fmt.Fprintf(out, "  settlement  %s on %s\n", term.Clean(t.Settlement.Transaction), term.Clean(t.Settlement.Network))
	}
	return err
}

// mandateKeyID reads the key ID of a mandate key file: the private key
// the CLI writes, or a public Ed25519 JWK.
func mandateKeyID(path string) (string, error) {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- the key file the user names
	if err != nil {
		return "", err
	}
	var k mandateKeyFile
	if json.Unmarshal(data, &k) == nil && k.D != "" {
		priv, err := readMandateKey(path)
		if err != nil {
			return "", err
		}
		return receipt.Thumbprint(priv.Public().(ed25519.PublicKey)), nil
	}
	kid, _, err := receipt.ParseJWK(data)
	if err != nil {
		return "", fmt.Errorf("mandate key %s: %w", path, err)
	}
	return kid, nil
}
