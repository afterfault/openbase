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

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safefile"
	"github.com/afterfault/openbase/internal/term"
)

const actionsUsage = `usage: openbase actions list SESSION_ID [--all] [--wait SECONDS] [--json]
       openbase actions show SESSION_ID ACTION_ID [--screenshot FILE] [--json]
       openbase actions approve SESSION_ID ACTION_ID [--shown DIGEST] [--reason TEXT]
       openbase actions reject SESSION_ID ACTION_ID [--reason TEXT]

A session created with safe-action mode (--safe-actions hold) holds each
state-changing request (form posts, purchases, sends, deletes) until it is
approved, which sends it unchanged, or rejected, which fails it in the page.
See docs/safe-actions.md`

func actionsCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 {
		return errors.New(actionsUsage)
	}
	verb, session := args[0], args[1]
	f := flag.NewFlagSet("actions "+verb, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	all := f.Bool("all", false, "list decided actions too")
	wait := f.Int("wait", 0, "wait up to SECONDS (at most 60) for a change before listing")
	asJSON := f.Bool("json", false, "print JSON")
	shot := f.String("screenshot", "", "save the screenshot taken when the action was held to FILE")
	reason := f.String("reason", "", "why, kept in the action's record")
	shown := f.String("shown", "", "approve only the record with this shown digest, as \"actions show\" printed it")
	var id string
	rest := args[2:]
	switch verb {
	case "list":
	case "show", "approve", "reject":
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return errors.New(actionsUsage)
		}
		id, rest = rest[0], rest[1:]
	default:
		return errors.New(actionsUsage)
	}
	if err := f.Parse(rest); err != nil || f.NArg() != 0 {
		return errors.New(actionsUsage)
	}
	if *wait < 0 || *wait > 60 {
		return errors.New("--wait must be between 0 and 60 seconds")
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	base := "/v1/x/sessions/" + url.PathEscape(session) + "/actions"
	switch verb {
	case "list":
		q := url.Values{}
		if !*all {
			q.Set("status", contract.ActionPending)
		}
		if *wait > 0 {
			q.Set("wait", fmt.Sprint(*wait))
		}
		var list contract.ActionList
		if err := c.Send(ctx, http.MethodGet, base+"?"+q.Encode(), "", nil, &list); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(out, list)
		}
		return printActions(out, list.Actions, *all)
	case "show":
		var a contract.Action
		if err := c.Send(ctx, http.MethodGet, base+"/"+url.PathEscape(id), "", nil, &a); err != nil {
			return err
		}
		if *shot != "" {
			if err := saveScreenshot(ctx, c.Base, c.Key, base+"/"+url.PathEscape(id)+"/screenshot", *shot); err != nil {
				return err
			}
		}
		if *asJSON {
			return printJSON(out, a)
		}
		return printAction(out, a)
	}
	decision := map[string]string{"reason": *reason}
	if verb == "approve" {
		// The approval names the record it approves: the one "actions show"
		// printed (--shown), or else the one read now, which the message
		// below describes. A record that changed since is refused.
		if *shown == "" {
			// The page's details, which change the record, take a moment.
			var held contract.Action
			for try := 0; try == 0 || held.Describing && try < 20; try++ {
				if try > 0 {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(250 * time.Millisecond):
					}
				}
				held = contract.Action{}
				if err := c.Send(ctx, http.MethodGet, base+"/"+url.PathEscape(id), "", nil, &held); err != nil {
					return err
				}
			}
			*shown = held.ShownDigest
		}
		decision["shownDigest"] = *shown
	}
	var a contract.Action
	raw, _ := json.Marshal(decision)
	if err := c.Send(ctx, http.MethodPost, base+"/"+url.PathEscape(id)+"/"+verb, "application/json", bytes.NewReader(raw), &a); err != nil {
		return err
	}
	if a.Outcome == "gone" {
		_, err = fmt.Fprintf(out, "%s %s, but its page had closed: nothing was sent.\n", a.ID, a.Status)
		return err
	}
	if verb == "approve" {
		_, err = fmt.Fprintf(out, "Approved %s: %s %s was sent unchanged.\n", a.ID, a.Method, term.Clean(a.URL))
		return err
	}
	_, err = fmt.Fprintf(out, "Rejected %s: nothing was sent; the page saw a blocked request.\n", a.ID)
	return err
}

func printJSON(out io.Writer, v any) error {
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

func printActions(out io.Writer, list []contract.Action, all bool) error {
	if len(list) == 0 {
		msg := "Nothing is waiting for a decision."
		if all {
			msg = "No actions held yet."
		}
		_, err := fmt.Fprintln(out, msg)
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTATUS\tAGE\tSUMMARY")
	for _, a := range list {
		age := time.Since(a.CreatedAt).Round(time.Second)
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.ID, a.Status, age, term.Clean(a.Summary))
	}
	return tw.Flush()
}

func printAction(out io.Writer, a contract.Action) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n%s\n%s %s\n", a.ID, a.Status, term.Clean(a.Summary), a.Method, term.Clean(a.URL))
	if a.PageURL != "" {
		fmt.Fprintf(&b, "page        %s\n", term.Clean(a.PageURL))
	}
	if a.FrameURL != "" && a.FrameURL != a.PageURL {
		fmt.Fprintf(&b, "frame       %s\n", term.Clean(a.FrameURL))
	}
	if a.Element != "" {
		fmt.Fprintf(&b, "element     %s\n", term.Clean(a.Element))
	}
	if a.Body != nil {
		for _, x := range a.Body.Fields {
			fmt.Fprintf(&b, "  %-18s %s\n", term.Clean(x.Name), term.Clean(x.Value))
		}
		if a.Body.Text != "" {
			fmt.Fprintf(&b, "body        %s\n", term.Clean(a.Body.Text))
		}
	}
	if a.DecidedBy != "" {
		fmt.Fprintf(&b, "decided by  %s%s\n", term.Clean(a.DecidedBy), term.Clean(reasonSuffix(a.Reason)))
	}
	if a.ShownDigest != "" && a.Status == contract.ActionPending {
		fmt.Fprintf(&b, "shown       %s (approve this record: --shown %s)\n", a.ShownDigest, a.ShownDigest)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func reasonSuffix(r string) string {
	if r == "" {
		return ""
	}
	return ": " + r
}

func saveScreenshot(ctx context.Context, base, key, path, file string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil) // #nosec G704 -- base is the user's configured OpenBase server
	if err != nil {
		return err
	}
	req.Header.Set("X-BB-API-Key", key)
	res, err := (&http.Client{Timeout: 60 * time.Second}).Do(req) // #nosec G704 -- base is the user's configured OpenBase server
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("no screenshot for this action (HTTP %d)", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return err
	}
	return safefile.WriteAtomic(file, data, 0o600) // the screenshot file the user names
}
