// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/localsafe"
	"github.com/afterfault/openbase/internal/safeaction"
)

// pending, approve and reject: the person at this machine decides the
// requests a local safe-action session holds (docs/safe-actions.md). They
// see every hold of the daemon: an MCP client's session is not one of
// openbase b's own.

// decidedBy names the person deciding with openbase b in a record.
const decidedBy = "openbase b"

// safeCommand runs pending, approve or reject.
func (h *Host) safeCommand(r *local.RunRequest) *local.RunReply {
	if h.holds == nil {
		return &local.RunReply{Error: "this daemon keeps no safe-action holds"}
	}
	res, err := h.safe(r.Args, time.Now())
	if err != nil {
		return &local.RunReply{Error: err.Error()}
	}
	return h.reply(r, res)
}

func (h *Host) safe(args []string, now time.Time) (result, error) {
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
			b.WriteString("approve one with openbase b approve <id>, refuse it with openbase b reject <id> [--reason text]")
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
	a, err := h.holds.Decide(rest[0], contract.ActionDecision{Decision: cmd, By: decidedBy, Reason: reason})
	switch {
	case errors.Is(err, safeaction.ErrUnknown):
		return result{}, fmt.Errorf("no held request %q: openbase b pending lists them", rest[0])
	case errors.Is(err, safeaction.ErrDecided):
		return result{text: fmt.Sprintf("%s was already %s by %s; nothing changed", a.ID, a.Status, a.DecidedBy), data: a}, nil
	case err != nil:
		return result{}, err
	}
	switch {
	case a.Outcome == "gone":
		return result{text: fmt.Sprintf("%s %s, but the page had already closed, so nothing was sent", a.ID, a.Status), data: a}, nil
	case cmd == "approve":
		return result{text: fmt.Sprintf("Approved %s: the %s to %s was sent unchanged.", a.ID, a.Method, a.URL), data: a}, nil
	case a.ResourceType == "Document":
		return result{text: fmt.Sprintf("Rejected %s: nothing was sent, and the page shows that the request was blocked.", a.ID), data: a}, nil
	}
	return result{text: fmt.Sprintf("Rejected %s: the page got a blocked-request error and nothing was sent.", a.ID), data: a}, nil
}
