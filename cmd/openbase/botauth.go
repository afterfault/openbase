// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"
)

const botAuthUsage = `usage: openbase botauth keys create [--activate-after DURATION]
       openbase botauth keys list
       openbase botauth keys rotate [--activate-after DURATION] [--overlap DURATION]
       openbase botauth keys revoke KEY_ID
       openbase botauth settings get
       openbase botauth settings set --agent URL (--hosts HOST,... | --all) [--format cloudflare|ietf]
       openbase botauth settings delete

Web Bot Auth: sessions created with browserSettings.botAuth sign their
requests with the project's Ed25519 key, so sites can verify the agent
against the key directory. Only public keys are ever shown. See
docs/web-bot-auth.md`

type botAuthKeyInfo struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"`
	ActivatesAt time.Time  `json:"activatesAt"`
	RetiresAt   *time.Time `json:"retiresAt"`
	PublicKey   struct {
		X string `json:"x"`
	} `json:"publicKey"`
}

type botAuthSettingsInfo struct {
	SignatureAgent string          `json:"signatureAgent"`
	Format         string          `json:"format"`
	Scope          json.RawMessage `json:"scope"`
	DirectoryURL   string          `json:"directoryUrl"`
}

func botAuthCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 {
		return errors.New(botAuthUsage)
	}
	switch args[0] {
	case "keys":
		return botAuthKeys(ctx, args[1], args[2:], out)
	case "settings":
		return botAuthSettings(ctx, args[1], args[2:], out)
	}
	return errors.New(botAuthUsage)
}

func seconds(d time.Duration) int64 { return int64(d / time.Second) }

// revokeArg is revoke's one argument, taken as is: key IDs are base64url
// thumbprints and can start with "-". A leading "--" is allowed.
func revokeArg(args []string) (string, error) {
	if len(args) == 2 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) != 1 || args[0] == "" || args[0] == "--" {
		return "", errors.New(botAuthUsage)
	}
	return args[0], nil
}

func botAuthKeys(ctx context.Context, verb string, args []string, out io.Writer) error {
	if verb == "revoke" {
		id, err := revokeArg(args)
		if err != nil {
			return err
		}
		c, err := apiClient()
		if err != nil {
			return err
		}
		if err := c.Send(ctx, http.MethodPost, "/v1/x/botauth/keys/"+url.PathEscape(id)+"/revoke", "", nil, nil); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Revoked key %s: removed from the directory; sessions stop signing with it within a minute.\n", id)
		return err
	}
	if verb != "list" && verb != "create" && verb != "rotate" {
		return errors.New(botAuthUsage)
	}
	f := flag.NewFlagSet("botauth keys "+verb, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	after := f.Duration("activate-after", -1, "publish the key this long before it signs")
	overlap := f.Duration("overlap", -1, "keep the old key published this long after the new one signs")
	if err := f.Parse(args); err != nil {
		return errors.New(botAuthUsage)
	}
	rest := f.NArg()
	if rest != 0 || verb != "rotate" && *overlap >= 0 || verb == "list" && *after >= 0 {
		return errors.New(botAuthUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	body := map[string]int64{}
	if *after >= 0 {
		body["activateAfterSeconds"] = seconds(*after)
	}
	if *overlap >= 0 {
		body["overlapSeconds"] = seconds(*overlap)
	}
	raw, _ := json.Marshal(body)
	switch verb {
	case "list":
		var list struct {
			Keys []botAuthKeyInfo `json:"keys"`
		}
		if err := c.Send(ctx, http.MethodGet, "/v1/x/botauth/keys", "", nil, &list); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "KEY ID\tSTATUS\tSIGNS FROM\tRETIRES")
		for _, k := range list.Keys {
			retires := "-"
			if k.RetiresAt != nil {
				retires = k.RetiresAt.Format(time.RFC3339)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.ID, k.Status, k.ActivatesAt.Format(time.RFC3339), retires)
		}
		return tw.Flush()
	case "create":
		var k botAuthKeyInfo
		if err := c.Send(ctx, http.MethodPost, "/v1/x/botauth/keys", "application/json", bytes.NewReader(raw), &k); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "Created key %s (%s, signs from %s). Public key x=%s.\n", k.ID, k.Status, k.ActivatesAt.Format(time.RFC3339), k.PublicKey.X)
		return err
	case "rotate":
		var r struct {
			Key      botAuthKeyInfo   `json:"key"`
			Retiring []botAuthKeyInfo `json:"retiring"`
		}
		if err := c.Send(ctx, http.MethodPost, "/v1/x/botauth/keys/rotate", "application/json", bytes.NewReader(raw), &r); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "Rotated in key %s: published now, signs from %s.\n", r.Key.ID, r.Key.ActivatesAt.Format(time.RFC3339)); err != nil {
			return err
		}
		for _, k := range r.Retiring {
			if k.RetiresAt == nil {
				continue
			}
			if _, err := fmt.Fprintf(out, "Key %s stays published until %s.\n", k.ID, k.RetiresAt.Format(time.RFC3339)); err != nil {
				return err
			}
		}
		return nil
	}
	return errors.New(botAuthUsage)
}

func botAuthSettings(ctx context.Context, verb string, args []string, out io.Writer) error {
	if verb != "get" && verb != "set" && verb != "delete" {
		return errors.New(botAuthUsage)
	}
	f := flag.NewFlagSet("botauth settings "+verb, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	agent := f.String("agent", "", "Signature-Agent: the key directory URL on a domain you control")
	hosts := f.String("hosts", "", "comma-separated hosts to sign requests to")
	all := f.Bool("all", false, "sign requests to every host")
	format := f.String("format", "", "header format: cloudflare (default) or ietf")
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		return errors.New(botAuthUsage)
	}
	flags := *agent != "" || *hosts != "" || *all || *format != ""
	if verb != "set" && flags || verb == "set" && (*agent == "" || (*hosts == "") == !*all) {
		return errors.New(botAuthUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	switch verb {
	case "delete":
		if err := c.Send(ctx, http.MethodDelete, "/v1/x/botauth/settings", "", nil, nil); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Deleted bot auth settings; the key directory is no longer served.")
		return err
	case "get", "set":
	default:
		return errors.New(botAuthUsage)
	}
	var s botAuthSettingsInfo
	if verb == "get" {
		err = c.Send(ctx, http.MethodGet, "/v1/x/botauth/settings", "", nil, &s)
	} else {
		body := map[string]any{"signatureAgent": *agent, "scope": "all"}
		if !*all {
			var list []string
			for h := range strings.SplitSeq(*hosts, ",") {
				if h = strings.TrimSpace(h); h != "" {
					list = append(list, h)
				}
			}
			body["scope"] = list
		}
		if *format != "" {
			body["format"] = *format
		}
		raw, _ := json.Marshal(body)
		err = c.Send(ctx, http.MethodPut, "/v1/x/botauth/settings", "application/json", bytes.NewReader(raw), &s)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Signature-Agent: %s\nFormat: %s\nScope: %s\nDirectory: %s\n", s.SignatureAgent, s.Format, s.Scope, s.DirectoryURL)
	return err
}
