// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/store"
)

// connectWait is how long a person has to sign in and press Done.
const connectWait = 30 * time.Minute

// connectSaveWait is how long a sign-in waits for the session's end to
// store the profile.
const connectSaveWait = 2 * time.Minute

func (a *API) accountRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"POST /v1/x/accounts/connect": a.connectAccount,
		"GET /v1/x/accounts":          a.listAccounts,
		"DELETE /v1/x/accounts/{id}":  a.deleteAccount,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	m.HandleFunc("GET /v1/x/accounts/connect/{id}", a.connectStep(""))
	m.HandleFunc("POST /v1/x/accounts/connect/{id}/done", a.connectStep("done"))
	m.HandleFunc("POST /v1/x/accounts/connect/{id}/cancel", a.connectStep("cancel"))
	for _, p := range []string{"/v1/x/accounts/connect/{id}", "/v1/x/accounts/connect/{id}/done", "/v1/x/accounts/connect/{id}/cancel"} {
		m.HandleFunc("OPTIONS "+p, a.preflight)
	}
}

// ConnectRequest starts a sign-in: the page to sign in on, and the context
// to save it into (by ID, else by name, else named after the site's host).
type ConnectRequest struct {
	URL       string `json:"url"`
	Name      string `json:"name,omitempty"`
	ContextID string `json:"contextId,omitempty"`
	// ByAgent: an MCP tool asks, and the agent gets the link.
	ByAgent bool `json:"-"`
}

// ConnectInfo is a sign-in as the API reports it. The token and links are
// only in the response that started it.
type ConnectInfo struct {
	store.AccountConnect
	Token      string     `json:"token,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	ViewerURL  string     `json:"viewerUrl,omitempty"`
	EventsURL  string     `json:"eventsUrl,omitempty"`
	HandoffURL string     `json:"handoffUrl,omitempty"`
	DoneURL    string     `json:"doneUrl,omitempty"`
}

// ConnectAccount starts a sign-in session on the context, opens the URL in
// it and returns a control-scope embed token for the person who signs in.
// Done saves the signed-in profile into the context; the context then
// works for any session of the project.
func (a *API) ConnectAccount(ctx context.Context, p store.Project, creatorKey, creatorClient string, in ConnectRequest) (ConnectInfo, error) {
	u, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || len(in.URL) > 2048 {
		return ConnectInfo{}, bad("url must be an http or https URL, such as https://github.com/login")
	}
	if in.Name != "" && (utf8.RuneCountInString(in.Name) > 128 || strings.TrimSpace(in.Name) == "") {
		return ConnectInfo{}, bad("name must be 1 to 128 characters")
	}
	var cx store.Context
	created := false
	switch {
	case in.ContextID != "":
		if uuid.Validate(in.ContextID) != nil {
			return ConnectInfo{}, bad("contextId is not a context ID")
		}
		if cx, err = a.db.Context(ctx, p.ID, in.ContextID); err != nil {
			return ConnectInfo{}, err
		}
	default:
		name := in.Name
		if name == "" {
			name = u.Hostname()
		}
		list, err := a.db.Contexts(ctx, p.ID, &name, 2)
		if err != nil {
			return ConnectInfo{}, err
		}
		switch len(list) {
		case 0:
			if cx, err = a.db.CreateContext(ctx, p.ID, &name, store.ContextOptions{Personal: true}); err != nil {
				return ConnectInfo{}, err
			}
			created = true
		case 1:
			cx = list[0].Context
		default:
			return ConnectInfo{}, problem{http.StatusConflict, fmt.Sprintf("%d contexts are named %q; pass contextId", len(list), name)}
		}
	}
	if _, _, inUse, err := a.db.ContextSaveState(ctx, cx.ID); err != nil {
		return ConnectInfo{}, err
	} else if inUse {
		return ConnectInfo{}, store.ErrContextInUse
	}
	ok := false
	defer func() {
		if !ok && created {
			a.dropContext(p.ID, cx.ID)
		}
	}()
	raw, _ := json.Marshal(map[string]any{"keepAlive": true, "timeout": int((connectWait + 5*time.Minute) / time.Second),
		// The context is saved only after Done, so an abandoned sign-in
		// leaves it as it was; the person's typing is neither recorded nor
		// logged.
		"browserSettings": map[string]any{"context": map[string]any{"id": cx.ID, "persist": true, "confirmSave": true},
			"recordSession": false, "logSession": false}})
	rec, err := a.CreateSession(ctx, p, raw, creatorKey, creatorClient)
	if err != nil {
		return ConnectInfo{}, err
	}
	defer func() {
		if !ok {
			go func() {
				rctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				_, _ = a.service.Release(rctx, p.ID, rec.ID)
			}()
		}
	}()
	if err := a.pageCDP(ctx, rec, func(call cdpCall) error {
		return call("Page.navigate", map[string]any{"url": u.String()}, nil)
	}); err != nil {
		return ConnectInfo{}, fmt.Errorf("could not open %s in the sign-in session: %w", u.Host, err)
	}
	h, handURL, err := a.CreateHandoff(ctx, store.Handoff{ProjectID: p.ID, SessionID: rec.ID, AllowInput: true, ByAgent: in.ByAgent,
		Message: "Sign in to " + u.Hostname() + " in this browser, then press Done. OpenBase saves the signed-in profile for your agents."}, connectWait)
	if err != nil {
		return ConnectInfo{}, err
	}
	c, err := a.db.CreateAccountConnect(ctx, store.AccountConnect{ProjectID: p.ID, SessionID: rec.ID, ContextID: cx.ID, HandoffID: h.ID, URL: u.String(), CreatedContext: created})
	if err != nil {
		return ConnectInfo{}, err
	}
	ok = true
	links := a.Embed(rec, true, connectWait)
	info := ConnectInfo{AccountConnect: c, Token: links.Token, ExpiresAt: &links.ExpiresAt, ViewerURL: links.ViewerURL, EventsURL: links.EventsURL,
		HandoffURL: handURL, DoneURL: a.cfg.PublicURL + "/v1/x/accounts/connect/" + c.ID + "/done?" + url.Values{"token": {links.Token}}.Encode()}
	return info, nil
}

// ConnectStatus returns a sign-in, moving it on first when its state
// changed: Done pressed, the profile saved, the session gone.
func (a *API) ConnectStatus(ctx context.Context, project, id string) (store.AccountConnect, error) {
	if uuid.Validate(id) != nil {
		return store.AccountConnect{}, contract.ErrNotFound
	}
	c, err := a.db.AccountConnect(ctx, project, id)
	if err != nil {
		return c, err
	}
	return a.resolveConnect(ctx, c)
}

// FinishConnect presses Done for the person.
func (a *API) FinishConnect(ctx context.Context, c store.AccountConnect) (store.AccountConnect, error) {
	if c.Status == store.ConnectPending {
		if _, err := a.db.FinishHandoff(ctx, c.HandoffID, ""); err != nil {
			return c, err
		}
	}
	return a.resolveConnect(ctx, c)
}

// CancelConnect ends a sign-in that has not been saved, saving nothing.
func (a *API) CancelConnect(ctx context.Context, c store.AccountConnect) (store.AccountConnect, error) {
	moved, ok, err := a.db.MoveAccountConnect(ctx, c.ID, store.ConnectPending, store.ConnectCancelled, "", nil)
	if err != nil || !ok {
		return a.reread(ctx, c, err)
	}
	a.releaseConnect(moved)
	if moved.CreatedContext {
		a.dropContext(moved.ProjectID, moved.ContextID)
	}
	a.Publish(moved.SessionID, EventAccountCancel, map[string]any{"connectId": moved.ID, "contextId": moved.ContextID})
	return moved, nil
}

// resolveConnect moves a sign-in along. Each move is a compare-and-set, so
// concurrent callers (the status endpoint, Done, streams on any replica)
// make it once.
func (a *API) resolveConnect(ctx context.Context, c store.AccountConnect) (store.AccountConnect, error) {
	switch c.Status {
	case store.ConnectPending:
		h, err := a.db.Handoff(ctx, c.ProjectID, c.HandoffID)
		if err != nil {
			return c, err
		}
		rec, err := a.db.Get(ctx, c.ProjectID, c.SessionID)
		if err != nil {
			return c, err
		}
		switch {
		case rec.Status != store.Running:
			return a.failConnect(ctx, c, store.ConnectPending, "the sign-in session ended before Done was pressed; nothing was saved")
		case h.DoneAt != nil:
			domains := a.signInDomains(ctx, rec)
			if err := a.db.ConfirmContextSave(ctx, c.ProjectID, c.SessionID); err != nil {
				return a.failConnect(ctx, c, store.ConnectPending, "the sign-in could not be saved: the session was ending")
			}
			moved, ok, err := a.db.MoveAccountConnect(ctx, c.ID, store.ConnectPending, store.ConnectSaving, "", domains)
			if err != nil || !ok {
				return a.reread(ctx, c, err)
			}
			a.releaseConnect(moved)
			return moved, nil
		case time.Now().After(h.ExpiresAt):
			a.releaseConnect(c)
			return a.failConnect(ctx, c, store.ConnectPending, "the sign-in page expired before Done was pressed; nothing was saved")
		}
	case store.ConnectSaving:
		updated, saved, inUse, err := a.db.ContextSaveState(ctx, c.ContextID)
		if errors.Is(err, contract.ErrNotFound) {
			return a.failConnect(ctx, c, store.ConnectSaving, "the context was deleted before the sign-in was saved")
		}
		if err != nil {
			return c, err
		}
		if saved && !inUse && updated.After(c.UpdatedAt) {
			moved, ok, err := a.db.MoveAccountConnect(ctx, c.ID, store.ConnectSaving, store.ConnectConnected, "", nil)
			if err != nil || !ok {
				return a.reread(ctx, c, err)
			}
			a.Publish(moved.SessionID, EventAccountDone, map[string]any{"connectId": moved.ID, "contextId": moved.ContextID, "domains": moved.Domains})
			return moved, nil
		}
		if time.Since(c.UpdatedAt) > connectSaveWait {
			return a.failConnect(ctx, c, store.ConnectSaving, "the session ended but the sign-in was not saved in time")
		}
	}
	return c, nil
}

func (a *API) reread(ctx context.Context, c store.AccountConnect, err error) (store.AccountConnect, error) {
	if err != nil && !errors.Is(err, contract.ErrNotFound) {
		return c, err
	}
	return a.db.AccountConnectByID(ctx, c.ID)
}

func (a *API) failConnect(ctx context.Context, c store.AccountConnect, from, why string) (store.AccountConnect, error) {
	moved, ok, err := a.db.MoveAccountConnect(ctx, c.ID, from, store.ConnectFailed, why, nil)
	if err != nil || !ok {
		return a.reread(ctx, c, err)
	}
	if moved.CreatedContext {
		a.dropContext(moved.ProjectID, moved.ContextID)
	}
	a.Publish(moved.SessionID, EventAccountFailed, map[string]any{"connectId": moved.ID, "contextId": moved.ContextID, "error": why})
	return moved, nil
}

// releaseConnect ends the sign-in session in the background: its end saves
// the profile when Done was pressed.
func (a *API) releaseConnect(c store.AccountConnect) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := a.service.Release(ctx, c.ProjectID, c.SessionID); err != nil {
			a.logger().Warn("sign-in session release failed; it ends at its timeout", "session_id", c.SessionID, "error", err.Error())
		}
	}()
}

// dropContext deletes a context a failed sign-in created, once its session
// has let go of it.
func (a *API) dropContext(project, id string) {
	go func() {
		var err error
		for range 30 {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err = a.removeAccountContext(ctx, project, id)
			cancel()
			if err == nil || errors.Is(err, contract.ErrNotFound) {
				return
			}
			time.Sleep(2 * time.Second)
		}
		// The context and its row are kept, so deleting the account later
		// removes them.
		a.logger().Warn("a failed sign-in's context could not be deleted", "context_id", id, "error", err.Error())
	}()
}

// signInCookie names cookies that usually hold a sign-in.
var signInCookie = regexp.MustCompile(`(?i)(sess|auth|token|sid|login|user|jwt|remember)`)

// signInDomains lists the domains holding sign-in cookies in the session's
// browser: HttpOnly cookies, or cookies named like a session. Cookie values
// never leave the browser.
func (a *API) signInDomains(ctx context.Context, rec store.Session) []string {
	var got struct {
		Cookies []struct {
			Name     string `json:"name"`
			Domain   string `json:"domain"`
			HTTPOnly bool   `json:"httpOnly"`
		} `json:"cookies"`
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := a.pageCDP(cctx, rec, func(call cdpCall) error { return call("Network.getAllCookies", nil, &got) }); err != nil {
		return []string{}
	}
	list := []string{}
	for _, c := range got.Cookies {
		d := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if d == "" || (!c.HTTPOnly && !signInCookie.MatchString(c.Name)) || slices.Contains(list, d) {
			continue
		}
		list = append(list, d)
	}
	slices.Sort(list)
	return list
}

// cdpCall sends one CDP command and decodes its result into out.
type cdpCall func(method string, params, out any) error

// pageCDP runs CDP commands on the session's first page through its agent,
// as the live view does: it bypasses the gateway, so it is not a client.
func (a *API) pageCDP(ctx context.Context, rec store.Session, run func(cdpCall) error) error {
	info, err := a.service.Info(ctx, rec)
	if err != nil {
		return err
	}
	if len(info.Pages) == 0 {
		return errors.New("the session has no page")
	}
	endpoint, err := url.Parse(rec.AgentURL)
	if err != nil || endpoint.Host == "" {
		return contract.ErrNotRunning
	}
	endpoint.Scheme = "ws" + strings.TrimPrefix(endpoint.Scheme, "http")
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + contract.AgentPathPageCDP + info.Pages[0].ID
	up, err := wsrelay.Dial(ctx, endpoint.String(), a.signer.AgentToken(rec.ID), nil)
	if err != nil {
		return err
	}
	defer up.CloseNow() //nolint:errcheck // teardown
	up.SetReadLimit(16 << 20)
	var id int64
	return run(func(method string, params, out any) error {
		id++
		if params == nil {
			params = map[string]any{}
		}
		msg, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err != nil {
			return err
		}
		if err := up.Write(ctx, websocket.MessageText, msg); err != nil {
			return err
		}
		for {
			_, data, err := up.Read(ctx)
			if err != nil {
				return err
			}
			var reply struct {
				ID     int64           `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(data, &reply) != nil || reply.ID != id {
				continue
			}
			if reply.Error != nil {
				return errors.New(method + ": " + reply.Error.Message)
			}
			if out != nil && len(reply.Result) > 0 {
				return json.Unmarshal(reply.Result, out)
			}
			return nil
		}
	})
}

func (a *API) connectAccount(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var in ConnectRequest
	if err := body(w, r, &in, false); err != nil {
		return err
	}
	info, err := a.ConnectAccount(r.Context(), p, KeyID(r), "accounts", in)
	if err != nil {
		return err
	}
	write(w, http.StatusCreated, info)
	return nil
}

// connectStep reads a sign-in, or presses Done or cancels it, with the
// project's API key or the control token the sign-in was started with.
func (a *API) connectStep(step string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.cors(w, r) {
			fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
			return
		}
		c, err := a.connectAccess(r, step != "")
		if err == nil {
			switch step {
			case "done":
				c, err = a.FinishConnect(r.Context(), c)
			case "cancel":
				c, err = a.CancelConnect(r.Context(), c)
			default:
				c, err = a.resolveConnect(r.Context(), c)
			}
		}
		if err != nil {
			fail(w, err)
			return
		}
		write(w, 200, c)
	}
}

func (a *API) connectAccess(r *http.Request, change bool) (store.AccountConnect, error) {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return store.AccountConnect{}, contract.ErrNotFound
	}
	tok := r.URL.Query().Get("token")
	if tok == "" {
		tok = r.Header.Get(embedHeader)
	}
	if tok == "" {
		p, err := a.Authenticate(r)
		if err != nil {
			return store.AccountConnect{}, err
		}
		return a.db.AccountConnect(r.Context(), p.ID, id)
	}
	c, err := a.db.AccountConnectByID(r.Context(), id)
	if errors.Is(err, contract.ErrNotFound) {
		return c, contract.ErrUnauthorized
	} else if err != nil {
		return c, err
	}
	epoch, err := a.db.LinkEpoch(r.Context(), c.SessionID)
	if err != nil {
		return c, contract.ErrUnauthorized
	}
	return c, a.connectLink(c.SessionID, tok, epoch, change)
}

// connectLink checks a sign-in's link token: any live link of the session
// reads its state; only a link minted for the person (the sign-in's control
// token, an embed control token) presses Done or cancels it. A link the
// agent minted with live_view sends input, but finishing or abandoning the
// person's sign-in is the person's decision.
func (a *API) connectLink(session, tok string, epoch int64, change bool) error {
	g, ok := a.signer.VerifyLiveGrant(session, tok, epoch, time.Now())
	if !ok {
		return contract.ErrUnauthorized
	}
	if change && !g.Person {
		return problem{http.StatusForbidden, "only the person's control token can press Done or cancel a sign-in; this one can only watch, or was made for the agent (live_view)"}
	}
	return nil
}

func (a *API) listAccounts(w http.ResponseWriter, r *http.Request, p store.Project) error {
	list, err := a.db.Accounts(r.Context(), p.ID)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"data": list})
	return nil
}

// DeleteAccount deletes a connected account's context and its saved
// profile.
func (a *API) DeleteAccount(ctx context.Context, project, id string) error {
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	if ok, err := a.db.IsAccount(ctx, project, id); err != nil {
		return err
	} else if !ok {
		return contract.ErrNotFound
	}
	return a.removeAccountContext(ctx, project, id)
}

// errProfileNotRemoved: a context's saved profile could not be removed, so
// the context was kept for another try.
var errProfileNotRemoved = problem{http.StatusServiceUnavailable, "the saved sign-in could not be removed; nothing was deleted, try again"}

// removeAccountContext removes a connected account's saved profile, then its
// context and account record. If the profile cannot be removed nothing is
// deleted, so a retry finds it again.
func (a *API) removeAccountContext(ctx context.Context, project, id string) error {
	err := a.db.DeleteContextRemoving(ctx, project, id, func(ctx context.Context, blobs []string) error {
		for _, b := range blobs {
			if err := a.blobs.Remove(ctx, b); err != nil && !errors.Is(err, fs.ErrNotExist) {
				a.logger().Warn("saved profile not removed", "context_id", id, "error", err.Error())
				return errProfileNotRemoved
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return a.db.ForgetAccount(ctx, project, id)
}

func (a *API) deleteAccount(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.DeleteAccount(r.Context(), p.ID, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
