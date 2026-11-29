// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// liveLinkTTL is how long a live-view link can open a view. A view already
// open stays open until it is closed, the session ends or the session's
// links are revoked.
const liveLinkTTL = 15 * time.Minute

// liveRenewHeader carries a fresh live token in a live view's page list.
const liveRenewHeader = "X-OpenBase-Live"

// mediaLinkTTL is how long a signed recording link works. The API hands out
// fresh links on every call, with the project's API key.
const mediaLinkTTL = time.Hour

// liveLink is a signed live-view link to one of the session's pages ("" for
// the active one). A control link may send input; a view link only watches.
func (a *API) liveLink(r store.Session, control bool, page string) string {
	q := url.Values{"live": {a.signer.LiveToken(r.ID, r.LinkEpoch, time.Now().Add(liveLinkTTL).Unix(), control)}}
	if page != "" {
		q.Set("pageId", page)
	}
	return a.cfg.PublicURL + "/live/" + r.ID + "?" + q.Encode()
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
