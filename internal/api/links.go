// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
)

// liveLinkTTL is how long a live-view link can open a view. A view already
// open stays open until it is closed, the session ends or the session's
// links are revoked.
const liveLinkTTL = 15 * time.Minute

// liveLinkMaxAge is the longest a live-view link can be renewed for by an
// open view, from when it was made.
const liveLinkMaxAge = 24 * time.Hour

// liveRenewHeader carries a fresh live token in a live view's page list.
const liveRenewHeader = "X-OpenBase-Live"

// mediaLinkTTL is how long a signed recording link works. The API hands out
// fresh links on every call, with the project's API key.
const mediaLinkTTL = time.Hour

// liveLink is a signed live-view link to one of the session's pages ("" for
// the active one) with scope: auth.LiveView only watches, auth.LiveAgent
// also sends input, auth.LivePerson also acts as the person in control.
func (a *API) liveLink(r store.Session, scope auth.LiveScope, page string) string {
	now := time.Now()
	q := url.Values{"live": {a.signer.LiveTokenUntil(r.ID, r.LinkEpoch, now.Add(liveLinkTTL).Unix(), now.Add(liveLinkMaxAge).Unix(), scope)}}
	if page != "" {
		q.Set("pageId", page)
	}
	return a.cfg.PublicURL + "/live/" + r.ID + "?" + q.Encode()
}

// renewedLive is a fresh token for an open live or embedded view: the same
// scope, valid for liveLinkTTL but never past the expiry the token was
// minted with, so renewing cannot stretch a short-lived token.
func (a *API) renewedLive(id string, access liveAccess) string {
	exp := min(time.Now().Add(liveLinkTTL).Unix(), access.until)
	return a.signer.LiveTokenUntil(id, access.epoch, exp, access.until, access.scope())
}

// liveSubprotocol is the WebSocket subprotocol the live and activity
// sockets answer with; a client sends its token as a second subprotocol,
// tokenSubprotocol followed by the token, to keep it out of the URL.
const (
	liveSubprotocol  = "openbase.live"
	tokenSubprotocol = "openbase.token."
)

// linkToken is the live or embed token of a request: the query parameter
// param, else the X-OpenBase-Embed-Token header, else a WebSocket
// subprotocol "openbase.token.TOKEN".
func linkToken(r *http.Request, param string) string {
	if t := r.URL.Query().Get(param); t != "" {
		return t
	}
	if t := r.Header.Get(embedHeader); t != "" {
		return t
	}
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(h, ",") {
			if t, ok := strings.CutPrefix(strings.TrimSpace(p), tokenSubprotocol); ok && t != "" {
				return t
			}
		}
	}
	return ""
}

// mediaQuery signs a recording link of the session.
func (a *API) mediaQuery(r store.Session) string {
	exp := time.Now().Add(mediaLinkTTL).Unix()
	return url.Values{"expires": {strconv.FormatInt(exp, 10)}, "token": {a.signer.MediaToken(r.ID, r.LinkEpoch, exp)}}.Encode()
}

// revokeLinks invalidates the session's live-view links, recording links and
// open handoffs, and closes the views they opened.
func (a *API) revokeLinks(w http.ResponseWriter, r *http.Request, p store.Project) error {
	epoch, err := a.db.RevokeLinks(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"revoked": true, "linkEpoch": epoch})
	return nil
}

// revokeProjectLinks ends every live-view, recording and handoff link issued
// so far for any of the project's sessions, for when links leaked.
func (a *API) revokeProjectLinks(w http.ResponseWriter, r *http.Request, p store.Project) error {
	epoch, err := a.db.RevokeProjectLinks(r.Context(), p.ID)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"revoked": true, "projectLinkEpoch": epoch})
	return nil
}
