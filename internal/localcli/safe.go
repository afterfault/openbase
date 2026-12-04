// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/localsafe"
	"github.com/afterfault/openbase/internal/safeaction"
)

// pending, approve and reject: the requests the local browser holds
// (docs/local-mode.md). pending sees every hold of the daemon: an MCP
// client's session is not one of openbase b's own. approve and reject do
// not decide: an agent runs openbase b too. They open a confirmation page
// on the screen, and the person's click there decides.

// safeCommand runs pending, approve or reject.
func (h *Host) safeCommand(ctx context.Context, r *local.RunRequest) *local.RunReply {
	if h.holds == nil {
		return &local.RunReply{Error: "this daemon keeps no safe-action holds"}
	}
	res, err := h.safe(ctx, r.Args, r.TestClick, time.Now())
	if err != nil {
		return &local.RunReply{Error: err.Error()}
	}
	return h.reply(r, res)
}

func (h *Host) safe(ctx context.Context, args []string, testClick string, now time.Time) (result, error) {
	cmd := args[0]
	f, rest, err := flags(args[1:], "--reason")
	if err != nil {
		return result{}, err
	}
	if cmd == "pending" {
		if err := only(f, "--all"); err != nil {
			return result{}, err
		}
		if len(rest) > 0 {
			return result{}, usage("pending [--all]")
		}
		status := contract.ActionPending
		if _, all := f["--all"]; all {
			status = ""
		}
		list := h.holds.List(status)
		if len(list) == 0 {
			if status == "" {
				return result{text: "No requests held: no local safe-action session has held one yet.", data: []localsafe.Listed{}}, nil
			}
			return result{text: "Nothing is waiting for a decision.", data: []localsafe.Listed{}}, nil
		}
		var b strings.Builder
		for _, a := range list {
			b.WriteString(safeaction.Text(a.Action, now))
			fmt.Fprintf(&b, "  held in the session of %s\n", a.Owner)
		}
		if status != "" {
			b.WriteString("decide one with openbase b approve <id> or reject <id> [--reason text]: either opens a confirmation page on this machine's screen, where the person decides")
		}
		return result{text: strings.TrimRight(b.String(), "\n"), data: list}, nil
	}
	if err := only(f, "--reason"); err != nil {
		return result{}, err
	}
	if len(rest) != 1 {
		return result{}, usage(cmd + " <id> [--reason text]")
	}
	reason := f["--reason"]
	if len(reason) > 500 {
		return result{}, errors.New("--reason accepts at most 500 bytes")
	}
	a, err := h.holds.Decide(ctx, rest[0], "openbase b "+cmd+" (run in a shell on this machine)", testClick, reason)
	switch {
	case errors.Is(err, safeaction.ErrUnknown):
		return result{}, fmt.Errorf("no held request %q: openbase b pending lists them", rest[0])
	case errors.Is(err, safeaction.ErrDecided):
		return result{text: fmt.Sprintf("%s was already %s by %s; nothing changed", a.ID, a.Status, a.DecidedBy), data: a}, nil
	case err != nil:
		return result{}, err
	}
	by := "the person on the confirmation page"
	switch {
	case a.Outcome == "gone":
		return result{text: fmt.Sprintf("%s %s by %s, but the page had already closed, so nothing was sent", a.ID, a.Status, by), data: a}, nil
	case a.Status == contract.ActionApproved:
		return result{text: fmt.Sprintf("Approved %s by %s: the %s to %s was sent unchanged.", a.ID, by, a.Method, a.URL), data: a}, nil
	case a.ResourceType == "Document":
		return result{text: fmt.Sprintf("Rejected %s by %s: nothing was sent, and the page shows that the request was blocked.", a.ID, by), data: a}, nil
	}
	return result{text: fmt.Sprintf("Rejected %s by %s: the page got a blocked-request error and nothing was sent.", a.ID, by), data: a}, nil
}
