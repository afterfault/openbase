// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/tabref"
)

// Activity events of tab ownership and annotations.
const (
	EventTabOwner   = "tab.owner"
	EventAnnotation = "annotation.created"
)

// TabOwnerSettle is how long a transfer waits after it is stored before it
// returns: by then every gateway connection and running MCP call has seen
// it, so the previous owner's next command is refused. A decision uses
// owners read at most OwnerCacheFor ago, or by a read that took less than
// OwnerReadMax (slower reads are not used).
const TabOwnerSettle = max(gateway.OwnerCacheFor, gateway.OwnerReadMax) + 50*time.Millisecond

// Tab is an open tab of a session and its owner ("" for unowned).
type Tab struct {
	PageID  string     `json:"pageId"`
	URL     string     `json:"url"`
	Title   string     `json:"title"`
	Owner   string     `json:"owner,omitempty"`
	Private bool       `json:"private,omitempty"`
	By      string     `json:"by,omitempty"`
	Since   *time.Time `json:"since,omitempty"`
}

// ValidOwner reports whether owner names a principal: "human" or
// "agent:<label>" with a clean label.
func ValidOwner(owner string) bool {
	if owner == store.OwnerHuman {
		return true
	}
	label, ok := strings.CutPrefix(owner, "agent:")
	return ok && label != "" && gateway.Principal(label) == owner
}

// Tabs lists a running session's open tabs with their owners, and releases
// the ownership of tabs that have closed.
func (a *API) Tabs(ctx context.Context, rec store.Session) ([]Tab, error) {
	if rec.Status != store.Running {
		return nil, contract.ErrNotRunning
	}
	seen, err := a.db.TabOwners(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	info, err := a.service.Info(ctx, rec)
	if err != nil {
		return nil, err
	}
	live := make([]string, 0, len(info.Pages))
	for _, p := range info.Pages {
		live = append(live, p.ID)
	}
	owners, err := a.pruneTabs(ctx, rec.ID, seen, live)
	if err != nil {
		return nil, err
	}
	tabs := make([]Tab, 0, len(info.Pages))
	for _, p := range info.Pages {
		t := Tab{PageID: p.ID, URL: p.URL, Title: p.Title}
		if i := slices.IndexFunc(owners, func(o store.TabOwner) bool { return o.PageID == p.ID }); i >= 0 {
			o := owners[i]
			t.Owner, t.Private, t.By, t.Since = o.Owner, o.Private, o.By, &o.Since
		}
		tabs = append(tabs, t)
	}
	return tabs, nil
}

// pruneTabs releases the owned tabs not in live, announcing each, and
// returns the owned tabs left. seen is the owners read before live was
// taken: a tab claimed after that keeps its owner (store.PruneTabOwners).
func (a *API) pruneTabs(ctx context.Context, session string, seen []store.TabOwner, live []string) ([]store.TabOwner, error) {
	if !slices.ContainsFunc(seen, func(o store.TabOwner) bool { return !slices.Contains(live, o.PageID) }) {
		return seen, nil
	}
	gone, err := a.db.PruneTabOwners(ctx, session, seen, live)
	if err != nil {
		return nil, err
	}
	for _, o := range gone {
		a.Publish(session, EventTabOwner, map[string]any{"pageId": o.PageID, "owner": "", "previous": o.Owner, "via": "closed"})
	}
	return a.db.TabOwners(ctx, session)
}

// releaseClosed releases the owner of a tab a tab.closed event names, so
// ownership of a closed tab ends as it closes rather than at the next
// listing. Tabs closed where no event is seen are released by Tabs and
// TransferTab.
func (a *API) releaseClosed(session string, data []byte) {
	var v struct {
		PageID string `json:"pageId"`
	}
	if json.Unmarshal(data, &v) != nil || !wsrelay.TargetID(v.PageID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	owners, err := a.db.TabOwners(ctx, session)
	if err != nil || !slices.ContainsFunc(owners, func(o store.TabOwner) bool { return o.PageID == v.PageID }) {
		return
	}
	prev, _, changed, err := a.db.SetTabOwner(ctx, session, &store.TabTransfer{PageID: v.PageID, Via: "closed"}, nil)
	if err != nil {
		a.logger().Warn("closed tab's owner not released", "error", err.Error())
		return
	}
	if changed && prev != nil {
		a.Publish(session, EventTabOwner, map[string]any{"pageId": v.PageID, "owner": "", "previous": prev.Owner, "via": "closed"})
	}
}

// ErrTabNotOpen is a transfer of a tab the session does not have open.
var ErrTabNotOpen = problem{http.StatusNotFound, "no open tab of this session has that pageId; list them with GET /v1/x/sessions/{id}/tabs"}

// TransferTab gives a running session's tab to t.Owner ("" releases it).
// allow, when set, decides under the transfer's lock whether the caller may
// take the tab from its current owner, and mark the transfer Forced. A change is announced with tab.owner
// and returns once it is enforced everywhere (TabOwnerSettle).
func (a *API) TransferTab(ctx context.Context, rec store.Session, t store.TabTransfer, allow func(cur *store.TabOwner, t *store.TabTransfer) error) (*store.TabOwner, error) {
	if rec.Status != store.Running {
		return nil, contract.ErrNotRunning
	}
	if !wsrelay.TargetID(t.PageID) {
		return nil, bad("pageId is not a tab id")
	}
	if t.Owner != "" && !ValidOwner(t.Owner) {
		return nil, bad(`owner must be "human", "agent:<client name>", or "" to release the tab`)
	}
	if t.Owner == "" {
		t.Private = false
	}
	if t.Owner != "" {
		seen, err := a.db.TabOwners(ctx, rec.ID)
		if err != nil {
			return nil, err
		}
		info, err := a.service.Info(ctx, rec)
		if err != nil {
			return nil, err
		}
		live := make([]string, 0, len(info.Pages))
		for _, p := range info.Pages {
			live = append(live, p.ID)
		}
		if _, err := a.pruneTabs(ctx, rec.ID, seen, live); err != nil {
			return nil, err
		}
		if !slices.Contains(live, t.PageID) {
			return nil, ErrTabNotOpen
		}
	}
	prev, cur, changed, err := a.db.SetTabOwner(ctx, rec.ID, &t, allow)
	if errors.Is(err, store.ErrTabOwnerChanged) {
		now := "unowned"
		if cur != nil {
			now = "owned by " + cur.Owner
		}
		return cur, problem{http.StatusConflict, "tab_owner_changed: tab " + t.PageID + " is " + now + ", not what expect says; read the owners again"}
	}
	if err != nil {
		return cur, err
	}
	if changed {
		previous, owner := "", ""
		if prev != nil {
			previous = prev.Owner
		}
		if cur != nil {
			owner = cur.Owner
		}
		a.Publish(rec.ID, EventTabOwner, map[string]any{"pageId": t.PageID, "owner": owner, "previous": previous, "private": t.Private,
			"by": t.By, "via": t.Via, "forced": t.Forced})
		select {
		case <-ctx.Done():
		case <-time.After(TabOwnerSettle):
		}
	}
	return cur, nil
}

type ownerBody struct {
	Owner   string  `json:"owner"`
	Private bool    `json:"private"`
	Expect  *string `json:"expect"`
	By      string  `json:"by"`
}

func readOwner(r *http.Request) (ownerBody, error) {
	var v ownerBody
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return v, bad("could not read the request")
	}
	if len(strings.TrimSpace(string(raw))) == 0 || json.Unmarshal(raw, &v) != nil {
		return v, bad(`expected a JSON object with owner: "human", "agent:<client name>" or ""`)
	}
	if v.Owner != "" && !ValidOwner(v.Owner) {
		return v, bad(`owner must be "human", "agent:<client name>", or "" to release the tab`)
	}
	if v.Expect != nil && *v.Expect != "" && !ValidOwner(*v.Expect) {
		return v, bad(`expect must be an owner, or "" for an unowned tab`)
	}
	v.By = strings.TrimSpace(v.By)
	if utf8.RuneCountInString(v.By) > 64 || strings.ContainsAny(v.By, "\x00\r\n") {
		return v, bad("by must be at most 64 characters on one line")
	}
	return v, nil
}

func (a *API) keySession(r *http.Request, p store.Project) (store.Session, error) {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return store.Session{}, contract.ErrNotFound
	}
	return a.db.Get(r.Context(), p.ID, id)
}

// keyTabs lists the tabs and their owners: GET /v1/x/sessions/{id}/tabs.
func (a *API) keyTabs(w http.ResponseWriter, r *http.Request, p store.Project) error {
	rec, err := a.keySession(r, p)
	if err != nil {
		return err
	}
	tabs, err := a.Tabs(r.Context(), rec)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"tabs": tabs})
	return nil
}

// keyTabLog lists ownership changes: GET /v1/x/sessions/{id}/tabs/log.
func (a *API) keyTabLog(w http.ResponseWriter, r *http.Request, p store.Project) error {
	rec, err := a.keySession(r, p)
	if err != nil {
		return err
	}
	list, err := a.db.TabOwnerLog(r.Context(), rec.ID, 500)
	if err != nil {
		return err
	}
	if list == nil {
		list = []store.TabOwnerChange{}
	}
	write(w, 200, map[string]any{"changes": list})
	return nil
}

// keyTabOwner sets a tab's owner: POST /v1/x/sessions/{id}/tabs/{pageId}/owner.
// The API key holder may give any tab to anyone.
func (a *API) keyTabOwner(w http.ResponseWriter, r *http.Request, p store.Project) error {
	rec, err := a.keySession(r, p)
	if err != nil {
		return err
	}
	v, err := readOwner(r)
	if err != nil {
		return err
	}
	cur, err := a.TransferTab(r.Context(), rec, store.TabTransfer{PageID: r.PathValue("pageId"), Owner: v.Owner, Private: v.Private,
		Expect: v.Expect, By: orDefault(v.By, "api"), Via: "api"}, nil)
	if err != nil {
		return err
	}
	write(w, 200, ownerReply(r.PathValue("pageId"), cur))
	return nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func ownerReply(page string, cur *store.TabOwner) map[string]any {
	if cur == nil {
		return map[string]any{"pageId": page, "owner": ""}
	}
	return map[string]any{"pageId": page, "owner": cur.Owner, "private": cur.Private, "by": cur.By, "since": cur.Since}
}

// liveTabs lists the tabs and their owners for a viewer: GET /live/{id}/tabs.
// Tabs private to an agent are listed: the person watching sees every tab.
// The agent's own credentials (agentSide) see a private tab's id and owner
// only.
func (a *API) liveTabs(w http.ResponseWriter, r *http.Request) {
	if !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	rec, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	tabs, err := a.Tabs(r.Context(), rec)
	if err != nil {
		fail(w, err)
		return
	}
	ids := make([]string, 0, len(tabs))
	for _, t := range tabs {
		ids = append(ids, t.PageID)
	}
	hidden, err := a.hiddenTabs(r.Context(), rec, access, ids)
	if err != nil {
		fail(w, err)
		return
	}
	for i := range tabs {
		if hidden[tabs[i].PageID] {
			tabs[i].URL, tabs[i].Title = "", ""
		}
	}
	write(w, 200, map[string]any{"tabs": tabs})
}

// liveTabOwner lets a person with a control link take a tab, release it or
// give it to an agent: POST /live/{id}/tabs/{pageId}/owner. A person may
// take any tab.
func (a *API) liveTabOwner(w http.ResponseWriter, r *http.Request) {
	if !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	rec, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	if !access.input {
		fail(w, problem{http.StatusForbidden, "this link can only watch; a control link can take a tab"})
		return
	}
	if access.agentSide() {
		fail(w, problem{http.StatusForbidden, "this link is the agent's: it cannot change owners as the person; the agent uses the MCP tabs tool or the API"})
		return
	}
	v, err := readOwner(r)
	if err != nil {
		fail(w, err)
		return
	}
	by := orDefault(v.By, "viewer")
	if access.hand != nil && v.By == "" {
		by = "handoff"
	}
	page := r.PathValue("pageId")
	cur, err := a.TransferTab(r.Context(), rec, store.TabTransfer{PageID: page, Owner: v.Owner, Private: v.Private, Expect: v.Expect, By: by, Via: "live"}, nil)
	if err != nil {
		fail(w, err)
		return
	}
	write(w, 200, ownerReply(page, cur))
}

// humanInput decides whether a person's live-view input may reach a tab:
// not while an agent owns the tab, unless the person holds control of the
// whole session. It reads the owners at most every OwnerCacheFor.
//
// With agent set the input is the agent's own (liveAccess.agentSide): it
// is refused on any owned tab, and hidden reports a tab private to anyone.
// A tab's owner is its own, else that of the page that opened it
// (tabref.Pages.OwnerOf).
type humanInput struct {
	a       *API
	rec     store.Session
	page    string
	agent   bool
	mu      sync.Mutex
	read    time.Time
	refused string
	private string
}

// hidden is why the agent's own credential may not watch the tab ("" when
// it may, and always for a person).
func (h *humanInput) hidden(ctx context.Context) string {
	if !h.agent {
		return ""
	}
	h.refusal(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.private
}

func (h *humanInput) refusal(ctx context.Context) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Since(h.read) < gateway.OwnerCacheFor {
		return h.refused
	}
	at := time.Now()
	h.refused, h.private = "", ""
	ctx, cancel := context.WithTimeout(ctx, gateway.OwnerReadMax)
	defer cancel()
	const unread = "tab_owner_unknown: could not check who owns this tab; try again"
	owners, err := h.a.db.TabOwners(ctx, h.rec.ID)
	if err == nil && len(owners) > 0 {
		var pages tabref.Pages
		if pages, err = h.a.Pages(ctx, h.rec); err == nil {
			h.refused, h.private, err = liveTabAccess(OwnerMap(owners), pages, h.page, h.agent, func() (bool, error) {
				c, err := h.a.db.Control(ctx, h.rec.ID)
				return c.Holder == store.HolderHuman, err
			})
		}
	}
	if err != nil || time.Since(at) >= gateway.OwnerReadMax {
		// Unread, or too slow to be sure it is newer than a transfer that
		// has returned.
		h.refused, h.private = unread, unread
	}
	h.read = at
	return h.refused
}

// liveTabAccess decides the live view's access to page while tabs are
// owned: refused is why input may not reach it, private why the agent's own
// credential may not watch it ("" when it may). agent is the agent's own
// credential; personHolds reads whether a person holds the session's
// control.
func liveTabAccess(owners map[string]tabref.Owner, pages tabref.Pages, page string, agent bool, personHolds func() (bool, error)) (refused, private string, err error) {
	if len(owners) == 0 {
		return "", "", nil
	}
	ref := pages.Lookup(page)
	if ref.Kind() == tabref.Unknown {
		why := "tab_owner_unknown_target: " + page + " is not an open tab of this session"
		return why, why, nil
	}
	o, via, owned := pages.OwnerOf(owners, ref)
	from := ""
	if via != "" {
		from = " (it was opened from tab " + via + ")"
	}
	if agent {
		if owned {
			refused = "tab_owned_by_other: " + o.Owner + " owns this tab" + from + ", and this link is the agent's; the agent drives its own tabs"
			if o.Private {
				private = "tab_private: this tab is private to " + o.Owner + from
			}
			return refused, private, nil
		}
		if linked, x, ok := pages.Linked(owners, ref, ""); ok {
			refused = "tab_linked: this tab and tab " + linked + ", which " + x.Owner + " owns, are linked by window.opener, and this link is the agent's"
		}
		return refused, "", nil
	}
	if !owned || o.Owner == store.OwnerHuman {
		return "", "", nil
	}
	holds, err := personHolds()
	if err != nil {
		return "", "", err
	}
	if !holds {
		refused = "tab_owned_by_other: " + o.Owner + " owns this tab" + from + "; take it first"
	}
	return refused, "", nil
}

// OwnerMap is a session's tab owners by page target id.
func OwnerMap(list []store.TabOwner) map[string]tabref.Owner {
	m := make(map[string]tabref.Owner, len(list))
	for _, o := range list {
		m[o.PageID] = tabref.Owner{Owner: o.Owner, Private: o.Private}
	}
	return m
}

// Pages reads the page targets of a running session's browser and the page
// that opened each (gateway.PageOpeners): the only list a tab id is checked
// against.
func (a *API) Pages(ctx context.Context, rec store.Session) (tabref.Pages, error) {
	read := a.pageOpeners
	if read == nil {
		read = func(ctx context.Context, rec store.Session) (map[string]string, error) {
			return gateway.PageOpeners(ctx, rec.AgentURL, a.signer.AgentToken(rec.ID))
		}
	}
	m, err := read(ctx, rec)
	if err != nil {
		return tabref.Pages{}, err
	}
	return tabref.Listed(m), nil
}

type annotateBody struct {
	PageID string  `json:"pageId"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	Note   string  `json:"note"`
	By     string  `json:"by"`
}

// AnnotationOut is an annotation as the API returns it.
type AnnotationOut struct {
	store.Annotation
	CropURL string `json:"cropUrl,omitempty"`
}

// AnnotationsOut adds crop links to stored annotations.
func (a *API) AnnotationsOut(list []store.Annotation) []AnnotationOut {
	out := make([]AnnotationOut, 0, len(list))
	for _, n := range list {
		var d struct {
			Crop string `json:"crop"`
		}
		_ = json.Unmarshal(n.Data, &d)
		o := AnnotationOut{Annotation: n}
		if d.Crop != "" {
			o.CropURL = a.ArtifactURL(d.Crop)
		}
		out = append(out, o)
	}
	return out
}

// liveAnnotate inspects what a person pointed at in a tab and keeps it for
// the agent: POST /live/{id}/annotations with pageId, x and y (a point) or
// also width and height (a box), in the page's CSS pixels, and a note.
func (a *API) liveAnnotate(w http.ResponseWriter, r *http.Request) {
	if !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	rec, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	if !access.input {
		fail(w, problem{http.StatusForbidden, "this link can only watch; a control link can point things out"})
		return
	}
	if access.agentSide() {
		fail(w, problem{http.StatusForbidden, "this link is the agent's: only a person's control link can point things out"})
		return
	}
	var v annotateBody
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil || json.Unmarshal(raw, &v) != nil {
		fail(w, bad("expected a JSON object with pageId, x, y and an optional width, height and note"))
		return
	}
	if !wsrelay.TargetID(v.PageID) {
		fail(w, bad("pageId is required"))
		return
	}
	if (v.Width > 0) != (v.Height > 0) {
		fail(w, bad("a box needs both width and height"))
		return
	}
	by := browser.CleanText(v.By, 64, false)
	if by == "" {
		by = "viewer"
	}
	ann, err := a.Annotate(r.Context(), rec, v.PageID, browser.InspectRequest{X: v.X, Y: v.Y, W: v.Width, H: v.Height}, v.Note, by)
	if err != nil {
		fail(w, err)
		return
	}
	write(w, 201, a.AnnotationsOut([]store.Annotation{ann})[0])
}

// Annotate inspects what a person pointed at in a tab (a point, or a box
// with W and H, in the page's CSS pixels) and keeps it, with their note,
// for the agent: its annotations list and the note on its next call.
func (a *API) Annotate(ctx context.Context, rec store.Session, page string, at browser.InspectRequest, note, by string) (store.Annotation, error) {
	note = browser.CleanText(note, 2000, true)
	endpoint, token, err := a.PageSocket(rec, page)
	if err != nil {
		return store.Annotation{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	insp, png, err := browser.Inspect(ctx, endpoint, token, at)
	if err != nil {
		return store.Annotation{}, problem{http.StatusUnprocessableEntity, "could not inspect that point: " + err.Error()}
	}
	data := map[string]any{"note": note, "element": insp}
	if png != nil {
		id := uuid.NewString()
		if err := a.blobs.Put(keys.ForProject(ctx, rec.ProjectID), id, bytes.NewReader(png)); err == nil {
			if _, err := a.db.CreateArtifact(ctx, store.Artifact{ID: id, ProjectID: rec.ProjectID, SessionID: rec.ID, Kind: "screenshot",
				Name: "annotation.png", ContentType: "image/png", Size: int64(len(png))}); err == nil {
				data["crop"] = id
			} else {
				_ = a.blobs.Remove(context.WithoutCancel(ctx), id)
			}
		}
	}
	rawData, _ := json.Marshal(data)
	ann, err := a.db.AddAnnotation(ctx, rec.ID, store.Annotation{PageID: page, By: by, Data: rawData})
	if err != nil {
		return ann, err
	}
	event := map[string]any{"id": ann.ID, "pageId": page, "by": by, "note": note, "ref": insp.Ref, "role": insp.Role, "name": insp.Name, "path": insp.Path}
	if a.privateTab(ctx, rec, page) {
		// The session's event stream is shared: what a private tab shows
		// stays out of it (the annotations list filters it per caller).
		event = map[string]any{"id": ann.ID, "pageId": page, "by": by, "note": "", "ref": "", "path": "", "private": true}
	}
	a.Publish(rec.ID, EventAnnotation, event)
	return ann, nil
}

// keyAnnotations lists annotations after a cursor:
// GET /v1/x/sessions/{id}/annotations?after=<id>.
func (a *API) keyAnnotations(w http.ResponseWriter, r *http.Request, p store.Project) error {
	rec, err := a.keySession(r, p)
	if err != nil {
		return err
	}
	var after int64
	if s := r.URL.Query().Get("after"); s != "" {
		if after, err = strconv.ParseInt(s, 10, 64); err != nil || after < 0 {
			return bad("after must be an annotation id")
		}
	}
	list, err := a.db.Annotations(r.Context(), rec.ID, after, 100)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"annotations": a.AnnotationsOut(list)})
	return nil
}

func (a *API) tabRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/sessions/{id}/tabs":                 a.keyTabs,
		"GET /v1/x/sessions/{id}/tabs/log":             a.keyTabLog,
		"POST /v1/x/sessions/{id}/tabs/{pageId}/owner": a.keyTabOwner,
		"GET /v1/x/sessions/{id}/annotations":          a.keyAnnotations,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	m.HandleFunc("GET /live/{id}/tabs", a.liveTabs)
	m.HandleFunc("POST /live/{id}/tabs/{pageId}/owner", a.liveTabOwner)
	m.HandleFunc("POST /live/{id}/annotations", a.liveAnnotate)
	for _, p := range []string{"/live/{id}/tabs", "/live/{id}/tabs/{pageId}/owner", "/live/{id}/annotations"} {
		m.HandleFunc("OPTIONS "+p, a.preflight)
	}
}

// hiddenTabs is the tabs, of ids, whose URL and title the credential may
// not see: for the agent's own credentials (agentSide), those private to
// anyone, by their own owner or the one of the page that opened them. An id
// that is not an open page is hidden too.
func (a *API) hiddenTabs(ctx context.Context, rec store.Session, access liveAccess, ids []string) (map[string]bool, error) {
	if !access.agentSide() {
		return nil, nil
	}
	owners, err := a.db.TabOwners(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(owners, func(o store.TabOwner) bool { return o.Private }) {
		return nil, nil
	}
	pages, err := a.Pages(ctx, rec)
	if err != nil {
		return nil, err
	}
	om := OwnerMap(owners)
	hidden := map[string]bool{}
	for _, id := range ids {
		ref := pages.Lookup(id)
		o, _, owned := pages.OwnerOf(om, ref)
		if ref.Kind() == tabref.Unknown || owned && o.Private {
			hidden[id] = true
		}
	}
	return hidden, nil
}

// privateTab reports whether page is private to anyone, by its own owner
// or the one of the page that opened it; true when that can't be read.
func (a *API) privateTab(ctx context.Context, rec store.Session, page string) bool {
	owners, err := a.db.TabOwners(ctx, rec.ID)
	if err != nil {
		return true
	}
	if !slices.ContainsFunc(owners, func(o store.TabOwner) bool { return o.Private }) {
		return false
	}
	pages, err := a.Pages(ctx, rec)
	if err != nil {
		return true
	}
	o, _, owned := pages.OwnerOf(OwnerMap(owners), pages.Lookup(page))
	return owned && o.Private
}
