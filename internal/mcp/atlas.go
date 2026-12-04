// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/atlas"
	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/store"
)

// Site atlas. Each run on an origin leaves structure the next run can use:
// the affordances its pages offer (search box, login form, pagination,
// filters) with durable locators, the endpoints its pages call, the rate
// limits and blocks it showed, and compiled micro-skills registered for it.
// navigate to a known origin adds a short note of what the site offers;
// site_atlas lists it all. Page content is untrusted: package atlas keeps
// structure only, never text, values, header values or anything that looks
// like a secret or personal data. Strict-privacy and stealth sessions record
// nothing, and local mode has no atlas.

// atlasDetectJS reports the affordances on the page as attribute values
// only (no text), and whether the focused element is inside each one.
const atlasDetectJS = `(() => {
  const vis = e => !!e && !!(e.offsetWidth || e.offsetHeight || e.getClientRects().length);
  const P = e => e ? {tag: e.tagName.toLowerCase(), id: e.id || "", name: e.getAttribute("name") || "", type: (e.getAttribute("type") || "").toLowerCase(), role: e.getAttribute("role") || "", ac: e.getAttribute("autocomplete") || "", rel: e.getAttribute("rel") || ""} : null;
  const act = document.activeElement;
  const inside = c => !!(act && c && act !== document.body && (c === act || c.contains(act)));
  const first = (sel, scope) => Array.from((scope || document).querySelectorAll(sel)).find(vis);
  const formOf = e => e && (e.form || e.closest("form"));
  const action = f => { try { return f.getAttribute("action") ? new URL(f.getAttribute("action"), location.href).pathname : location.pathname; } catch (e) { return ""; } };
  const method = f => (f.getAttribute("method") || "get");
  const out = [];
  const s = first('input[type=search],[role=searchbox],form[role=search] input:not([type=hidden]):not([type=submit]):not([type=password]),search input:not([type=hidden]):not([type=submit]):not([type=password]),input[name=q],input[name=query],input[name=search],input[name=s]');
  if (s) { const f = formOf(s); out.push({type: "search", el: P(s), parts: f ? {form: P(f)} : {}, action: f ? action(f) : "", method: f ? method(f) : "", active: inside(s) || inside(f)}); }
  const pw = first("input[type=password]");
  if (pw) {
    const f = formOf(pw); const scope = f || document;
    const user = first('input[type=email],input[autocomplete=username],input[autocomplete=email],input[type=text],input:not([type])', scope);
    const submit = first('button[type=submit],input[type=submit],button:not([type])', scope);
    out.push({type: "login", el: P(f || pw), parts: {user: P(user), password: P(pw), submit: P(submit), form: P(f)}, action: f ? action(f) : "", method: f ? method(f) : "", active: inside(f || pw)});
  }
  const next = first("a[rel~=next]");
  if (next) out.push({type: "pagination", el: P(next), parts: {}, active: false});
  for (const f of Array.from(document.forms).filter(vis).slice(0, 5)) {
    if (f.querySelector("input[type=password]")) continue;
    const parts = {};
    for (const c of Array.from(f.querySelectorAll("select,input[type=checkbox],input[type=radio]")).filter(vis)) {
      const n = c.getAttribute("name");
      if (n && !(n in parts) && Object.keys(parts).length < 8) parts[n] = P(c);
    }
    if (Object.keys(parts).length) out.push({type: "filter", el: P(f), parts, action: action(f), method: method(f), active: inside(f)});
  }
  return out;
})()`

// atlasTools are the tools that drive the browser through an affordance, so
// a page load they cause through one confirms it.
var atlasActing = map[string]bool{"type": true, "fill": true, "press": true, "click": true, "select_option": true}

// atlasOn reports whether this call's session may teach the atlas.
func (k *call) atlasOn(ctx context.Context, r store.Session) bool {
	return k.s.local == nil && r.Observe.Stealth == nil && !k.strict(ctx)
}

// atlasLoadGap returns the time since this session last loaded a page of
// origin and records now as its last load.
func (s *Server) atlasLoadGap(session, origin string) time.Duration {
	if origin == "" {
		return 0
	}
	key := session + " " + origin
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.atlasLast == nil || len(s.atlasLast) > 10000 {
		s.atlasLast = map[string]time.Time{}
	}
	last, ok := s.atlasLast[key]
	s.atlasLast[key] = now
	if !ok {
		return 0
	}
	return now.Sub(last)
}

// atlasFirstNote reports whether the MCP connection has not had the note
// for origin yet, and marks it had.
func (s *Server) atlasFirstNote(conn, origin string) bool {
	key := conn + " " + origin
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.atlasNoted == nil || len(s.atlasNoted) > 10000 {
		s.atlasNoted = map[string]bool{}
	}
	if s.atlasNoted[key] {
		return false
	}
	s.atlasNoted[key] = true
	return true
}

// atlasLearn reads what the page and its traffic since seq show about the
// site, and stores it in the background. j is the load's verdict when the
// call loaded a document; gap the time since the session's previous load of
// the site (navigate only).
func (k *call) atlasLearn(ctx context.Context, r store.Session, b *browser.Browser, tab string, seq int64, j judged, gap time.Duration) {
	if !k.atlasOn(ctx, r) {
		return
	}
	tabID, _, pageURL, _ := b.Page(ctx, tab)
	if j.has {
		pageURL = j.doc.URL
	}
	origin, ok := atlas.Origin(pageURL)
	if !ok {
		return
	}
	u, _ := url.Parse(pageURL)
	var writes []store.AtlasWrite
	var misses []atlas.Found
	session := r.ID

	// A block or rate limit: remember how the site behaved and the pace
	// that led to it.
	if j.has && (j.limited || j.verdict == browser.VerdictRateLimited || j.verdict == browser.VerdictChallenge || j.doc.Status == 403) {
		status := "429"
		switch {
		case j.verdict == browser.VerdictChallenge:
			status = "challenge"
		case !j.limited && j.doc.Status == 403:
			status = "403"
		}
		retry := j.retryAfter
		if retry == "" {
			retry = j.doc.Header("Retry-After")
		}
		secs, _ := strconv.Atoi(strings.TrimSpace(retry))
		writes = append(writes, store.AtlasWrite{Origin: origin, Kind: atlas.KindLimit, Key: status,
			Data: atlasLimitMerge{status: status, retry: secs, gap: gap.Milliseconds()}, Source: atlas.SourceObserved, SessionID: session, Confidence: 0.6})
	}
	pageOK := !j.has || (j.verdict == browser.VerdictOK && j.doc.Status >= 200 && j.doc.Status <= 299)
	var found []atlas.Found
	if pageOK {
		dctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		raw, err := b.Evaluate(dctx, tab, atlasDetectJS)
		cancel()
		if err == nil && len(raw) < 64<<10 {
			_ = json.Unmarshal(raw, &found)
		}
		if len(found) > 12 {
			found = found[:12]
		}
		for _, f := range found {
			key, a, ok := f.Affordance(u.EscapedPath())
			if !ok {
				continue
			}
			conf := 0.5
			src := atlas.SourceObserved
			if a.Confirmed == atlas.SourceUsed {
				conf, src = 0.8, atlas.SourceUsed
			}
			writes = append(writes, store.AtlasWrite{Origin: origin, Kind: atlas.KindAffordance, Key: key, Data: a, Source: src, SessionID: session, Confidence: conf})
		}
		if j.has {
			misses = found
		}
	}
	// Requests to the page's own origin since the call started: XHR and
	// fetch answering JSON, and page loads with a query string, that
	// succeeded.
	var docs []browser.Request
	reqs, _ := b.Requests(browser.NetworkFilter{After: seq, Tab: tabID})
	bodies := 0
	endpoints := 0
	// Shapes already known, so a body is read once per endpoint.
	shaped := map[string]bool{}
	if len(reqs) > 0 {
		sctx, cancel := context.WithTimeout(ctx, time.Second)
		if known, err := k.s.d.DB.SiteAtlas(sctx, k.c.project.ID, origin, atlas.KindEndpoint); err == nil {
			for _, e := range known {
				var p atlas.Endpoint
				if !e.Shared && json.Unmarshal(e.Data, &p) == nil && p.Shape != "" {
					shaped[e.Key] = true
				}
			}
		}
		cancel()
	}
	for _, q := range reqs {
		o, ok := atlas.Origin(q.URL)
		if !ok || o != origin {
			continue
		}
		typ := strings.ToLower(q.Type)
		if typ == "document" && q.Status >= 200 && q.Status < 400 {
			docs = append(docs, q) // a redirect after a form post counts
		}
		if q.Status < 200 || q.Status > 299 || endpoints == 12 {
			continue
		}
		qu, err := url.Parse(q.URL)
		if err != nil {
			continue
		}
		isJSON := strings.Contains(strings.ToLower(q.MimeType), "json")
		api := (typ == "xhr" || typ == "fetch") && isJSON
		if !api && (typ != "document" || qu.RawQuery == "") {
			continue
		}
		e, ok := atlas.NewEndpoint(q.Method, q.URL, q.Status, q.MimeType, q.ReqHeaders)
		if !ok {
			continue
		}
		if isJSON && bodies < 2 && q.Bytes <= 256<<10 && !shaped[e.Key()] {
			bodies++
			bctx, cancel := context.WithTimeout(ctx, time.Second)
			if body, ok := b.ResponseBody(bctx, tabID, q.ID, 256<<10); ok {
				e.Shape, _ = atlas.Shape(body)
			}
			cancel()
		}
		endpoints++
		writes = append(writes, store.AtlasWrite{Origin: origin, Kind: atlas.KindEndpoint, Key: e.Key(), Data: atlasEndpointMerge{e}, Source: atlas.SourceObserved, SessionID: session, Confidence: 0.6})
	}
	// An action that loaded its form's action page went through the form.
	usedVia := atlasActing[k.tool] && len(docs) > 0
	if len(writes) == 0 && !usedVia && len(misses) == 0 {
		return
	}
	project := k.c.project.ID
	page, _ := atlas.PathTemplate(u.EscapedPath())
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		db := k.s.d.DB
		for _, w := range writes {
			switch d := w.Data.(type) {
			case atlasLimitMerge:
				var l atlas.Limit
				if old, err := db.AtlasEntryFor(ctx, project, w.Origin, w.Kind, w.Key); err == nil {
					_ = json.Unmarshal(old.Data, &l)
				}
				l.Status = d.status
				w.Data = l.Merge(d.retry, d.gap)
			case atlasEndpointMerge:
				e := d.Endpoint
				if old, err := db.AtlasEntryFor(ctx, project, w.Origin, w.Kind, w.Key); err == nil {
					var o atlas.Endpoint
					if json.Unmarshal(old.Data, &o) == nil {
						e.Samples = min(o.Samples+1, 1000000)
						if e.Shape == "" {
							e.Shape = o.Shape
						}
					}
				}
				w.Data = e
			}
			if err := db.RecordAtlas(ctx, project, w); err != nil {
				k.s.log.Warn("could not record a site atlas entry", "kind", w.Kind, "error", err.Error())
			}
		}
		known, err := db.SiteAtlas(ctx, project, origin, atlas.KindAffordance)
		if err != nil {
			return
		}
		seen := map[string]bool{}
		for _, w := range writes {
			seen[w.Kind+" "+w.Key] = true
		}
		for _, e := range known {
			if e.Shared {
				continue
			}
			var a atlas.Affordance
			if json.Unmarshal(e.Data, &a) != nil {
				continue
			}
			// Learned on this page and gone from it on a full load: less sure.
			if misses != nil && a.Page == page && !seen[e.Kind+" "+e.Key] && a.Type != "pagination" {
				_ = db.MissAtlas(ctx, project, origin, e.Kind, e.Key)
			}
			// Loaded the form's action page: the agent used this form.
			if usedVia && a.Action != "" && a.Confirmed != atlas.SourceUsed {
				for _, d := range docs {
					du, err := url.Parse(d.URL)
					if err != nil {
						continue
					}
					dp, _ := atlas.PathTemplate(du.EscapedPath())
					if dp == a.Action && (a.Method == "" || strings.EqualFold(a.Method, d.Method)) {
						a.Confirmed = atlas.SourceUsed
						_ = db.RecordAtlas(ctx, project, store.AtlasWrite{Origin: origin, Kind: e.Kind, Key: e.Key, Data: a, Source: atlas.SourceUsed, SessionID: session, Confidence: 0.8})
						break
					}
				}
			}
		}
	}()
}

type atlasLimitMerge struct {
	status string
	retry  int
	gap    int64
}

type atlasEndpointMerge struct{ atlas.Endpoint }

// atlasNote is the few lines navigate adds the first time an MCP connection
// reaches an origin the atlas knows: what the site offers, or "".
func (k *call) atlasNote(ctx context.Context, rawURL string) string {
	if k.s.local != nil {
		return ""
	}
	origin, ok := atlas.Origin(rawURL)
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	entries, err := k.s.d.DB.SiteAtlas(ctx, k.c.project.ID, origin, "")
	if err != nil || len(entries) == 0 || !k.s.atlasFirstNote(k.c.id, origin) {
		return ""
	}
	lines := atlasSummary(entries, 4)
	if len(lines) == 0 {
		return ""
	}
	return "site atlas for " + origin + " (learned by this project's agents; site_atlas lists all):\n" + strings.Join(lines, "\n")
}

// atlasSummary condenses entries into at most n lines: skills, search,
// login, endpoints, pacing, pagination, filters.
func atlasSummary(entries []store.AtlasEntry, n int) []string {
	var skills, endpoints []string
	aff := map[string]atlas.Affordance{}
	var limit *atlas.Limit
	for _, e := range entries {
		switch e.Kind {
		case atlas.KindSkill:
			var s atlas.Skill
			if json.Unmarshal(e.Data, &s) == nil {
				skills = append(skills, fmt.Sprintf("%s v%d", s.Name, s.Version))
			}
		case atlas.KindAffordance:
			var a atlas.Affordance
			if json.Unmarshal(e.Data, &a) == nil {
				if _, ok := aff[a.Type]; !ok {
					aff[a.Type] = a
				}
			}
		case atlas.KindEndpoint:
			var p atlas.Endpoint
			if json.Unmarshal(e.Data, &p) == nil {
				endpoints = append(endpoints, endpointLabel(p))
			}
		case atlas.KindLimit:
			var l atlas.Limit
			if json.Unmarshal(e.Data, &l) == nil && (limit == nil || l.SafePaceMs > limit.SafePaceMs) {
				limit = &l
			}
		}
	}
	var out []string
	if len(skills) > 0 {
		out = append(out, "- skills: "+strings.Join(skills, ", ")+" (compiled; site_atlas kind=skill)")
	}
	if a, ok := aff["search"]; ok {
		s := "- search: type into " + a.Locator
		if a.Action != "" {
			s += " (form " + strings.ToUpper(orDefault(a.Method, "GET")) + " " + a.Action + ")"
		}
		out = append(out, s+confirmed(a))
	}
	if a, ok := aff["login"]; ok {
		s := "- login:"
		for _, p := range []string{"user", "password", "submit"} {
			if l := a.Parts[p]; l != "" {
				s += " " + p + " " + l + ","
			}
		}
		out = append(out, strings.TrimSuffix(s, ",")+confirmed(a))
	}
	if len(endpoints) > 0 {
		s := "- endpoints: " + strings.Join(endpoints[:min(3, len(endpoints))], ", ")
		if len(endpoints) > 3 {
			s += fmt.Sprintf(" +%d more", len(endpoints)-3)
		}
		out = append(out, s)
	}
	if limit != nil {
		out = append(out, fmt.Sprintf("- pacing: %s seen %dx; keep %s between page loads", limitLabel(limit.Status), limit.Count, time.Duration(limit.SafePaceMs)*time.Millisecond))
	}
	if a, ok := aff["pagination"]; ok {
		out = append(out, "- pagination: next page "+a.Locator)
	}
	if a, ok := aff["filter"]; ok {
		names := make([]string, 0, len(a.Parts))
		for name := range a.Parts {
			names = append(names, name)
		}
		sort.Strings(names)
		out = append(out, "- filters: "+strings.Join(names, ", ")+" in "+a.Locator)
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func confirmed(a atlas.Affordance) string {
	if a.Confirmed == atlas.SourceUsed {
		return "; used before"
	}
	return ""
}

func limitLabel(status string) string {
	switch status {
	case "challenge":
		return "bot check"
	case "403":
		return "HTTP 403"
	}
	return "HTTP 429"
}

func endpointLabel(p atlas.Endpoint) string {
	s := p.Method + " " + p.Path
	if len(p.Query) > 0 {
		s += "?" + strings.Join(p.Query, "&")
	}
	switch {
	case strings.Contains(p.Mime, "json"):
		s += " (json"
	case p.Mime != "":
		s += " (" + strings.TrimPrefix(p.Mime, "text/")
	default:
		s += " ("
	}
	if p.Auth != "" && p.Auth != "none" {
		s += ", " + p.Auth
	}
	return strings.Replace(s+")", " ()", "", 1)
}

type siteAtlasIn struct {
	URL    string `json:"url,omitempty" jsonschema:"a URL on the site; its origin is looked up"`
	Origin string `json:"origin,omitempty" jsonschema:"scheme://host[:port]; default: the current session's page"`
	Kind   string `json:"kind,omitempty" jsonschema:"affordance, endpoint, limit or skill; default all"`
}

func (s *Server) atlasTools() {
	add(s, &sdk.Tool{Name: "site_atlas", Description: "What this project's agents learned about a site: affordances (search box, login form, pagination, filters) with locators to use directly, endpoints its pages call (method, path template, auth kind), rate limits and the pace to keep, and compiled skills. Each entry says how it was confirmed, its confidence and when it was last verified. Give url or origin; default is the current page.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in siteAtlasIn) (result, error) {
			if s.local != nil {
				return result{text: "the site atlas is kept by an OpenBase server per project; local mode has none"}, nil
			}
			if in.Kind != "" && !atlas.ValidKind(in.Kind) {
				return result{}, fmt.Errorf("kind must be affordance, endpoint, limit or skill")
			}
			raw := in.Origin
			if raw == "" {
				raw = in.URL
			}
			if raw == "" {
				s.mu.Lock()
				raw = s.urls[k.c.session]
				s.mu.Unlock()
			}
			if raw == "" {
				return result{}, fmt.Errorf("give url or origin")
			}
			origin, ok := atlas.Origin(raw)
			if !ok {
				return result{}, fmt.Errorf("%q is not an http or https URL", raw)
			}
			entries, err := s.d.DB.SiteAtlas(ctx, k.c.project.ID, origin, in.Kind)
			if err != nil {
				return result{}, err
			}
			return result{text: atlasListing(origin, entries, time.Now())}, nil
		})
}

// atlasListing is site_atlas's answer: one line per entry with its
// structure, provenance, confidence and age.
func atlasListing(origin string, entries []store.AtlasEntry, now time.Time) string {
	if len(entries) == 0 {
		return "the site atlas knows nothing about " + origin + " yet; it learns as this project's agents use the site"
	}
	var sb strings.Builder
	sb.WriteString("site atlas for " + origin + ":")
	kind := ""
	for i, e := range entries {
		if i == 60 {
			fmt.Fprintf(&sb, "\n… %d more (narrow with kind)", len(entries)-60)
			break
		}
		if e.Kind != kind {
			kind = e.Kind
			sb.WriteString("\n" + kind + "s:")
		}
		sb.WriteString("\n- " + atlasLine(e))
		src := e.Source
		if e.Shared {
			src += ", shared by another project"
		}
		fmt.Fprintf(&sb, " [%s, confidence %.2f, seen %dx, verified %s ago, expires in %s]", src, e.Confidence, e.Hits,
			roundAge(now.Sub(e.VerifiedAt)), roundAge(e.ExpiresAt.Sub(now)))
	}
	return sb.String()
}

func roundAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d"
}

func atlasLine(e store.AtlasEntry) string {
	switch e.Kind {
	case atlas.KindAffordance:
		var a atlas.Affordance
		if json.Unmarshal(e.Data, &a) != nil {
			return e.Key
		}
		s := a.Type + ": " + a.Locator
		names := make([]string, 0, len(a.Parts))
		for n := range a.Parts {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			s += "; " + n + " " + a.Parts[n]
		}
		if a.Action != "" {
			s += "; submits " + orDefault(a.Method, "GET") + " " + a.Action
		}
		return s + "; on " + a.Page + "; " + a.Confirmed
	case atlas.KindEndpoint:
		var p atlas.Endpoint
		if json.Unmarshal(e.Data, &p) != nil {
			return e.Key
		}
		s := endpointLabel(p) + fmt.Sprintf(" HTTP %d, auth %s", p.Status, p.Auth)
		if p.Shape != "" {
			s += ", shape " + p.Shape
		}
		return s
	case atlas.KindLimit:
		var l atlas.Limit
		if json.Unmarshal(e.Data, &l) != nil {
			return e.Key
		}
		s := fmt.Sprintf("%s seen %dx", limitLabel(l.Status), l.Count)
		if l.RetryAfterSec > 0 {
			s += fmt.Sprintf(", Retry-After up to %ds", l.RetryAfterSec)
		}
		if l.GapMs > 0 {
			s += fmt.Sprintf(", after a %s gap", (time.Duration(l.GapMs) * time.Millisecond).Round(10*time.Millisecond))
		}
		return s + fmt.Sprintf("; keep %s between page loads", time.Duration(l.SafePaceMs)*time.Millisecond)
	case atlas.KindSkill:
		var sk atlas.Skill
		if json.Unmarshal(e.Data, &sk) != nil {
			return e.Key
		}
		s := fmt.Sprintf("%s v%d ref %s", sk.Name, sk.Version, sk.Ref)
		if len(sk.Params) > 0 {
			s += " params " + strings.Join(sk.Params, ",")
		}
		return s
	}
	return e.Key
}
