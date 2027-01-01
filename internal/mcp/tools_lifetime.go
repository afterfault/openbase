// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/store"
)

type extendIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
	Seconds   int    `json:"seconds,omitempty" jsonschema:"keep the session at least this many more seconds, 60 to 21600 (default: its idle window, else 1800); on a session that ends when idle this also becomes the idle window"`
}

type contextCreateIn struct {
	Name string `json:"name" jsonschema:"a name for the context, unique in the project; session_create contextId takes the name or the id"`
}

type contextListIn struct {
	Name string `json:"name,omitempty" jsonschema:"only the context with this name"`
}

func (s *Server) lifetimeTools() {
	add(s, &sdk.Tool{Name: "session_extend", Description: "Keep a session running longer (default the current one). Sessions from session_create end after a stretch with no tool call, and every call already extends them; use this before a long pause, or when a call warns the session ends soon."},
		func(ctx context.Context, k *call, in extendIn) (result, error) {
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			k.warn = ""
			sec := in.Seconds
			if sec == 0 {
				sec = cmpOr(r.ActivityTimeoutSec, defaultIdleWindow)
			}
			sec, clamped := clampWindow(sec, "seconds")
			end, err := s.d.DB.ExtendSession(ctx, k.project.ID, r.ID, sec, r.ActivityTimeoutSec > 0)
			if err != nil {
				return result{}, err
			}
			text := fmt.Sprintf("session %s now ends at %s", r.ID, end.UTC().Format(time.RFC3339))
			if r.ActivityTimeoutSec > 0 {
				text += fmt.Sprintf(" unless used again: each tool call moves the end %d s past the call", sec)
			}
			if time.Until(end) < time.Duration(sec)*time.Second-5*time.Second {
				text += fmt.Sprintf(" (sessions run at most %s from creation)", store.MaxSessionLifetime)
			}
			return result{text: withNote(text, clamped)}, nil
		})

	add(s, &sdk.Tool{Name: "contexts_create", Description: "Create a named browser context: cookies, storage and logins that sessions load with session_create contextId (persistContext saves them back)."},
		func(ctx context.Context, k *call, in contextCreateIn) (result, error) {
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return result{}, errors.New("name is required, for example contexts_create {name: \"shop-login\"}")
			}
			c, err := s.d.DB.CreateContext(ctx, k.project.ID, &name, store.ContextOptions{})
			if errors.Is(err, store.ErrContextNameExists) {
				return result{}, fmt.Errorf("a context named %q already exists; use it with session_create contextId=%q", name, name)
			}
			if err != nil {
				return result{}, err
			}
			return textf("context %s created (id %s); use it with session_create contextId=%q persistContext=true", name, c.ID, name), nil
		})

	add(s, &sdk.Tool{Name: "contexts_list", Description: "List this project's browser contexts, newest first (at most 50).", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in contextListIn) (result, error) {
			var name *string
			if in.Name != "" {
				name = &in.Name
			}
			list, err := s.d.DB.Contexts(ctx, k.project.ID, name, 50)
			if err != nil {
				return result{}, err
			}
			if len(list) == 0 {
				return textf("no contexts; create one with contexts_create or session_create contextId=<name> persistContext=true"), nil
			}
			var b strings.Builder
			for _, c := range list {
				label := "(unnamed)"
				if c.Name != nil {
					label = *c.Name
				}
				state := "empty"
				if c.Saved {
					state = "saved"
				}
				if c.InUse {
					state += ", in use"
				}
				fmt.Fprintf(&b, "%s  id %s  %s  updated %s\n", label, c.ID, state, c.UpdatedAt.UTC().Format(time.RFC3339))
			}
			return result{text: strings.TrimRight(b.String(), "\n")}, nil
		})
}

// contextID resolves session_create's contextId: an id as given, or a
// context name, created when persist is set and no context has it yet.
func (s *Server) contextID(ctx context.Context, project, ref string, persist bool) (string, error) {
	if uuid.Validate(ref) == nil {
		return ref, nil
	}
	list, err := s.d.DB.Contexts(ctx, project, &ref, 1)
	if err != nil {
		return "", err
	}
	if len(list) > 0 {
		return list[0].ID, nil
	}
	if !persist {
		return "", fmt.Errorf("no context named %q; contexts_list shows this project's contexts, and persistContext=true creates it", ref)
	}
	c, err := s.d.DB.CreateContext(ctx, project, &ref, store.ContextOptions{})
	if errors.Is(err, store.ErrContextNameExists) {
		return s.contextID(ctx, project, ref, false)
	}
	return c.ID, err
}

// contextHeld is session_create's error for a context (ref as the caller
// named it) that another session persists: what to call to go on.
func (k *call) contextHeld(ctx context.Context, ref, id string) error {
	r, err := k.s.d.DB.ContextHolder(ctx, k.project.ID, id)
	return heldBy(ref, r, err, k.c.key, k.c.label)
}

func heldBy(ref string, r store.Session, err error, key, client string) error {
	if err != nil || !r.Live() {
		return fmt.Errorf("context %q is still being saved by the session that just ended; call session_create again in a few seconds", ref)
	}
	use, whose := "session_use with sessionId="+r.ID, "started by this client"
	if !owns(r, key, client) {
		use, whose = use+" and force=true", "started by "+ownerName(r)
	}
	return fmt.Errorf("context %q is in use by session %s (%s), which saves it when it ends. Another conversation may still be working in it: ask the person if you are not sure. To continue in that browser, call %s; to end it and save the login, call session_release with sessionId=%s; to open the login without saving changes, call session_create without persistContext", ref, r.ID, whose, use, r.ID)
}

// savedLogins names up to five of the project's saved contexts, for a
// session that started without one; "" when it has none.
func (k *call) savedLogins(ctx context.Context) string {
	list, err := k.s.d.DB.Contexts(ctx, k.project.ID, nil, 50)
	if err != nil {
		return ""
	}
	return loginsNote(list)
}

func loginsNote(list []store.ContextSummary) string {
	var names []string
	for _, c := range list {
		if c.Saved && c.Name != nil && len(names) < 5 {
			names = append(names, strconv.Quote(*c.Name))
		}
	}
	if len(names) == 0 {
		return ""
	}
	return ". It is not signed in to anything. This project has saved logins: " + strings.Join(names, ", ") +
		"; to use one, call session_create with its name as contextId, and persistContext=true to keep what changes"
}

func cmpOr(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}
