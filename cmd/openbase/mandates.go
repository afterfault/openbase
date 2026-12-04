// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/safefile"
	"github.com/afterfault/openbase/internal/term"
)

const mandatesUsage = `usage: openbase mandates keygen [--key FILE]
       openbase mandates signers add [--key FILE] [--label TEXT]
       openbase mandates signers list [--json]
       openbase mandates signers revoke KEY_ID
       openbase mandates create --origin ORIGIN... --currency CODE --max AMOUNT
                                [--per AMOUNT] [--count N] [--valid DURATION | --until TIME] [--from TIME]
                                [--actions checkout,payment_api,x402] [--description TEXT]
                                [--key FILE] [--project ID] [--out FILE] [--no-register]
       openbase mandates list [--json]
       openbase mandates show MANDATE_ID
       openbase mandates revoke MANDATE_ID

A mandate is a bounded permission to pay that you sign with your own
Ed25519 key: where (origins), how much in total and per payment, how many
times and until when. Your private key stays in KEY_FILE on this machine
(default ~/.openbase/mandate-key.json, written 0600); the control plane
only ever gets its public half (signers add) and signed mandates. A
session that names a mandate in browserSettings.safeActions.mandates has
each held payment read from structured data approved within its bounds.
See docs/mandates.md`

// mandateKeyFile is a mandate key as the CLI keeps it: an Ed25519 private
// JWK (RFC 8037), with d the 32-byte seed.
type mandateKeyFile struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	D   string `json:"d"`
}

func defaultMandateKey() (string, error) {
	home, err := config.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "mandate-key.json"), nil
}

func readMandateKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- the key file the user names
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no mandate key at %s: run openbase mandates keygen first", path)
		}
		return nil, err
	}
	var k mandateKeyFile
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, fmt.Errorf("mandate key %s: %w", path, err)
	}
	seed, err := base64.RawURLEncoding.DecodeString(k.D)
	if k.Kty != "OKP" || k.Crv != "Ed25519" || err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("mandate key %s is not an Ed25519 private JWK", path)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	if base64.RawURLEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)) != k.X {
		return nil, fmt.Errorf("mandate key %s: x is not the public half of d", path)
	}
	return priv, nil
}

func mandatesCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(mandatesUsage)
	}
	verb := args[0]
	if verb == "signers" {
		if len(args) < 2 {
			return errors.New(mandatesUsage)
		}
		verb, args = "signers "+args[1], args[1:]
	}
	f := flag.NewFlagSet("mandates "+verb, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	asJSON := f.Bool("json", false, "print JSON")
	keyFile := f.String("key", "", "the mandate key file")
	label := f.String("label", "", "a label for the signer")
	var origins stringList
	f.Var(&origins, "origin", "an origin the mandate allows (repeat; https://*.example.com for subdomains)")
	currency := f.String("currency", "", "the currency, ISO 4217 (USD) or USDC")
	maxAmount := f.String("max", "", "the most the mandate spends in total")
	per := f.String("per", "", "the most one payment may be (default: --max)")
	count := f.Int("count", 1, "the most payments")
	valid := f.Duration("valid", 0, "how long the mandate is valid from --from")
	until := f.String("until", "", "when the mandate ends (RFC 3339)")
	from := f.String("from", "", "when the mandate starts (RFC 3339; default now)")
	actions := f.String("actions", receipt.KindCheckout, "the kinds of payment it allows: checkout, payment_api, x402")
	description := f.String("description", "", "what the mandate is for")
	project := f.String("project", "", "the project (default: the API key's)")
	file := f.String("out", "", "also save the signed mandate to FILE")
	noRegister := f.Bool("no-register", false, "sign and save only; do not register the mandate")
	rest := args[1:]
	var id string
	switch verb {
	case "show", "revoke", "signers revoke":
		if len(rest) < 1 || strings.HasPrefix(rest[0], "-") {
			return errors.New(mandatesUsage)
		}
		id, rest = rest[0], rest[1:]
	case "keygen", "create", "list", "signers add", "signers list":
	default:
		return errors.New(mandatesUsage)
	}
	if err := f.Parse(rest); err != nil || f.NArg() != 0 {
		return errors.New(mandatesUsage)
	}
	if *keyFile == "" {
		p, err := defaultMandateKey()
		if err != nil {
			return err
		}
		*keyFile = p
	}
	if verb == "keygen" {
		return mandateKeygen(out, *keyFile)
	}
	if verb == "create" && *noRegister && *file == "" {
		return errors.New("--no-register needs --out FILE")
	}
	if verb == "create" && *noRegister && *project == "" {
		return errors.New("--no-register needs --project ID")
	}
	c, err := apiClient()
	if err != nil && (verb != "create" || !*noRegister) {
		return err
	}
	switch verb {
	case "signers add":
		priv, err := readMandateKey(*keyFile)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(map[string]any{"publicKey": receipt.JWK{Kty: "OKP", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))}, "label": *label})
		if err != nil {
			return err
		}
		var v struct {
			KeyID string `json:"keyId"`
		}
		if err := c.Send(ctx, http.MethodPost, "/v1/x/mandates/signers", "application/json", bytes.NewReader(raw), &v); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Registered mandate signer %s.\n", v.KeyID)
		return err
	case "signers list":
		var list struct {
			Signers []struct {
				KeyID     string     `json:"keyId"`
				Label     string     `json:"label"`
				CreatedAt time.Time  `json:"createdAt"`
				RevokedAt *time.Time `json:"revokedAt"`
			} `json:"signers"`
		}
		if err := c.Send(ctx, http.MethodGet, "/v1/x/mandates/signers", "", nil, &list); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(out, list)
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "KEY ID\tLABEL\tADDED\tSTATUS")
		for _, k := range list.Signers {
			status := "active"
			if k.RevokedAt != nil {
				status = "revoked"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.KeyID, term.Clean(k.Label), k.CreatedAt.Format(time.RFC3339), status)
		}
		return tw.Flush()
	case "signers revoke":
		if err := c.Send(ctx, http.MethodPost, "/v1/x/mandates/signers/"+url.PathEscape(id)+"/revoke", "", nil, nil); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Revoked mandate signer %s and its mandates.\n", term.Clean(id))
		return err
	case "list":
		var list struct {
			Mandates []mandateRow `json:"mandates"`
		}
		if err := c.Send(ctx, http.MethodGet, "/v1/x/mandates", "", nil, &list); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(out, list)
		}
		return printMandates(out, list.Mandates)
	case "show", "revoke":
		method, path := http.MethodGet, "/v1/x/mandates/"+url.PathEscape(id)
		if verb == "revoke" {
			method, path = http.MethodPost, path+"/revoke"
		}
		var raw json.RawMessage
		if err := c.Send(ctx, method, path, "", nil, &raw); err != nil {
			return err
		}
		if verb == "revoke" {
			_, err = fmt.Fprintf(out, "Revoked mandate %s.\n", term.Clean(id))
			return err
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		return printJSON(out, v)
	}
	// create
	priv, err := readMandateKey(*keyFile)
	if err != nil {
		return err
	}
	if *project == "" {
		var list []struct {
			ID string `json:"id"`
		}
		if err := c.Send(ctx, http.MethodGet, "/v1/projects", "", nil, &list); err != nil {
			return err
		}
		if len(list) != 1 {
			return errors.New("the API key does not name one project: give --project")
		}
		*project = list[0].ID
	}
	start := time.Now().UTC().Truncate(time.Second)
	if *from != "" {
		if start, err = time.Parse(time.RFC3339, *from); err != nil {
			return errors.New("--from must be an RFC 3339 time")
		}
	}
	var end time.Time
	switch {
	case *until != "" && *valid != 0:
		return errors.New("give --valid or --until, not both")
	case *until != "":
		if end, err = time.Parse(time.RFC3339, *until); err != nil {
			return errors.New("--until must be an RFC 3339 time")
		}
	case *valid > 0:
		end = start.Add(*valid)
	default:
		return errors.New("give --valid DURATION or --until TIME: a mandate always ends")
	}
	if *per == "" {
		*per = *maxAmount
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	now := time.Now().UTC()
	m := receipt.Mandate{ID: "mdt_" + hex.EncodeToString(b), Project: *project, IssuedAt: receipt.FormatTime(now),
		NotBefore: receipt.FormatTime(start.UTC()), NotAfter: receipt.FormatTime(end.UTC()), Description: *description,
		Scope: receipt.MandateScope{Origins: origins, Actions: strings.Split(*actions, ","), Currency: strings.ToUpper(*currency),
			MaxAmount: *maxAmount, PerTransaction: *per, MaxCount: *count}}
	e, err := receipt.SignMandate(priv, m)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if *file != "" {
		if err := safefile.WriteAtomic(*file, raw, 0o600); err != nil { // the mandate file the user names
			return err
		}
	}
	if *noRegister {
		_, err = fmt.Fprintf(out, "Signed mandate %s, saved to %s.\n", m.ID, *file)
		return err
	}
	var row mandateRow
	if err := c.Send(ctx, http.MethodPost, "/v1/x/mandates", "application/json", bytes.NewReader(raw), &row); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(out, row)
	}
	_, err = fmt.Fprintf(out, "Created mandate %s: up to %s %s at %s, %s per payment, %d payment(s), until %s.\n"+
		"Name it in a session: browserSettings.safeActions.mandates [\"%s\"].\n",
		row.ID, row.MaxAmount, row.Currency, term.Clean(strings.Join(origins, ", ")), row.PerTransaction, row.MaxCount, row.NotAfter.Format(time.RFC3339), row.ID)
	return err
}

type mandateRow struct {
	ID             string    `json:"id"`
	Currency       string    `json:"currency"`
	MaxAmount      string    `json:"maxAmount"`
	PerTransaction string    `json:"perTransaction"`
	MaxCount       int       `json:"maxCount"`
	NotAfter       time.Time `json:"notAfter"`
	Spent          string    `json:"spent"`
	Uses           int       `json:"uses"`
	Status         string    `json:"status"`
}

func printMandates(out io.Writer, list []mandateRow) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(out, "No mandates. Create one with openbase mandates create.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTATUS\tSPENT\tLIMIT\tUSES\tUNTIL")
	for _, m := range list {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s %s\t%s\t%d/%d\t%s\n", m.ID, m.Status, m.Spent, m.Currency, m.MaxAmount, m.Uses, m.MaxCount, m.NotAfter.Format(time.RFC3339))
	}
	return tw.Flush()
}

// mandateKeygen makes a mandate key and saves it, 0600, refusing to
// replace one: a lost key only stops new mandates, a replaced one would
// orphan every mandate it signed.
func mandateKeygen(out io.Writer, path string) error {
	if _, err := os.Stat(path); err == nil { // #nosec G703 -- the key file the user names
		return fmt.Errorf("%s exists; a mandate key is never overwritten (give --key for another file)", path)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	k := mandateKeyFile{Kty: "OKP", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(pub), D: base64.RawURLEncoding.EncodeToString(priv.Seed())}
	raw, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { // #nosec G703 -- the key file's own directory
		return err
	}
	if err := safefile.Create(path, append(raw, '\n'), safefile.SecretMode); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Wrote mandate key %s (key ID %s). It stays on this machine; register its public half with openbase mandates signers add.\n", path, receipt.Thumbprint(pub))
	return err
}
