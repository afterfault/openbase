// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/atlas"
	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/store"
)

type downloadsIn struct {
	Read      string `json:"read,omitempty" jsonschema:"id of a download to return as text (a text file of at most 64 KB); default list the session's downloads"`
	SessionID string `json:"sessionId,omitempty" jsonschema:"session id; default the current session"`
}

// downloadReadMax is the largest download downloads read= returns.
const downloadReadMax = 64 << 10

// findDownload is the download of the session's list with that id; a
// download of another session is not in the list, so it is not found.
func findDownload(list []store.Download, id string) (store.Download, error) {
	for _, d := range list {
		if d.ID == id {
			return d, nil
		}
	}
	return store.Download{}, fmt.Errorf("this session has no download %q; call downloads to list them", id)
}

// downloadText reads a download as text: at most downloadReadMax bytes of
// UTF-8 with no NUL byte. Any other file is refused, since its bytes would
// reach the agent as noise.
func downloadText(d store.Download, r io.Reader) (result, error) {
	body, err := io.ReadAll(io.LimitReader(r, downloadReadMax+1))
	if err != nil {
		return result{}, err
	}
	if len(body) > downloadReadMax {
		return result{}, fmt.Errorf("%s is more than %d bytes; read returns smaller files only", d.ID, downloadReadMax)
	}
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return result{}, fmt.Errorf("%s (%q, %s) is not a text file; read returns text files only", d.ID, d.Filename, d.MimeType)
	}
	return result{text: fmt.Sprintf("%s %q %s %d bytes:\n%s", d.ID, d.Filename, d.MimeType, len(body), body)}, nil
}

type navigateIn struct {
	URL       string `json:"url" jsonschema:"URL to open, or back, forward or reload"`
	Observe   string `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string `json:"sessionId,omitempty" jsonschema:"default the current session"`
	Tab       string `json:"tab,omitempty" jsonschema:"tab id like t2; default the active tab"`
	TimeoutMs int    `json:"timeoutMs,omitempty" jsonschema:"load timeout (default 30000)"`
	NoRetry   bool   `json:"noRetry,omitempty" jsonschema:"do not load again when the site answers 429 or 503 (by default up to 3 loads within 20 s, honouring Retry-After)"`
}

type snapshotIn struct {
	SessionID   string `json:"sessionId,omitempty"`
	Tab         string `json:"tab,omitempty"`
	Ref         string `json:"ref,omitempty" jsonschema:"only this element's subtree"`
	Selector    string `json:"selector,omitempty" jsonschema:"only the subtree of the first element matching this CSS selector, like main or #content"`
	Interactive bool   `json:"interactive,omitempty" jsonschema:"only interactive elements and headings (smaller)"`
	Compact     *bool  `json:"compact,omitempty" jsonschema:"flat view about a third the size of the tree, same refs, long link lists cut to a count (default true in the core and browse profiles; false gives the indented tree)"`
	Hrefs       *bool  `json:"hrefs,omitempty" jsonschema:"show where links go (-> /path); default true, except in interactive mode"`
	Find        string `json:"find,omitempty" jsonschema:"text or regular expression (case-insensitive) to search the whole page for: returns only the matching elements, with refs, each under its landmark path and with a few lines of context. Use it on long pages instead of reading them whole"`
	MaxChars    int    `json:"maxChars,omitempty" jsonschema:"the most this answer may hold (default 12000), not a size setting: a longer page starts with an outline of every landmark with its ref and size, then as much as fits. Read the rest with ref or find rather than raising it; lowering it only hides more of the page"`
}

type clickIn struct {
	Ref       string `json:"ref,omitempty" jsonschema:"element ref from snapshot, like e42"`
	Selector  string `json:"selector,omitempty" jsonschema:"CSS or Playwright-style selector (text=Sign in, role=button[name='Save']) when no ref"`
	Button    string `json:"button,omitempty" jsonschema:"left (default), right or middle"`
	Double    bool   `json:"double,omitempty" jsonschema:"double-click"`
	Force     bool   `json:"force,omitempty" jsonschema:"click even if another element covers the target"`
	TimeoutMs int    `json:"timeoutMs,omitempty" jsonschema:"ms to wait for the element (default 3000, max 30000)"`
	Observe   string `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string `json:"sessionId,omitempty"`
	Tab       string `json:"tab,omitempty"`
}

type dragIn struct {
	SourceRef      string  `json:"sourceRef,omitempty" jsonschema:"element to drag, by ref from snapshot"`
	SourceSelector string  `json:"sourceSelector,omitempty" jsonschema:"element to drag, by CSS selector, used when no sourceRef is given"`
	TargetRef      string  `json:"targetRef,omitempty" jsonschema:"element to drop on, by ref"`
	TargetSelector string  `json:"targetSelector,omitempty" jsonschema:"element to drop on, by CSS selector"`
	DX             float64 `json:"dx,omitempty" jsonschema:"with no drop target: horizontal pixels to move (sliders, canvases)"`
	DY             float64 `json:"dy,omitempty" jsonschema:"with no drop target: vertical pixels to move"`
	Steps          int     `json:"steps,omitempty" jsonschema:"mouse moves between press and release (default 12)"`
	Observe        string  `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID      string  `json:"sessionId,omitempty"`
	Tab            string  `json:"tab,omitempty"`
}

type targetIn struct {
	Ref       string `json:"ref,omitempty" jsonschema:"element ref from snapshot, like e42"`
	Selector  string `json:"selector,omitempty" jsonschema:"CSS or Playwright-style selector (text=Sign in, role=button[name='Save']) when no ref"`
	TimeoutMs int    `json:"timeoutMs,omitempty" jsonschema:"ms to wait for the element (default 3000, max 30000)"`
	Observe   string `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string `json:"sessionId,omitempty"`
	Tab       string `json:"tab,omitempty"`
}

type typeIn struct {
	Ref       string `json:"ref,omitempty" jsonschema:"element ref from snapshot"`
	Selector  string `json:"selector,omitempty" jsonschema:"CSS or Playwright-style selector (text=Sign in, role=button[name='Save']) when no ref"`
	Text      string `json:"text" jsonschema:"text to type key by key at the end of the field"`
	Submit    bool   `json:"submit,omitempty" jsonschema:"press Enter afterwards"`
	TimeoutMs int    `json:"timeoutMs,omitempty" jsonschema:"ms to wait for the element (default 3000, max 30000)"`
	Observe   string `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string `json:"sessionId,omitempty"`
	Tab       string `json:"tab,omitempty"`
}

type field struct {
	Ref      string `json:"ref,omitempty"`
	Selector string `json:"selector,omitempty"`
	Value    string `json:"value"`
}

type fillIn struct {
	Ref       string  `json:"ref,omitempty" jsonschema:"element ref from snapshot"`
	Selector  string  `json:"selector,omitempty" jsonschema:"CSS or Playwright-style selector (text=Sign in, role=button[name='Save']) when no ref"`
	Value     string  `json:"value,omitempty" jsonschema:"value that replaces the field's content"`
	Fields    []field `json:"fields,omitempty" jsonschema:"several fields to fill in order, instead of ref/selector/value"`
	TimeoutMs int     `json:"timeoutMs,omitempty" jsonschema:"ms to wait for the element (default 3000, max 30000)"`
	Observe   string  `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string  `json:"sessionId,omitempty"`
	Tab       string  `json:"tab,omitempty"`
}

type selectIn struct {
	Ref       string   `json:"ref,omitempty"`
	Selector  string   `json:"selector,omitempty"`
	Values    []string `json:"values" jsonschema:"option values or labels to select"`
	TimeoutMs int      `json:"timeoutMs,omitempty" jsonschema:"ms to wait for the element (default 3000, max 30000)"`
	Observe   string   `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string   `json:"sessionId,omitempty"`
	Tab       string   `json:"tab,omitempty"`
}

type pressIn struct {
	Key       string `json:"key" jsonschema:"key or chord: Enter, Escape, Tab, ArrowDown, Control+a, Meta+Shift+K"`
	Ref       string `json:"ref,omitempty" jsonschema:"focus this element first"`
	Selector  string `json:"selector,omitempty"`
	Observe   string `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string `json:"sessionId,omitempty"`
	Tab       string `json:"tab,omitempty"`
}

type scrollIn struct {
	Ref       string  `json:"ref,omitempty" jsonschema:"scroll this element into view, or scroll inside it with dx/dy"`
	Selector  string  `json:"selector,omitempty"`
	DX        float64 `json:"dx,omitempty" jsonschema:"horizontal pixels"`
	DY        float64 `json:"dy,omitempty" jsonschema:"vertical pixels (default one screen down when no target)"`
	Observe   string  `json:"observe,omitempty" jsonschema:"what the result shows afterwards: diff (default: what changed, with refs), snapshot (the whole page) or none (title and URL only; use it only when the next step does not depend on what changed)"`
	SessionID string  `json:"sessionId,omitempty"`
	Tab       string  `json:"tab,omitempty"`
}

type screenshotIn struct {
	Ref       string `json:"ref,omitempty" jsonschema:"capture only this element"`
	Selector  string `json:"selector,omitempty"`
	FullPage  bool   `json:"fullPage,omitempty"`
	Format    string `json:"format,omitempty" jsonschema:"jpeg (default) or png"`
	Quality   int    `json:"quality,omitempty" jsonschema:"JPEG quality 1-100 (default 70)"`
	Save      bool   `json:"save,omitempty" jsonschema:"also store it, full size, and return a download link"`
	FullSize  bool   `json:"fullSize,omitempty" jsonschema:"return every pixel instead of scaling an image wider than 1280 px down to that"`
	SessionID string `json:"sessionId,omitempty"`
	Tab       string `json:"tab,omitempty"`
}

type extractIn struct {
	Ref       string `json:"ref,omitempty" jsonschema:"only this element"`
	Selector  string `json:"selector,omitempty"`
	Format    string `json:"format,omitempty" jsonschema:"markdown (default) or text"`
	Mode      string `json:"mode,omitempty" jsonschema:"for the whole page: main (default: the main content, without navigation, header, footer and sidebars) or full; an element named by ref or selector is always read whole"`
	MaxChars  int    `json:"maxChars,omitempty" jsonschema:"default 20000"`
	SessionID string `json:"sessionId,omitempty"`
	Tab       string `json:"tab,omitempty"`
}

type evaluateIn struct {
	Expression string `json:"expression" jsonschema:"JavaScript expression; promises are awaited; the result is returned as JSON"`
	SessionID  string `json:"sessionId,omitempty"`
	Tab        string `json:"tab,omitempty"`
}

type tabsIn struct {
	Action    string `json:"action,omitempty" jsonschema:"list (default), open, switch, close, claim, release or give"`
	Tab       string `json:"tab,omitempty" jsonschema:"tab id for switch, close, claim, release and give (default: the active tab)"`
	URL       string `json:"url,omitempty" jsonschema:"URL for open"`
	Owner     string `json:"owner,omitempty" jsonschema:"for give: human or agent:<client name>"`
	Private   bool   `json:"private,omitempty" jsonschema:"for claim: hide the tab from other agents too, not just their input"`
	Force     bool   `json:"force,omitempty" jsonschema:"for claim: take a tab another agent owns (logged)"`
	SessionID string `json:"sessionId,omitempty"`
}

type waitIn struct {
	Selector     string `json:"selector,omitempty" jsonschema:"until an element matching it is visible"`
	SelectorGone string `json:"selectorGone,omitempty" jsonschema:"until no visible element matches"`
	Text         string `json:"text,omitempty" jsonschema:"until the page text contains it"`
	TextGone     string `json:"textGone,omitempty" jsonschema:"until the page text no longer contains it"`
	URL          string `json:"url,omitempty" jsonschema:"until the URL contains it (after a navigation)"`
	NetworkIdle  bool   `json:"networkIdle,omitempty" jsonschema:"until no requests for 500 ms; a page that stays busy (long polls, analytics) is reported, not an error, unless strict is set"`
	Strict       bool   `json:"strict,omitempty" jsonschema:"fail when the network is still busy at the timeout"`
	TimeMs       int    `json:"timeMs,omitempty" jsonschema:"a fixed wait in ms (at most 120000); alone it just waits, with other conditions it comes first"`
	TimeoutMs    int    `json:"timeoutMs,omitempty" jsonschema:"default 10000, at most 120000"`
	SessionID    string `json:"sessionId,omitempty"`
	Tab          string `json:"tab,omitempty"`
}

type dialogIn struct {
	Accept     bool   `json:"accept" jsonschema:"true accepts (OK), false dismisses (Cancel)"`
	PromptText string `json:"promptText,omitempty" jsonschema:"answer for a prompt() dialog"`
	SessionID  string `json:"sessionId,omitempty"`
	Tab        string `json:"tab,omitempty"`
}

type uploadFile struct {
	Name          string `json:"name" jsonschema:"file name, like avatar.png"`
	ContentBase64 string `json:"contentBase64,omitempty" jsonschema:"file bytes, base64"`
	Text          string `json:"text,omitempty" jsonschema:"file content as text, instead of contentBase64"`
}

type uploadIn struct {
	Ref       string       `json:"ref,omitempty" jsonschema:"the file input (or a button that opens one)"`
	Selector  string       `json:"selector,omitempty"`
	Files     []uploadFile `json:"files" jsonschema:"files to set on the input (at most 16 MB in total)"`
	SessionID string       `json:"sessionId,omitempty"`
	Tab       string       `json:"tab,omitempty"`
}

type logsIn struct {
	Levels    []string `json:"levels,omitempty" jsonschema:"only these: debug, log, info, warning, error, exception (default all)"`
	After     int64    `json:"after,omitempty" jsonschema:"only entries after this seq (from a previous call's next)"`
	Limit     int      `json:"limit,omitempty" jsonschema:"default 50, newest kept"`
	SessionID string   `json:"sessionId,omitempty"`
}

type networkIn struct {
	FailedOnly  bool   `json:"failedOnly,omitempty" jsonschema:"only failed requests and HTTP errors (status 400+)"`
	URLContains string `json:"urlContains,omitempty"`
	After       int64  `json:"after,omitempty" jsonschema:"only requests after this seq"`
	Since       string `json:"since,omitempty" jsonschema:"navigation (default: requests since the tab's last navigation) or all"`
	Type        string `json:"type,omitempty" jsonschema:"only this resource type: Document, Script, Stylesheet, Image, Font, XHR, Fetch, ..."`
	Status      string `json:"status,omitempty" jsonschema:"only these statuses: 404, 4xx, >=400 or failed"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 50, newest kept"`
	Tab         string `json:"tab,omitempty"`
	SessionID   string `json:"sessionId,omitempty"`
}

// waitedNote says how long wait_for waited. A timeMs wait comes before the
// conditions are checked, so the browser's note alone ("condition met after
// 0s") read as if the call had not waited at all.
func waitedNote(in waitIn, delay time.Duration, note string) string {
	if delay <= 0 {
		return note
	}
	waited := "waited " + delay.String()
	if in.Selector == "" && in.SelectorGone == "" && in.Text == "" && in.TextGone == "" && in.URL == "" && !in.NetworkIdle {
		return waited
	}
	return waited + ", then " + note
}

// waitFor is an element tool's timeoutMs as a wait (zero: the default).
func waitFor(ms int) time.Duration { return time.Duration(max(ms, 0)) * time.Millisecond }

func target(ref, selector string) (browser.Target, error) {
	if ref == "" && selector == "" {
		return browser.Target{}, errors.New(browser.TargetHelp)
	}
	if _, err := browser.ParseRef(ref); ref != "" && err != nil && selector == "" {
		// A selector given as ref: use it as one.
		return browser.Target{Selector: ref}, nil
	}
	return browser.Target{Ref: ref, Selector: selector}, nil
}

// pageLine summarises a tab after an action, with any open dialog.
func pageLine(ctx context.Context, b *browser.Browser, tab string) string {
	id, title, url, dialog := b.Page(ctx, tab)
	line := fmt.Sprintf("tab %s: %q %s", id, clip(title, 100), url)
	if dialog != nil {
		line += fmt.Sprintf("\na %s dialog is open: %q; answer it with handle_dialog", dialog.Type, clip(dialog.Message, 300))
	}
	return line
}

func withNote(line, note string) string {
	if note == "" {
		return line
	}
	return line + "\n" + note
}

// act runs an action that may navigate, waits for the page to settle and
// reports where the tab ended up. In a safe-action session it also reports
// the requests the action got held (holds.go), and returns as soon as one
// holds a page load, which cannot finish before the decision.
func (s *Server) act(ctx context.Context, k *call, sessionID, tab, observe string, fn func(ctx context.Context, b *browser.Browser) (string, error)) (result, error) {
	if err := checkObserve(observe); err != nil {
		return result{}, err
	}
	r, b, pending, err := k.browserSession(ctx, sessionID)
	if err != nil {
		return result{}, err
	}
	run := func(ctx context.Context) (result, error) {
		if observe == "" || observe == "diff" {
			b.Baseline(ctx, tab)
		}
		seq := b.Seq()
		navs := b.Navs(tab)
		doc, _ := b.Document(tab)
		title, url := b.Where(tab)
		note, err := fn(ctx, b)
		if err != nil {
			return result{}, err
		}
		settle := b.Settle(ctx, tab, navs, 10*time.Second)
		var verdict judged
		text := pageLine(ctx, b, tab)
		if after, ok := b.Document(tab); observe != "none" && ok && after.Seq == doc.Seq && url != "" {
			// Still the page the agent acted on, under the same title and
			// URL and with no dialog: the change report says what changed,
			// and the tab line would say nothing new.
			if t2, u2 := b.Where(tab); t2 == title && u2 == url && !strings.Contains(text, "\n") {
				text = ""
			}
		}
		text = joinLines(note, text)
		// An action that loaded a new document reports its verdict, and a GET
		// that hit a rate limit is loaded again like navigate does.
		if after, ok := b.Document(tab); ok && after.Seq != doc.Seq {
			k.navved = true
			var again func() error
			if strings.EqualFold(after.Method, "GET") {
				again = func() error { _, err := b.Navigate(ctx, tab, "reload", 30*time.Second); return err }
			}
			j := load(ctx, b, tab, "", doc.Seq, again)
			verdict = j
			if j.tries > 1 {
				text = pageLine(ctx, b, tab)
			}
			text = withNote(text, j.line())
		}
		k.atlasLearn(ctx, r, b, tab, seq, verdict, 0)
		text = joinLines(joinLines(text, settle), observePage(ctx, b, tab, observe, seq, k.compact()))
		return result{text: text, step: true, verdict: verdict}, nil
	}
	if r.Observe.SafeActions == nil {
		return run(ctx)
	}
	return s.actHeld(ctx, k, r, pending, run)
}

// changesBudget bounds the change report an action returns.
const changesBudget = 1500

func checkObserve(observe string) error {
	switch observe {
	case "", "diff", "none", "snapshot":
		return nil
	}
	return errors.New("observe must be diff, none or snapshot")
}

// observePage is what an action's result says about the page afterwards:
// the changes since the last snapshot (diff, the default; an outline on a
// new page), nothing, or a full snapshot. seq is the request counter from
// before the action, so the report waits for the fetches it started.
func observePage(ctx context.Context, b *browser.Browser, tab, observe string, seq int64, compact bool) string {
	switch observe {
	case "none":
		return ""
	case "snapshot":
		snap, _, err := b.Snapshot(ctx, tab, browser.SnapshotOptions{Compact: compact, MaxChars: 12000})
		if err != nil {
			return "snapshot failed: " + err.Error()
		}
		return strings.TrimRight(snap, "\n")
	}
	out, err := b.Changes(ctx, tab, seq, changesBudget, compact)
	if err != nil {
		return "changes not read (" + err.Error() + "); call snapshot"
	}
	return out
}

// compact reports whether the call's client reads the compact snapshot view
// by default: the core and browse profiles do.
func (k *call) compact() bool {
	p := ""
	switch {
	case k.s.local != nil:
		p = k.s.local.o.ToolProfile
	case k.req != nil:
		p = profileOf(k.req)
	}
	return p == ProfileCore || p == ProfileBrowse
}

func (s *Server) pageTools() {
	add(s, &sdk.Tool{Name: "navigate", Description: "Open a URL in the current tab (or back, forward, reload) and wait for it to load; it starts a session when none is open. A cloud browser reaches your localhost through tunnel_open."},
		func(ctx context.Context, k *call, in navigateIn) (result, error) {
			// The tab's page is replaced: a crashed one is not reloaded first.
			r, b, pending, err := k.browserSession(ctx, in.SessionID, browser.Opening{Tab: in.Tab, URL: in.URL})
			if err != nil {
				return result{}, err
			}
			timeout := 30 * time.Second
			if in.TimeoutMs > 0 {
				timeout = time.Duration(min(in.TimeoutMs, 120000)) * time.Millisecond
			}
			if err := s.openable(ctx, k, in.URL); err != nil {
				return result{}, err
			}
			if err := checkObserve(in.Observe); err != nil {
				return result{}, err
			}
			safe := r.Observe.SafeActions != nil
			run := func(ctx context.Context) (result, error) {
				seq := b.Seq()
				navs := b.Navs(in.Tab)
				before, _ := b.Document(in.Tab)
				gapFrom := in.URL
				if _, _, u, _ := b.Page(ctx, in.Tab); u != "" && (in.URL == "back" || in.URL == "forward" || in.URL == "reload") {
					gapFrom = u
				}
				origin, _ := atlas.Origin(gapFrom)
				gap := s.atlasLoadGap(r.ID, origin)
				note, err := b.Navigate(ctx, in.Tab, in.URL, timeout)
				if err != nil {
					return result{}, k.unreachable(ctx, r, err)
				}
				if safe {
					// A page that submits a form as it loads gets that page
					// load held: wait for it, so the watcher reports it.
					b.Settle(ctx, in.Tab, navs, 10*time.Second)
				}
				var again func() error
				if !in.NoRetry {
					again = func() error {
						// back and forward moved already: load the page they reached again.
						u := in.URL
						if u == "back" || u == "forward" {
							u = "reload"
						}
						n, err := b.Navigate(ctx, in.Tab, u, timeout)
						note = n
						return err
					}
				}
				requested := in.URL
				if requested == "back" || requested == "forward" || requested == "reload" {
					requested = ""
				}
				j := load(ctx, b, in.Tab, requested, before.Seq, again)
				_, title, _, _ := b.Page(ctx, in.Tab)
				k.rememberPage(ctx, r, j, title)
				// The note says what earlier runs learned, so it is read before
				// this load teaches the atlas anything.
				atlasNote := k.atlasNote(ctx, j.doc.URL)
				k.atlasLearn(ctx, r, b, in.Tab, seq, j, gap)
				text := withNote(withNote(withNote(withNote(pageLine(ctx, b, in.Tab), j.line()), k.recallPages(ctx, j, requested)), atlasNote), note)
				text = withNote(text, siteOffer(b.SiteToolCount(ctx, in.Tab)))
				return result{text: withNote(text, observePage(ctx, b, in.Tab, in.Observe, seq, k.compact())), step: true, verdict: j}, nil
			}
			if !safe {
				return run(ctx)
			}
			return s.actHeld(ctx, k, r, pending, run)
		})

	add(s, &sdk.Tool{Name: "snapshot", Description: "Read the page from its accessibility tree, one line per element. Each element has a ref like [e42] for click, fill and the other element tools; refs stay valid while the element exists. Take one when you reach a page; after that, actions report what changed. On long pages use find (search) or ref (one part).", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in snapshotIn) (result, error) {
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			maxChars := in.MaxChars
			if maxChars <= 0 {
				maxChars = 12000
			}
			// The core and browse profiles read the compact view by default;
			// the tree is for interactive and find, which are built on its
			// lines, for the full profile, or when asked for.
			compact := k.compact() && !in.Interactive && in.Find == ""
			if in.Compact != nil {
				compact = *in.Compact
			}
			text, issues, err := b.Snapshot(ctx, in.Tab, browser.SnapshotOptions{Ref: in.Ref, Selector: in.Selector, Interactive: in.Interactive, Compact: compact, Hrefs: in.Hrefs, MaxChars: maxChars, Find: in.Find})
			if err != nil {
				return result{}, err
			}
			if len(issues) > 0 {
				var sb strings.Builder
				fmt.Fprintf(&sb, "\naccessibility issues (%d):", len(issues))
				for i, is := range issues {
					if i == 10 {
						fmt.Fprintf(&sb, "\n… %d more", len(issues)-10)
						break
					}
					fmt.Fprintf(&sb, "\n- %s %s: %s", is.Ref, is.Role, is.Problem)
				}
				text += sb.String()
			}
			return result{text: text}, nil
		})

	add(s, &sdk.Tool{Name: "click", Description: "Click an element by ref (from snapshot) or CSS selector, then wait for any navigation it starts."},
		func(ctx context.Context, k *call, in clickIn) (result, error) {
			t, err := target(in.Ref, in.Selector)
			if err != nil {
				return result{}, err
			}
			t.Wait = waitFor(in.TimeoutMs)
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				k.describeTarget(ctx, b, in.Tab, t, nil)
				return "", b.Click(ctx, in.Tab, t, browser.ClickOptions{Button: in.Button, Double: in.Double, Force: in.Force})
			})
		})

	add(s, &sdk.Tool{Name: "drag", Description: "Drag an element onto another (targetRef or targetSelector) or by dx/dy pixels: presses the mouse on it, moves in steps and releases, with HTML5 drag-and-drop events for pages that use them. For sortable lists, drop zones, sliders and canvases."},
		func(ctx context.Context, k *call, in dragIn) (result, error) {
			src, err := target(in.SourceRef, in.SourceSelector)
			if err != nil {
				return result{}, errors.New("pass sourceRef (from snapshot) or sourceSelector")
			}
			o := browser.DragOptions{Target: browser.Target{Ref: in.TargetRef, Selector: in.TargetSelector}, DX: in.DX, DY: in.DY, Steps: in.Steps}
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				return b.Drag(ctx, in.Tab, src, o)
			})
		})

	add(s, &sdk.Tool{Name: "hover", Description: "Move the mouse over an element."},
		func(ctx context.Context, k *call, in targetIn) (result, error) {
			t, err := target(in.Ref, in.Selector)
			if err != nil {
				return result{}, err
			}
			t.Wait = waitFor(in.TimeoutMs)
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				k.describeTarget(ctx, b, in.Tab, t, nil)
				return "", b.Hover(ctx, in.Tab, t)
			})
		})

	add(s, &sdk.Tool{Name: "type", Description: "Type text into an element key by key, as a person would (fires key events). Use fill to replace a field's value."},
		func(ctx context.Context, k *call, in typeIn) (result, error) {
			t, err := target(in.Ref, in.Selector)
			if err != nil {
				return result{}, err
			}
			t.Wait = waitFor(in.TimeoutMs)
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				k.typed(ctx, b, in.Tab, t, in.Text)
				k.describeTarget(ctx, b, in.Tab, t, &in.Text)
				return "", b.Type(ctx, in.Tab, t, in.Text, in.Submit)
			})
		})

	add(s, &sdk.Tool{Name: "fill", Description: "Replace the value of a text field or a slider, or of several fields at once (fields)."},
		func(ctx context.Context, k *call, in fillIn) (result, error) {
			fields := in.Fields
			if len(fields) == 0 {
				fields = []field{{Ref: in.Ref, Selector: in.Selector, Value: in.Value}}
			}
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				for i, f := range fields {
					t, err := target(f.Ref, f.Selector)
					if err != nil {
						return "", fmt.Errorf("field %d: %w", i+1, err)
					}
					t.Wait = waitFor(in.TimeoutMs)
					k.typed(ctx, b, in.Tab, t, f.Value)
					k.describeTarget(ctx, b, in.Tab, t, &f.Value)
					if err := b.Fill(ctx, in.Tab, t, f.Value); err != nil {
						return "", fmt.Errorf("field %d (%s): %w", i+1, t, err)
					}
				}
				return fmt.Sprintf("filled %d field(s)", len(fields)), nil
			})
		})

	add(s, &sdk.Tool{Name: "select_option", Description: "Select options in a <select> (or its label, or a wrapper holding one) by value or label. On a custom dropdown (ARIA combobox or listbox, or a wrapper holding one) it opens it and clicks the option whose label matches."},
		func(ctx context.Context, k *call, in selectIn) (result, error) {
			t, err := target(in.Ref, in.Selector)
			if err != nil {
				return result{}, err
			}
			t.Wait = waitFor(in.TimeoutMs)
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				chosen := strings.Join(in.Values, "\n")
				k.describeTarget(ctx, b, in.Tab, t, &chosen)
				got, err := b.Select(ctx, in.Tab, t, in.Values)
				if err != nil {
					return "", err
				}
				return "selected " + jsonText(got), nil
			})
		})

	add(s, &sdk.Tool{Name: "press", Description: "Press a key or chord, optionally on an element."},
		func(ctx context.Context, k *call, in pressIn) (result, error) {
			var t browser.Target
			if in.Ref != "" || in.Selector != "" {
				t = browser.Target{Ref: in.Ref, Selector: in.Selector}
			}
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				k.describeTarget(ctx, b, in.Tab, t, nil)
				return "", b.Press(ctx, in.Tab, t, in.Key)
			})
		})

	add(s, &sdk.Tool{Name: "scroll", Description: "Scroll the page or an element: bring a target into view, or scroll by dx/dy pixels."},
		func(ctx context.Context, k *call, in scrollIn) (result, error) {
			t := browser.Target{Ref: in.Ref, Selector: in.Selector}
			return s.act(ctx, k, in.SessionID, in.Tab, in.Observe, func(ctx context.Context, b *browser.Browser) (string, error) {
				return b.Scroll(ctx, in.Tab, t, in.DX, in.DY)
			})
		})

	add(s, &sdk.Tool{Name: "screenshot", Description: "Capture the viewport, the full page or one element as an image. An element shot leaves out fixed and sticky elements drawn over it (a sticky header, a floating button). An image wider than 1280 px comes back scaled down to that: capture one element to read small print.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in screenshotIn) (result, error) {
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			format := strings.ToLower(in.Format)
			if format == "" || format == "jpg" {
				format = "jpeg"
			}
			if format != "jpeg" && format != "png" {
				return result{}, errors.New("format must be jpeg or png")
			}
			img, err := b.Screenshot(ctx, in.Tab, browser.ScreenshotOptions{Target: browser.Target{Ref: in.Ref, Selector: in.Selector}, FullPage: in.FullPage, Format: format, Quality: in.Quality})
			if err != nil {
				return result{}, err
			}
			mime := "image/" + format
			shown := img
			if !in.FullSize {
				quality := in.Quality
				if quality <= 0 || quality > 100 {
					quality = 75
				}
				if shown, err = browser.Shrink(img, browser.ShotWidth, quality); err != nil {
					return result{}, err
				}
			}
			res := result{images: []image{{shown, mime}}}
			if from, to := browser.ImageWidth(img), browser.ImageWidth(shown); from > to {
				res.text = fmt.Sprintf("scaled from %d to %d px wide; dx and dy of drag and scroll count page pixels, not this image's", from, to)
			}
			// The caller gets the page as it is; a stored copy has its form
			// fields painted over, and the strict setting stores none.
			strict := k.strict(ctx)
			if in.Save && strict {
				return result{}, errStrictShots
			}
			if !strict && (in.Save || (format == "jpeg" && s.local == nil)) {
				if img, err = b.Screenshot(ctx, in.Tab, browser.ScreenshotOptions{Target: browser.Target{Ref: in.Ref, Selector: in.Selector}, FullPage: in.FullPage, Format: format, Quality: in.Quality, Mask: true}); err != nil {
					return result{}, err
				}
				if format == "jpeg" {
					k.shot = img
				}
			}
			if in.Save && s.local != nil {
				p, err := s.local.saveShot(img, format)
				if err != nil {
					return result{}, err
				}
				res.text = strings.TrimSpace(res.text + "\n" + "saved: " + p)
			} else if in.Save {
				a, err := s.saveArtifact(ctx, k.project.ID, k.session, "screenshot", "screenshot."+strings.Replace(format, "jpeg", "jpg", 1), mime, bytes.NewReader(img))
				if err != nil {
					return result{}, err
				}
				res.text = strings.TrimSpace(res.text + "\n" + "saved: " + s.d.API.ArtifactURL(a.ID))
			}
			return res, nil
		})

	add(s, &sdk.Tool{Name: "extract", Description: "Get the page's (or an element's) visible content as Markdown or plain text. For the whole page, by default only the main content: pass mode full for navigation, header and footer too. An element named by ref or selector is read whole.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in extractIn) (result, error) {
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			maxChars := in.MaxChars
			if maxChars <= 0 {
				maxChars = 20000
			}
			format := strings.ToLower(in.Format)
			if format != "" && format != "markdown" && format != "text" {
				return result{}, errors.New("format must be markdown or text")
			}
			if in.Mode != "" && in.Mode != "main" && in.Mode != "full" {
				return result{}, errors.New("mode must be main or full")
			}
			// Main mode picks the page's main content. An element the agent
			// named is read whole: it may be a footer or a sidebar on purpose.
			named := in.Ref != "" || in.Selector != ""
			k.describeTarget(ctx, b, in.Tab, browser.Target{Ref: in.Ref, Selector: in.Selector}, nil)
			text, cut, err := b.Extract(ctx, in.Tab, browser.Target{Ref: in.Ref, Selector: in.Selector}, format != "text", in.Mode != "full" && !named, maxChars)
			if nm := (*browser.NoMatchError)(nil); errors.As(err, &nm) {
				return result{}, fmt.Errorf("%w; or leave out selector to read the page's main content", err)
			}
			if err != nil {
				return result{}, err
			}
			if strings.TrimSpace(text) == "" {
				if named {
					return result{text: "the element has no visible text (it may be empty, hidden, or an image or control: take a snapshot of it)"}, nil
				}
				return result{text: "the page has no visible text yet (it may still be loading: wait_for a selector, or take a snapshot)"}, nil
			}
			if cut {
				text += fmt.Sprintf("\n[cut at %d characters; pass maxChars or a ref to read more]", maxChars)
			}
			return result{text: text}, nil
		})

	s.addEvaluate()

	add(s, &sdk.Tool{Name: "tabs", Description: "List, open, switch to or close tabs. The active tab is the default for every page tool. " +
		"In a session shared with people or other agents, tabs can be owned: only a tab's owner drives it. claim takes an unowned tab, " +
		"release and give hand yours on; the list shows each tab's owner."},
		func(ctx context.Context, k *call, in tabsIn) (result, error) {
			r, b, _, err := k.browserSession(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			switch in.Action {
			case "", "list":
				return result{text: k.ownedTabList(ctx, r.ID, b)}, nil
			case "claim", "release", "give":
				if s.local != nil {
					return result{}, errors.New("tab ownership needs an OpenBase server session")
				}
				return s.transferTab(ctx, k, r, b, in)
			case "open":
				if err := s.openable(ctx, k, in.URL); err != nil {
					return result{}, err
				}
				r, _, pending, err := k.browserSession(ctx, in.SessionID)
				if err != nil {
					return result{}, err
				}
				// The tab opens blank and then loads the URL, so a page load
				// a safe-action session holds is reported like navigate's,
				// and while ownership is active the tab is claimed before
				// its page loads.
				run := func(ctx context.Context) (result, error) {
					id, err := b.NewTab(ctx, "")
					if err != nil {
						return result{}, err
					}
					if s.local == nil {
						if err := s.claimOpened(ctx, k, r, b, id); err != nil {
							return result{}, err
						}
					}
					if in.URL != "" {
						if _, err := b.Navigate(ctx, id, in.URL, 30*time.Second); err != nil {
							return result{}, err
						}
					}
					return result{text: "opened " + id + "\n" + k.ownedTabList(ctx, r.ID, b), step: true}, nil
				}
				if r.Observe.SafeActions == nil {
					return run(ctx)
				}
				return s.actHeld(ctx, k, r, pending, run)
			case "switch":
				if err := b.SwitchTab(ctx, in.Tab); err != nil {
					return result{}, err
				}
				return result{text: k.ownedTabList(ctx, r.ID, b), step: true}, nil
			case "close":
				if in.Tab == "" {
					return result{}, errors.New("pass the tab to close")
				}
				if err := b.CloseTab(ctx, in.Tab); err != nil {
					return result{}, err
				}
				return result{text: k.ownedTabList(ctx, r.ID, b)}, nil
			}
			return result{}, errors.New("action must be list, open, switch, close, claim, release or give")
		})

	add(s, &sdk.Tool{Name: "wait_for", Description: "Wait until an element appears or disappears, text appears or disappears, the URL changes, the network is idle, or a fixed time passes."},
		func(ctx context.Context, k *call, in waitIn) (result, error) {
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			defer k.hold(ctx, k.session)()
			timeout := 10 * time.Second
			if in.TimeoutMs > 0 {
				timeout = time.Duration(min(in.TimeoutMs, 120000)) * time.Millisecond
			}
			o := browser.WaitOptions{Selector: in.Selector, SelectorGone: in.SelectorGone, Text: in.Text, TextGone: in.TextGone, URL: in.URL,
				NetworkIdle: in.NetworkIdle, Strict: in.Strict, Delay: time.Duration(min(in.TimeMs, 120000)) * time.Millisecond, Timeout: timeout}
			note, err := b.Wait(ctx, in.Tab, o)
			if err != nil {
				return result{}, err
			}
			return result{text: withNote(pageLine(ctx, b, in.Tab), waitedNote(in, o.Delay, note)), step: true}, nil
		})

	add(s, &sdk.Tool{Name: "handle_dialog", Description: "Accept or dismiss the open alert, confirm or prompt dialog."},
		func(ctx context.Context, k *call, in dialogIn) (result, error) {
			return s.act(ctx, k, in.SessionID, in.Tab, "", func(ctx context.Context, b *browser.Browser) (string, error) {
				return "", b.HandleDialog(ctx, in.Tab, in.Accept, in.PromptText)
			})
		})

	add(s, &sdk.Tool{Name: "upload_file", Description: "Set files on a file input. Pass the file bytes as base64 (or text)."},
		func(ctx context.Context, k *call, in uploadIn) (result, error) {
			t, err := target(in.Ref, in.Selector)
			if err != nil {
				return result{}, err
			}
			if len(in.Files) == 0 {
				return result{}, errors.New("pass at least one file")
			}
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			var paths []string
			total := 0
			for _, f := range in.Files {
				name := path.Base(strings.ReplaceAll(f.Name, "\\", "/"))
				if name == "" || name == "." || name == "/" || name == ".." || strings.HasPrefix(name, ".") {
					return result{}, fmt.Errorf("invalid file name %q", f.Name)
				}
				data := []byte(f.Text)
				if f.ContentBase64 != "" {
					if data, err = base64.StdEncoding.DecodeString(f.ContentBase64); err != nil {
						return result{}, fmt.Errorf("%s: contentBase64 is not valid base64", name)
					}
				}
				if total += len(data); total > 16<<20 {
					return result{}, errors.New("files are larger than 16 MB in total")
				}
				if err := s.d.Sessions.Upload(ctx, r, name, bytes.NewReader(data)); err != nil {
					return result{}, fmt.Errorf("upload %s: %w", name, err)
				}
				paths = append(paths, "/tmp/.uploads/"+name)
			}
			b, err := s.driver.Get(ctx, r.ID)
			if err != nil {
				return result{}, err
			}
			if err := b.SetFiles(ctx, in.Tab, t, paths); err != nil {
				return result{}, err
			}
			return result{text: fmt.Sprintf("set %d file(s) on %s\n%s", len(paths), t, pageLine(ctx, b, in.Tab)), step: true}, nil
		})

	add(s, &sdk.Tool{Name: "downloads", Description: "List files the session downloaded (it collects finished downloads first). A click that saves a file leaves the page as it was: call this to find the file. read=<id> returns a small text file (CSV, JSON, plain text) as text.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in downloadsIn) (result, error) {
			r, err := k.sessionID(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			if err := s.d.Sessions.FlushDownloads(ctx, r); err != nil {
				return result{}, err
			}
			list, err := s.d.DB.SessionDownloads(ctx, k.project.ID, r.ID)
			if err != nil {
				return result{}, err
			}
			if in.Read != "" {
				d, err := findDownload(list, in.Read)
				if err != nil {
					return result{}, err
				}
				if d.Size > downloadReadMax {
					return result{}, fmt.Errorf("%s is %d bytes; read returns files of at most %d bytes. Fetch it with GET %s/v1/downloads/%s and your API key", d.ID, d.Size, downloadReadMax, s.d.Config.PublicURL, d.ID)
				}
				f, err := s.d.Blobs.Open(keys.ForProject(ctx, k.project.ID), d.BlobID)
				if err != nil {
					return result{}, err
				}
				defer func() { _ = f.Close() }()
				return downloadText(d, f)
			}
			if len(list) == 0 {
				return textf("no downloads yet; a download finishes before it is listed"), nil
			}
			var sb strings.Builder
			for _, d := range list {
				fmt.Fprintf(&sb, "%s %q %s %d bytes sha256:%s\n", d.ID, d.Filename, d.MimeType, d.Size, d.Checksum)
			}
			sb.WriteString("fetch one with GET " + s.d.Config.PublicURL + "/v1/downloads/{id} and your API key")
			return result{text: sb.String()}, nil
		})

	add(s, &sdk.Tool{Name: "console_logs", Description: "Read console messages and uncaught exceptions from the session's pages.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in logsIn) (result, error) {
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			var levels map[string]bool
			if len(in.Levels) > 0 {
				levels = map[string]bool{}
				for _, l := range in.Levels {
					levels[strings.ToLower(l)] = true
				}
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			list, next := b.Logs(in.After, levels, limit)
			var sb strings.Builder
			for _, e := range list {
				where := ""
				if e.URL != "" {
					where = fmt.Sprintf(" (%s:%d)", e.URL, e.Line)
				}
				fmt.Fprintf(&sb, "%d %s %s %s%s\n", e.Seq, e.Tab, e.Level, clip(e.Text, 1000), where)
			}
			if sb.Len() == 0 {
				sb.WriteString("no console entries\n")
			}
			fmt.Fprintf(&sb, "next: after=%d", next)
			return result{text: sb.String()}, nil
		})

	add(s, &sdk.Tool{Name: "network_requests", Description: "Read the network requests since the tab's last navigation (since: all for the whole session): method, status, type, size and timing. Filter by type, status and URL.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in networkIn) (result, error) {
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			status, err := browser.ParseStatusFilter(in.Status)
			if err != nil {
				return result{}, err
			}
			var since int64
			scope := ""
			switch in.Since {
			case "", "navigation":
				// A cursor names its own start.
				if in.After == 0 {
					since = b.NavStart(in.Tab)
					if since > 0 {
						scope = "since the last navigation (since: all for every request)\n"
					}
				}
			case "all":
			default:
				return result{}, errors.New("since must be navigation or all")
			}
			list, next := b.Requests(browser.NetworkFilter{After: in.After, Since: since, Tab: in.Tab, FailedOnly: in.FailedOnly, URLContains: in.URLContains, Type: in.Type, Status: status, Limit: limit})
			var sb strings.Builder
			sb.WriteString(scope)
			for _, r := range list {
				status := fmt.Sprint(r.Status)
				if r.Failure != "" {
					status = r.Failure
				}
				fmt.Fprintf(&sb, "%d %s %s %s %s %dB %.0fms\n", r.Seq, r.Method, status, r.Type, clip(r.URL, 300), r.Bytes, r.DurationMs)
			}
			if sb.Len() == 0 {
				sb.WriteString("no matching requests\n")
			}
			fmt.Fprintf(&sb, "next: after=%d", next)
			return result{text: sb.String()}, nil
		})
}

// evaluateOff is the error for evaluate in a project that has it off. It
// names the tool that reads what agents usually evaluate for.
func evaluateOff(project string) error {
	return fmt.Errorf("evaluate is off for this project. For link URLs use snapshot, which shows each link's target; for text use extract; for form values use snapshot (inputs show their value). An operator can turn it on with PUT /v1/x/admin/projects/%s/mcp {\"evaluate\":true}", project)
}

// addEvaluate registers evaluate. Registering it again tells every connected
// client that the tool list changed, so each lists its tools anew (evaluate
// is listed only where it is on; see hiddenTools).
func (s *Server) addEvaluate() {
	add(s, &sdk.Tool{Name: "evaluate", Description: "Run JavaScript in the page and return the result as JSON. Off unless the operator enabled it for this project."},
		func(ctx context.Context, k *call, in evaluateIn) (result, error) {
			// Local mode has evaluate on: it is the person's own browser.
			if s.local == nil {
				on, err := s.d.DB.MCPEvaluate(ctx, k.project.ID)
				if err != nil {
					return result{}, err
				}
				if !on {
					return result{}, evaluateOff(k.project.ID)
				}
			}
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			v, err := b.Evaluate(ctx, in.Tab, in.Expression)
			if err != nil {
				return result{}, err
			}
			return result{text: clip(string(v), 20000), step: true}, nil
		})
}
