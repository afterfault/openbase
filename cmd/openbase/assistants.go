// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"

	"github.com/afterfault/openbase/internal/login"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/term"
)

const assistantsUsage = "usage: openbase assistants list | openbase assistants revoke ID"

// assistantsCommand lists and revokes the hosted assistants signed in to the
// key's project (docs/guides/assistants.md).
func assistantsCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(assistantsUsage)
	}
	list := args[0] == "list" && len(args) == 1
	if !list && (args[0] != "revoke" || len(args) != 2) {
		return errors.New(assistantsUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	const path = "/v1/x/assistants"
	if !list {
		err = c.Send(ctx, http.MethodDelete, path+"/"+url.PathEscape(args[1]), "", nil, nil)
		if e, ok := errors.AsType[*login.Error](err); ok && e.Status == http.StatusNotFound {
			return fmt.Errorf("no assistant %s in this project; openbase assistants list shows them", term.Clean(args[1]))
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "Revoked. Its access ended, and the browsers it had open are closing.")
		return err
	}
	var v struct{ Data []store.OAuthGrant }
	err = c.Send(ctx, http.MethodGet, path, "", nil, &v)
	if e, ok := errors.AsType[*login.Error](err); ok && e.Status == http.StatusNotFound {
		return errors.New("this server has no assistant sign-in; its operator turns it on with OPENBASE_OAUTH=on")
	}
	if err != nil {
		return err
	}
	if len(v.Data) == 0 {
		_, err = fmt.Fprintln(out, "No assistants are connected.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tAPP\tSENDS TO\tCONNECTED\tLAST USED")
	for _, g := range v.Data {
		host := g.RedirectURI
		if u, err := url.Parse(host); err == nil {
			host = u.Host
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", g.ID, term.Clean(g.Client), term.Clean(host), g.ConnectedAt.Local().Format("2006-01-02 15:04"), g.LastUsedAt.Local().Format("2006-01-02 15:04"))
	}
	return tw.Flush()
}
