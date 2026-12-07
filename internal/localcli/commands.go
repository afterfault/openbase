// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // screenshot sizes
	_ "image/png"  // screenshot sizes
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/hostmatch"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/redact"
)

// result is what a command answers: text for the agent, data for --json,
// files for the caller to write, and notes that come before the text.
type result struct {
	text  string
	data  any
	files []local.File
	notes []string
}

type command func(ctx context.Context, s *session, r *local.RunRequest, args []string) (result, error)

// commands are the page commands; status and stop are the host's own.
var commands map[string]command

func init() {
	commands = map[string]command{
		"goto": cmdGoto, "back": cmdHistory, "forward": cmdHistory, "reload": cmdHistory,
		"url": cmdURL, "title": cmdTitle,
		"snapshot": cmdSnapshot, "text": cmdText, "html": cmdHTML,
		"click": cmdClick, "fill": cmdFill, "type": cmdType, "press": cmdPress, "select": cmdSelect,
		"hover": cmdHover, "scroll": cmdScroll, "wait": cmdWait,
		"js": cmdJS, "eval": cmdEval,
		"screenshot": cmdScreenshot, "responsive": cmdResponsive, "pdf": cmdPDF,
		"console": cmdConsole, "network": cmdNetwork, "perf": cmdPerf, "cookies": cmdCookies,
		"tabs": cmdTabs, "tab": cmdTab, "newtab": cmdNewTab, "closetab": cmdCloseTab,
		"viewport": cmdViewport,
		"upload":   cmdUpload, "dialog": cmdDialog, "dialog-accept": cmdDialog, "dialog-dismiss": cmdDialog,
		"diff": cmdDiff, "handoff": cmdHandoff,
	}
}

func usage(shape string) error { return errors.New("usage: openbase b " + shape) }

// flags splits arguments into flags (with the value of those in withValue)
// and the rest.
func flags(args []string, withValue ...string) (map[string]string, []string, error) {
	f := map[string]string{}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" || len(a) > 1 && a[1] >= '0' && a[1] <= '9' {
			rest = append(rest, a)
			continue
		}
		takes := false
		for _, w := range withValue {
			if a == w {
				takes = true
			}
		}
		if takes {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("%s needs a value", a)
			}
			f[a] = args[i+1]
			i++
			continue
		}
		f[a] = ""
	}
	return f, rest, nil
}

// only refuses flags a command does not know.
func only(f map[string]string, known ...string) error {
	for k := range f {
		ok := false
		for _, n := range known {
			if k == n {
				ok = true
			}
		}
		if !ok {
			return fmt.Errorf("unknown flag %s", k)
		}
	}
	return nil
}

// NormalizeURL adds a scheme to a URL typed without one: http for this
// machine and private addresses (localhost:3000), https for the rest.
func NormalizeURL(u string) string {
	if strings.Contains(u, "://") || strings.HasPrefix(u, "about:") || strings.HasPrefix(u, "data:") ||
		strings.HasPrefix(u, "file:") || strings.HasPrefix(u, "chrome:") || strings.HasPrefix(u, "javascript:") {
		return u
	}
	host := u
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if hostmatch.Under(host, "localhost") || !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		return "http://" + u
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast()) {
		return "http://" + u
	}
	return "https://" + u
}

// openTab makes sure the session has an active tab.
func (s *session) openTab(ctx context.Context) error {
	if _, active := s.b.Tabs(); active != "" {
		return nil
	}
	if _, err := s.b.NewTab(ctx, "about:blank"); err != nil {
		return err
	}
	if s.viewport != nil {
		return s.b.SetViewport(ctx, "", s.viewport)
	}
	return nil
}

type pageInfo struct {
	URL    string `json:"url"`
	Title  string `json:"title"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
	Note   string `json:"note,omitempty"`
}

// landed describes the active tab after a navigation.
func (s *session) landed(ctx context.Context, verb, note string) result {
	_, title, url, _ := s.b.Page(ctx, "")
	p := pageInfo{URL: url, Title: title, Note: note}
	line := verb + " " + url
	if d, ok := s.b.Document(""); ok {
		switch {
		case d.Failure != "":
			p.Error = d.Failure
			line += " (failed: " + d.Failure + ")"
		case d.Status > 0:
			p.Status = d.Status
			line += " (" + strconv.Itoa(d.Status) + ")"
		}
	}
	if title != "" {
		line += " " + strconv.Quote(title)
	}
	if note != "" {
		line += "\n" + note
	}
	return result{text: line, data: p}
}

func cmdGoto(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 {
		return result{}, usage("goto <url>")
	}
	if err := s.openTab(ctx); err != nil {
		return result{}, err
	}
	note, err := s.b.Navigate(ctx, "", NormalizeURL(args[0]), 30*time.Second)
	if err != nil {
		return result{}, err
	}
	return s.landed(ctx, "Navigated to", note), nil
}

func cmdHistory(ctx context.Context, s *session, r *local.RunRequest, args []string) (result, error) {
	verb := map[string]string{"back": "Back to", "forward": "Forward to", "reload": "Reloaded"}[r.Args[0]]
	if len(args) != 0 {
		return result{}, usage(r.Args[0])
	}
	note, err := s.b.Navigate(ctx, "", r.Args[0], 30*time.Second)
	if err != nil {
		return result{}, err
	}
	return s.landed(ctx, verb, note), nil
}

func cmdURL(ctx context.Context, s *session, _ *local.RunRequest, _ []string) (result, error) {
	id, _, url, _ := s.b.Page(ctx, "")
	if id == "" {
		return result{}, errors.New("no tab is open: `openbase b goto <url>` opens one")
	}
	return result{text: url, data: map[string]string{"url": url}}, nil
}

func cmdTitle(ctx context.Context, s *session, _ *local.RunRequest, _ []string) (result, error) {
	id, title, _, _ := s.b.Page(ctx, "")
	if id == "" {
		return result{}, errors.New("no tab is open: `openbase b goto <url>` opens one")
	}
	return result{text: title, data: map[string]string{"title": title}}, nil
}

func cmdSnapshot(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args, "-o", "--output", "-s", "--selector", "-d", "--depth")
	if err != nil {
		return result{}, err
	}
	if err := only(f, "-i", "--interactive", "-c", "--compact", "-D", "--diff", "-a", "--annotate", "-o", "--output", "-s", "--selector", "-C", "--cursor-interactive", "-d", "--depth"); err != nil {
		return result{}, err
	}
	if len(rest) > 0 {
		return result{}, usage("snapshot [-i] [-c] [-C] [-d N] [-D] [-a] [-o <png>] [-s <selector>]")
	}
	has := func(names ...string) bool {
		for _, n := range names {
			if _, ok := f[n]; ok {
				return true
			}
		}
		return false
	}
	depth := -1
	if v := f["-d"] + f["--depth"]; has("-d", "--depth") {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return result{}, errors.New("-d takes a depth: 0 for the outermost elements only, 1 to add their children, and so on")
		}
		depth = n
	}
	// -i lists what can be clicked, so it includes -C's elements too.
	cursor := has("-C", "--cursor-interactive", "-i", "--interactive")
	var notes []string
	o := browser.SnapshotOptions{Interactive: has("-i", "--interactive"), Compact: has("-c", "--compact")}
	o.Selector = f["-s"] + f["--selector"]
	_, tab := s.b.Tabs()
	if tab == "" {
		return result{}, errors.New("no tab is open: `openbase b goto <url>` opens one")
	}
	raw, _, err := s.b.Snapshot(ctx, tab, o)
	if err != nil {
		return result{}, err
	}
	raw = strings.TrimRight(snapshotHead.ReplaceAllString(raw, "Tab $1:"), "\n ")
	table := s.table(tab)
	text, shown := table.rewrite(raw)
	if depth >= 0 {
		text = limitDepth(text, depth)
	}
	cursorRefs := 0
	if cursor {
		els, err := s.b.CursorInteractive(ctx, tab, o.Selector, 100)
		if err != nil {
			notes = append(notes, "note: no @c refs: "+err.Error())
		}
		if len(els) > 0 {
			var b strings.Builder
			b.WriteString("\nclickable without an accessible role (cursor:pointer, onclick, tabindex):")
			for _, e := range els {
				backend, _ := browser.ParseRef(e.Ref)
				b.WriteString("\n  " + table.cursorLabel(backend) + " " + e.Label)
			}
			text += b.String()
			cursorRefs = len(els)
		}
	}
	res := result{text: text, notes: notes}
	if has("-D", "--diff") {
		prev, had := s.prev[tab]
		switch {
		case !had:
			res.text = text + "\n(first snapshot of this tab: it is the baseline the next snapshot -D compares with)"
		case prev == text:
			res.text = "no changes since the previous snapshot"
		default:
			d, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{A: difflib.SplitLines(prev + "\n"), B: difflib.SplitLines(text + "\n"),
				FromFile: "previous", ToFile: "current", Context: 2})
			res.text = strings.TrimRight(d, "\n")
		}
	}
	s.prev[tab] = text
	s.lastSnap = tab
	res.data = map[string]any{"snapshot": text, "diff": has("-D", "--diff"), "output": res.text, "refs": len(shown), "cursorRefs": cursorRefs}
	if out := f["-o"] + f["--output"]; out != "" || has("-a", "--annotate") {
		if out == "" {
			return result{}, errors.New("-a needs an output path (the CLI fills one in)")
		}
		labels := shown
		if len(labels) > 300 {
			labels = firstLabels(shown, 300)
		}
		format, _ := imageFormat(out)
		img, drawn, err := s.b.Annotated(ctx, tab, labels, browser.ScreenshotOptions{Format: format, Mask: true})
		if err != nil {
			return result{}, fmt.Errorf("annotated screenshot: %w", err)
		}
		res.files = []local.File{{Path: out, Data: img}}
		res.text += fmt.Sprintf("\nannotated screenshot: %s (%d refs boxed%s)", out, drawn, size(img))
	}
	return res, nil
}

// snapshotHead is the snapshot's first line, which names the tab by ID.
var snapshotHead = regexp.MustCompile(`(?m)^Tab t(\d+):`)

// firstLabels keeps the n lowest-numbered refs.
func firstLabels(all map[int64]string, n int) map[int64]string {
	out := map[int64]string{}
	for id, ref := range all {
		if k, _ := strconv.Atoi(strings.TrimPrefix(ref, "@e")); k <= n {
			out[id] = ref
		}
	}
	return out
}

// optTarget reads an optional element argument.
func (s *session) optTarget(args []string, shape string) (browser.Target, error) {
	switch len(args) {
	case 0:
		return browser.Target{}, nil
	case 1:
		return s.target(args[0])
	}
	return browser.Target{}, usage(shape)
}

func cmdText(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	t, err := s.optTarget(args, "text [@eN|selector]")
	if err != nil {
		return result{}, err
	}
	text, _, err := s.b.Extract(ctx, "", t, false, false, 0)
	return result{text: text, data: map[string]string{"text": text}}, err
}

func cmdHTML(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	t, err := s.optTarget(args, "html [@eN|selector]")
	if err != nil {
		return result{}, err
	}
	html, err := s.b.HTML(ctx, "", t)
	return result{text: html, data: map[string]string{"html": html}}, err
}

// acted reports an action, and where the page went if it navigated.
func (s *session) acted(ctx context.Context, what string, navsBefore int) result {
	note := s.b.Settle(ctx, "", navsBefore, 10*time.Second)
	text := what
	data := map[string]any{"done": what, "navigated": false}
	if s.b.Navs("") != navsBefore {
		_, _, url, _ := s.b.Page(ctx, "")
		text += " -> " + url + " (the page navigated: refs from before are stale)"
		data["navigated"], data["url"] = true, url
	}
	if note != "" {
		text += "\n" + note
	}
	return result{text: text, data: data}
}

func cmdClick(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 {
		return result{}, usage("click <@eN|selector>")
	}
	t, err := s.target(args[0])
	if err != nil {
		return result{}, err
	}
	before := s.b.Navs("")
	if err := s.b.Click(ctx, "", t, browser.ClickOptions{}); err != nil {
		return result{}, err
	}
	return s.acted(ctx, "Clicked "+args[0], before), nil
}

func cmdFill(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) < 2 {
		return result{}, usage("fill <@eN|selector> <text>")
	}
	t, err := s.target(args[0])
	if err != nil {
		return result{}, err
	}
	if err := s.b.Fill(ctx, "", t, strings.Join(args[1:], " ")); err != nil {
		return result{}, err
	}
	return result{text: "Filled " + args[0]}, nil
}

func cmdType(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) == 0 {
		return result{}, usage("type <text>")
	}
	text := strings.Join(args, " ")
	if err := s.b.Type(ctx, "", browser.Target{}, text, false); err != nil {
		return result{}, err
	}
	return result{text: fmt.Sprintf("Typed %d characters into the focused element", len([]rune(text)))}, nil
}

func cmdPress(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 {
		return result{}, usage("press <key> (Enter, Tab, Escape, ArrowDown, Control+A...)")
	}
	before := s.b.Navs("")
	if err := s.b.Press(ctx, "", browser.Target{}, args[0]); err != nil {
		return result{}, err
	}
	return s.acted(ctx, "Pressed "+args[0], before), nil
}

func cmdSelect(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) < 2 {
		return result{}, usage("select <@eN|selector> <value> [value...]")
	}
	t, err := s.target(args[0])
	if err != nil {
		return result{}, err
	}
	picked, err := s.b.Select(ctx, "", t, args[1:])
	if err != nil {
		return result{}, err
	}
	return result{text: "Selected " + strings.Join(picked, ", ") + " in " + args[0], data: map[string]any{"selected": picked}}, nil
}

func cmdHover(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 {
		return result{}, usage("hover <@eN|selector>")
	}
	t, err := s.target(args[0])
	if err != nil {
		return result{}, err
	}
	if err := s.b.Hover(ctx, "", t); err != nil {
		return result{}, err
	}
	return result{text: "Hovering over " + args[0]}, nil
}

func cmdScroll(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) > 1 {
		return result{}, usage("scroll [up|down|bottom|top|@eN|selector]")
	}
	where := "bottom"
	if len(args) == 1 {
		where = args[0]
	}
	var pos string
	var err error
	switch where {
	case "bottom", "top":
		y := "document.documentElement.scrollHeight"
		if where == "top" {
			y = "0"
		}
		if _, err = s.b.Evaluate(ctx, "", "window.scrollTo(0, "+y+")"); err == nil {
			pos, err = s.b.Scroll(ctx, "", browser.Target{}, 0, 0)
		}
	case "up", "down":
		var h json.RawMessage
		if h, err = s.b.Evaluate(ctx, "", "innerHeight"); err == nil {
			step, _ := strconv.ParseFloat(string(h), 64)
			step = max(step*0.8, 100)
			if where == "up" {
				step = -step
			}
			pos, err = s.b.Scroll(ctx, "", browser.Target{}, 0, step)
		}
	default:
		var t browser.Target
		if t, err = s.target(where); err == nil {
			pos, err = s.b.Scroll(ctx, "", t, 0, 0)
		}
	}
	if err != nil {
		return result{}, err
	}
	return result{text: "Scrolled " + where + ": " + pos}, nil
}

func cmdWait(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args, "--timeout")
	if err != nil {
		return result{}, err
	}
	if err := only(f, "--timeout", "--load", "--networkidle"); err != nil {
		return result{}, err
	}
	o := browser.WaitOptions{Timeout: 15 * time.Second}
	if v, ok := f["--timeout"]; ok {
		ms, err := strconv.Atoi(v)
		if err != nil || ms <= 0 {
			return result{}, errors.New("--timeout takes milliseconds, like --timeout 5000")
		}
		o.Timeout = time.Duration(ms) * time.Millisecond
	}
	_, load := f["--load"]
	_, idle := f["--networkidle"]
	switch {
	case load && len(rest) == 0:
		return s.waitLoad(ctx, o.Timeout)
	case idle && len(rest) == 0:
		o.NetworkIdle = true
	case len(rest) == 1 && !load && !idle:
		if ms, err := strconv.Atoi(rest[0]); err == nil {
			if ms < 0 || ms > 120000 {
				return result{}, errors.New("wait takes 0 to 120000 ms")
			}
			o.Delay = time.Duration(ms) * time.Millisecond
		} else {
			t, err := s.target(rest[0])
			if err != nil {
				return result{}, err
			}
			if t.Ref != "" {
				return result{}, errors.New("wait takes a CSS selector, not a ref: a ref names an element that is already there")
			}
			o.Selector = t.Selector
		}
	default:
		return result{}, usage("wait <selector|ms|--load|--networkidle> [--timeout ms]")
	}
	msg, err := s.b.Wait(ctx, "", o)
	if err != nil {
		return result{}, err
	}
	if o.Delay > 0 || len(rest) == 1 && o.Selector == "" {
		msg = fmt.Sprintf("Waited %dms", o.Delay.Milliseconds())
	}
	return result{text: msg}, nil
}

// waitLoad waits for the active page's load event.
func (s *session) waitLoad(ctx context.Context, timeout time.Duration) (result, error) {
	start := time.Now()
	for {
		v, err := s.b.Evaluate(ctx, "", "document.readyState")
		if err == nil && string(v) == `"complete"` {
			return result{text: fmt.Sprintf("page loaded (waited %s)", time.Since(start).Round(10*time.Millisecond))}, nil
		}
		if time.Since(start) > timeout {
			return result{}, fmt.Errorf("the page was still loading after %s; wait longer with --timeout <ms>", timeout)
		}
		select {
		case <-ctx.Done():
			return result{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// jsText prints a script's value: a string as it is, the rest as JSON.
func jsText(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	if len(v) == 0 {
		return "undefined"
	}
	return string(v)
}

func cmdJS(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) == 0 {
		return result{}, usage("js \"<expression>\"")
	}
	v, err := s.b.Evaluate(ctx, "", strings.Join(args, " "))
	if err != nil {
		return result{}, err
	}
	return result{text: jsText(v), data: map[string]json.RawMessage{"value": v}}, nil
}

func cmdEval(ctx context.Context, s *session, r *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 || r.Script == "" {
		return result{}, usage("eval <file.js> (the file's last expression is the result)")
	}
	v, err := s.b.Evaluate(ctx, "", r.Script)
	if err != nil {
		return result{}, err
	}
	return result{text: jsText(v), data: map[string]json.RawMessage{"value": v}}, nil
}

// imageFormat is the capture format for a file name.
func imageFormat(path string) (string, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", "":
		return "png", nil
	case ".jpg", ".jpeg":
		return "jpeg", nil
	case ".webp":
		return "webp", nil
	}
	return "", fmt.Errorf("%s: screenshots are .png, .jpg or .webp", path)
}

// size describes an image's dimensions, when it can be read.
func size(img []byte) string {
	c, _, err := image.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		return ""
	}
	return fmt.Sprintf(", %dx%d", c.Width, c.Height)
}

// withViewport runs fn with the active tab at v, then restores the
// session's viewport.
func (s *session) withViewport(ctx context.Context, v *browser.Viewport, fn func() error) error {
	if v == nil {
		return fn()
	}
	if err := s.b.SetViewport(ctx, "", v); err != nil {
		return err
	}
	err := fn()
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if rerr := s.b.SetViewport(cctx, "", s.viewport); err == nil {
		err = rerr
	}
	return err
}

func cmdScreenshot(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args, "--out", "--viewport", "--el")
	if err != nil {
		return result{}, err
	}
	if err := only(f, "--out", "--viewport", "--el", "--full"); err != nil {
		return result{}, err
	}
	out := f["--out"]
	if out == "" || len(rest) > 0 {
		return result{}, usage("screenshot [path] [--full] [--viewport WxH] [--el @eN|selector]")
	}
	format, err := imageFormat(out)
	if err != nil {
		return result{}, err
	}
	o := browser.ScreenshotOptions{Format: format, Mask: true}
	_, o.FullPage = f["--full"]
	if el := f["--el"]; el != "" {
		if o.Target, err = s.target(el); err != nil {
			return result{}, err
		}
	}
	var vp *browser.Viewport
	if v := f["--viewport"]; v != "" {
		p, err := browser.ParseViewport(v)
		if err != nil {
			return result{}, err
		}
		vp = &p
	}
	var img []byte
	err = s.withViewport(ctx, vp, func() error {
		var err error
		img, err = s.b.Screenshot(ctx, "", o)
		return err
	})
	if err != nil {
		return result{}, err
	}
	return result{text: "Screenshot saved: " + out + size(img), files: []local.File{{Path: out, Data: img}},
		data: map[string]any{"path": out, "bytes": len(img)}}, nil
}

// responsiveSizes are the viewports responsive captures.
var responsiveSizes = []browser.Viewport{
	{Name: "mobile", Width: 375, Height: 812, Mobile: true, Scale: 1},
	{Name: "tablet", Width: 768, Height: 1024, Mobile: true, Scale: 1},
	{Name: "desktop", Width: 1280, Height: 720, Scale: 1},
}

func cmdResponsive(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	f, _, err := flags(args, "--out")
	if err != nil {
		return result{}, err
	}
	tmpl := f["--out"]
	if !strings.Contains(tmpl, "{name}") {
		return result{}, usage("responsive [dir|prefix]")
	}
	var res result
	var paths []string
	for _, v := range responsiveSizes {
		v := v
		var img []byte
		err := s.withViewport(ctx, &v, func() error {
			time.Sleep(250 * time.Millisecond) // let the page lay itself out at the new size
			var err error
			img, err = s.b.Screenshot(ctx, "", browser.ScreenshotOptions{Format: "png", FullPage: true, Mask: true})
			return err
		})
		if err != nil {
			return result{}, fmt.Errorf("%s (%dx%d): %w", v.Name, v.Width, v.Height, err)
		}
		p := strings.ReplaceAll(tmpl, "{name}", v.Name)
		res.files = append(res.files, local.File{Path: p, Data: img})
		paths = append(paths, p)
		res.text += fmt.Sprintf("%s %dx%d: %s%s\n", v.Name, v.Width, v.Height, p, size(img))
	}
	res.text = strings.TrimRight(res.text, "\n")
	res.data = map[string]any{"paths": paths}
	return res, nil
}

func cmdPDF(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args, "--out")
	if err != nil {
		return result{}, err
	}
	if f["--out"] == "" || len(rest) > 0 {
		return result{}, usage("pdf [path]")
	}
	pdf, err := s.b.PDF(ctx, "")
	if err != nil {
		if s.lease.Headed {
			return result{}, fmt.Errorf("%w (Chrome prints to PDF only when headless; unset OPENBASE_LOCAL_HEADED)", err)
		}
		return result{}, err
	}
	return result{text: fmt.Sprintf("PDF saved: %s (%d KB)", f["--out"], (len(pdf)+1023)/1024), files: []local.File{{Path: f["--out"], Data: pdf}},
		data: map[string]any{"path": f["--out"], "bytes": len(pdf)}}, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func cmdConsole(_ context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args)
	if err != nil {
		return result{}, err
	}
	if err := only(f, "--errors", "--warnings", "--clear"); err != nil || len(rest) > 0 {
		return result{}, usage("console [--errors] [--warnings] [--clear]")
	}
	var levels map[string]bool
	what := "console messages"
	if _, ok := f["--errors"]; ok {
		levels = map[string]bool{"error": true, "exception": true}
		what = "console errors"
	}
	if _, ok := f["--warnings"]; ok {
		if levels == nil {
			levels = map[string]bool{}
			what = "console warnings"
		} else {
			what = "console errors and warnings"
		}
		levels["warning"] = true
	}
	entries, mark := s.b.Logs(s.logMark, levels, 500)
	tabs, _ := s.b.Tabs()
	var b strings.Builder
	for _, e := range entries {
		if len(tabs) > 1 {
			b.WriteString("tab " + tabNumber(e.Tab) + " ")
		}
		b.WriteString("[" + e.Level + "] " + clip(e.Text, 600))
		if e.URL != "" {
			fmt.Fprintf(&b, " (%s:%d)", redact.URL(e.URL), e.Line)
		}
		b.WriteString("\n")
	}
	text := strings.TrimRight(b.String(), "\n")
	if text == "" {
		text = "no " + what
	}
	if _, ok := f["--clear"]; ok {
		s.logMark = mark
		text += "\n(cleared: console shows only newer messages)"
	}
	if entries == nil {
		entries = []browser.LogEntry{}
	}
	return result{text: text, data: map[string]any{"messages": entries}}, nil
}

type requestRow struct {
	Method   string  `json:"method"`
	URL      string  `json:"url"`
	Status   int     `json:"status,omitempty"`
	Failure  string  `json:"failure,omitempty"`
	Type     string  `json:"type,omitempty"`
	Bytes    int64   `json:"bytes,omitempty"`
	Duration float64 `json:"durationMs,omitempty"`
	Tab      string  `json:"tab"`
}

func cmdNetwork(_ context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args)
	if err != nil {
		return result{}, err
	}
	if err := only(f, "--failed", "--clear"); err != nil || len(rest) > 0 {
		return result{}, usage("network [--failed] [--clear]")
	}
	_, failed := f["--failed"]
	reqs, mark := s.b.Requests(browser.NetworkFilter{After: s.netMark, FailedOnly: failed, Limit: 500})
	rows := []requestRow{}
	var b strings.Builder
	for _, r := range reqs {
		row := requestRow{Method: r.Method, URL: redact.URL(r.URL), Status: r.Status, Type: r.Type, Bytes: r.Bytes, Duration: r.DurationMs, Tab: tabNumber(r.Tab)}
		state := strconv.Itoa(r.Status)
		switch {
		case r.Canceled:
			state, row.Failure = "canceled", "canceled"
		case r.Failure != "":
			state, row.Failure = "FAILED "+r.Failure, r.Failure
		}
		rows = append(rows, row)
		fmt.Fprintf(&b, "%s %s %s %s", r.Method, state, strings.ToLower(r.Type), clip(row.URL, 300))
		if r.DurationMs > 0 {
			fmt.Fprintf(&b, " %.0fms", r.DurationMs)
		}
		if r.Bytes > 0 {
			fmt.Fprintf(&b, " %s", kb(r.Bytes))
		}
		b.WriteString("\n")
	}
	text := strings.TrimRight(b.String(), "\n")
	if text == "" {
		text = "no requests"
		if failed {
			text = "no failed requests"
		}
	}
	if _, ok := f["--clear"]; ok {
		s.netMark = mark
		text += "\n(cleared: network shows only newer requests)"
	}
	return result{text: text, data: map[string]any{"requests": rows}}, nil
}

func kb(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	return fmt.Sprintf("%.1fKB", float64(n)/1024)
}

func cmdPerf(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 0 {
		return result{}, usage("perf")
	}
	m, err := s.b.PageMetrics(ctx, "")
	if err != nil {
		return result{}, err
	}
	text := fmt.Sprintf("ttfb %.0fms  domContentLoaded %.0fms  load %.0fms  fcp %.0fms  lcp %.0fms  cls %.3f\nlong tasks %d (longest %.0fms, blocking %.0fms)  requests %d (%d failed)  transfer %s",
		m.TTFB, m.DOMContentLoaded, m.Load, m.FCP, m.LCP, m.CLS, m.LongTasks, m.LongestTask, m.TotalBlockingTime, m.Requests, m.FailedRequests, kb(m.TransferBytes))
	return result{text: text, data: m}, nil
}

func cmdCookies(ctx context.Context, s *session, r *local.RunRequest, args []string) (result, error) {
	if len(args) > 0 && args[0] == "import" {
		return cmdCookiesImport(ctx, s, r, args[1:])
	}
	f, rest, err := flags(args)
	if err != nil {
		return result{}, err
	}
	if err := only(f, "--values"); err != nil || len(rest) > 0 {
		return result{}, usage("cookies [--values] | cookies import <file> | cookies import --from chrome|edge|brave [--domain example.com]")
	}
	_, values := f["--values"]
	cs, err := s.b.Cookies(ctx)
	if err != nil {
		return result{}, err
	}
	var b strings.Builder
	for i, c := range cs {
		fmt.Fprintf(&b, "%s  %s%s", c.Name, c.Domain, c.Path)
		for _, flag := range []struct {
			on   bool
			name string
		}{{c.HTTPOnly, "httpOnly"}, {c.Secure, "secure"}, {c.Session, "session"}} {
			if flag.on {
				b.WriteString("  " + flag.name)
			}
		}
		if values {
			b.WriteString("  = " + c.Value)
		} else {
			fmt.Fprintf(&b, "  (value: %d chars)", len(c.Value))
			cs[i].Value = ""
		}
		b.WriteString("\n")
	}
	text := strings.TrimRight(b.String(), "\n")
	if text == "" {
		text = "no cookies in this session"
	} else if !values {
		text += "\n(values hidden; --values shows them)"
	}
	if cs == nil {
		cs = []browser.Cookie{}
	}
	return result{text: text, data: map[string]any{"cookies": cs}}, nil
}

type tabRow struct {
	N      string `json:"tab"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Active bool   `json:"active"`
}

func (t tabRow) line() string {
	mark := " "
	if t.Active {
		mark = "*"
	}
	return fmt.Sprintf("%s %s  %s  %s", mark, t.N, t.URL, strconv.Quote(clip(t.Title, 80)))
}

func (s *session) tabRows() []tabRow {
	tabs, active := s.b.Tabs()
	rows := []tabRow{}
	for _, t := range tabs {
		rows = append(rows, tabRow{N: tabNumber(t.ID), URL: t.URL, Title: t.Title, Active: t.ID == active})
	}
	return rows
}

func cmdTabs(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 0 {
		return result{}, usage("tabs")
	}
	s.b.RefreshTabs(ctx)
	rows := s.tabRows()
	var lines []string
	for _, r := range rows {
		lines = append(lines, r.line())
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "no tabs: `openbase b newtab [url]` or `openbase b goto <url>` opens one"
	}
	return result{text: text, data: map[string]any{"tabs": rows}}, nil
}

func tabID(arg string) string { return "t" + strings.TrimPrefix(arg, "t") }

func cmdTab(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 {
		return result{}, usage("tab <n> (numbers from `openbase b tabs`)")
	}
	if err := s.b.SwitchTab(ctx, tabID(args[0])); err != nil {
		return result{}, err
	}
	_, title, url, _ := s.b.Page(ctx, "")
	return result{text: fmt.Sprintf("Switched to tab %s: %s %s", tabNumber(args[0]), url, strconv.Quote(title))}, nil
}

func cmdNewTab(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) > 1 {
		return result{}, usage("newtab [url]")
	}
	id, err := s.b.NewTab(ctx, "about:blank")
	if err != nil {
		return result{}, err
	}
	if s.viewport != nil {
		if err := s.b.SetViewport(ctx, id, s.viewport); err != nil {
			return result{}, err
		}
	}
	verb := "Opened tab " + tabNumber(id) + ":"
	if len(args) == 0 {
		return result{text: verb + " about:blank", data: map[string]string{"tab": tabNumber(id)}}, nil
	}
	note, err := s.b.Navigate(ctx, id, NormalizeURL(args[0]), 30*time.Second)
	if err != nil {
		return result{}, err
	}
	return s.landed(ctx, verb, note), nil
}

func cmdCloseTab(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) > 1 {
		return result{}, usage("closetab [n]")
	}
	_, id := s.b.Tabs()
	if len(args) == 1 {
		id = tabID(args[0])
	}
	if id == "" {
		return result{}, errors.New("no tab is open")
	}
	if err := s.b.CloseTab(ctx, id); err != nil {
		return result{}, err
	}
	delete(s.refs, id)
	delete(s.prev, id)
	tabs, active := s.b.Tabs()
	text := "Closed tab " + tabNumber(id)
	switch {
	case len(tabs) == 0:
		text += "; no tabs left: `openbase b goto <url>` or `openbase b newtab` opens one"
	case active != "":
		text += "; active tab is " + tabNumber(active)
	}
	return result{text: text}, nil
}

func cmdViewport(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 1 {
		return result{}, usage("viewport <WxH|mobile|tablet|desktop|reset>")
	}
	if args[0] == "reset" {
		s.viewport = nil
	} else {
		v, err := browser.ParseViewport(args[0])
		if err != nil {
			return result{}, err
		}
		s.viewport = &v
	}
	tabs, _ := s.b.Tabs()
	for _, t := range tabs {
		if err := s.b.SetViewport(ctx, t.ID, s.viewport); err != nil {
			return result{}, err
		}
	}
	if s.viewport == nil {
		return result{text: "Viewport reset to the browser window's size"}, nil
	}
	return result{text: fmt.Sprintf("Viewport %dx%d for this session's tabs", s.viewport.Width, s.viewport.Height)}, nil
}
