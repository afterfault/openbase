// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/cookies"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/logins"
	"github.com/afterfault/openbase/internal/onscreen"
)

// restore writes a saved login into a new browser context, from its first
// tab, and leaves that tab blank.
func restore(ctx context.Context, b *browser.Browser, st browser.State) error {
	if err := b.SetStateCookies(ctx, st.Cookies, false); err != nil {
		return err
	}
	if len(st.Origins) == 0 {
		return nil
	}
	_, tab := b.Tabs()
	if err := b.RestoreLocalStorage(ctx, tab, st.Origins); err != nil {
		return err
	}
	_, err := b.Navigate(ctx, tab, "about:blank", 10*time.Second)
	return err
}

// save writes what changed in the session's cookies and storage to its
// login profile. A failure is logged: the command it follows succeeded. It
// returns a note for the command's output the first time the session
// writes a login profile unencrypted.
func (s *session) save(ctx context.Context) (note string) {
	list, err := s.b.StateCookies(ctx)
	if err != nil {
		s.h.logger.Warn("read the session's cookies for its login profile", "session", s.name, "err", err)
		return ""
	}
	after := browser.State{Cookies: list, Origins: s.b.LocalStorage(ctx)}
	changed, err := logins.Update(s.h.dir, s.login, s.synced, after)
	if err != nil {
		s.h.logger.Warn("save login profile", "profile", s.login, "err", err)
		return ""
	}
	if why := logins.Plain(); changed && why != "" && !s.plainNoted {
		s.plainNoted = true
		note = "note: login profile " + s.login + " saved unencrypted: " + why
	}
	// Origins no tab shows now keep what was synced for them.
	merged := after.Origins
	for _, o := range s.synced.Origins {
		found := false
		for _, n := range after.Origins {
			found = found || n.Origin == o.Origin
		}
		if !found {
			merged = append(merged, o)
		}
	}
	s.synced = browser.State{Cookies: after.Cookies, Origins: merged}
	return note
}

// dialogNote says how a dialog was answered.
func dialogNote(d browser.DialogRecord) string {
	verb := "dismissed"
	if d.Accepted {
		verb = "accepted"
		if d.Type == "prompt" {
			verb += " with " + strconv.Quote(d.Prompt)
		}
	}
	return fmt.Sprintf("note: %s dialog %s was %s (change with `openbase b dialog accept|dismiss`)", d.Type, strconv.Quote(clip(d.Message, 300)), verb)
}

func cmdUpload(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) < 2 {
		return result{}, usage("upload <@eN|selector> <file>...")
	}
	t, err := s.target(args[0])
	if err != nil {
		return result{}, err
	}
	if err := s.b.SetFiles(ctx, "", t, args[1:]); err != nil {
		return result{}, err
	}
	files, err := s.b.InputFiles(ctx, "", t)
	if err != nil {
		return result{}, err
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, fmt.Sprintf("%s (%d bytes)", f.Name, f.Size))
	}
	if files == nil {
		files = []browser.UploadedFile{}
	}
	return result{text: fmt.Sprintf("Uploaded to %s: %s", args[0], strings.Join(names, ", ")), data: map[string]any{"files": files}}, nil
}

// cmdDialog sets how the session answers JavaScript dialogs, answers one
// that is open, or lists the dialogs answered.
func cmdDialog(ctx context.Context, s *session, r *local.RunRequest, args []string) (result, error) {
	switch r.Args[0] {
	case "dialog-accept":
		args = append([]string{"accept"}, args...)
	case "dialog-dismiss":
		args = append([]string{"dismiss"}, args...)
	}
	if len(args) == 0 || args[0] == "--clear" || args[0] == "list" {
		list := s.b.Dialogs(0)
		if len(args) > 0 && args[0] == "--clear" {
			s.b.ClearDialogs()
		}
		var b strings.Builder
		for _, d := range list {
			verb := "dismissed"
			if d.Accepted {
				verb = "accepted"
			}
			fmt.Fprintf(&b, "%s  tab %s  %s %s  %s", d.At.Format("15:04:05"), tabNumber(d.Tab), d.Type, strconv.Quote(clip(d.Message, 300)), verb)
			if d.Prompt != "" {
				b.WriteString(" with " + strconv.Quote(d.Prompt))
			}
			b.WriteString("\n")
		}
		policy := "accept"
		if !s.dialog.Accept {
			policy = "dismiss"
		}
		text := strings.TrimRight(b.String(), "\n")
		if text == "" {
			text = "no dialogs yet"
		}
		text += "\n(dialogs are answered as they open: " + policy + ")"
		if list == nil {
			list = []browser.DialogRecord{}
		}
		return result{text: text, data: map[string]any{"dialogs": list, "policy": policy}}, nil
	}
	switch args[0] {
	case "accept":
		s.dialog = browser.DialogAnswer{Accept: true, Prompt: strings.Join(args[1:], " ")}
	case "dismiss":
		if len(args) > 1 {
			return result{}, usage("dialog dismiss")
		}
		s.dialog = browser.DialogAnswer{}
	default:
		return result{}, usage("dialog [accept [text] | dismiss | --clear]")
	}
	s.b.AnswerDialogs(&s.dialog)
	text := "Dialogs are now dismissed as they open."
	if s.dialog.Accept {
		text = "Dialogs are now accepted as they open"
		if s.dialog.Prompt != "" {
			text += "; a prompt gets " + strconv.Quote(s.dialog.Prompt)
		}
		text += "."
	}
	// A dialog left open from before the policy (none opens while one is
	// set) is answered now.
	if _, _, _, open := s.b.Page(ctx, ""); open != nil {
		if err := s.b.HandleDialog(ctx, "", s.dialog.Accept, s.dialog.Prompt); err != nil {
			return result{}, err
		}
		text += fmt.Sprintf(" Answered the open %s dialog %s.", open.Type, strconv.Quote(clip(open.Message, 300)))
	}
	return result{text: text + " Each command notes the dialogs it met.", data: map[string]any{"accept": s.dialog.Accept, "prompt": s.dialog.Prompt}}, nil
}

// cmdDiff loads two pages in tabs of their own and compares their text.
func cmdDiff(ctx context.Context, s *session, _ *local.RunRequest, args []string) (result, error) {
	if len(args) != 2 {
		return result{}, usage("diff <url1> <url2>")
	}
	_, active := s.b.Tabs()
	var texts [2]string
	for i, raw := range args {
		u := NormalizeURL(raw)
		id, err := s.b.NewTab(ctx, "about:blank")
		if err != nil {
			return result{}, err
		}
		_, err = s.b.Navigate(ctx, id, u, 30*time.Second)
		if err == nil {
			texts[i], _, err = s.b.Extract(ctx, id, browser.Target{}, false, false, 0)
		}
		_ = s.b.CloseTab(ctx, id)
		if err != nil {
			return result{}, fmt.Errorf("%s: %w", u, err)
		}
	}
	if active != "" {
		_ = s.b.SwitchTab(ctx, active)
	}
	a, b := NormalizeURL(args[0]), NormalizeURL(args[1])
	if texts[0] == texts[1] {
		return result{text: "no differences: both pages show the same text", data: map[string]any{"same": true, "diff": ""}}, nil
	}
	d, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{A: difflib.SplitLines(texts[0] + "\n"), B: difflib.SplitLines(texts[1] + "\n"),
		FromFile: a, ToFile: b, Context: 2})
	d = strings.TrimRight(d, "\n")
	return result{text: d, data: map[string]any{"same": false, "diff": d}}, nil
}

// parseTimeout reads a duration: 90s, 5m, or a number of seconds.
func parseTimeout(v string, def, most time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		n, nerr := strconv.Atoi(v)
		if nerr != nil {
			return 0, fmt.Errorf("--timeout %s: give a duration such as 90s or 5m", v)
		}
		d = time.Duration(n) * time.Second
	}
	if d <= 0 || d > most {
		return 0, fmt.Errorf("--timeout must be between 1s and %s", most)
	}
	return d, nil
}

// cmdHandoff gives the session to the person in a window on their screen
// and takes it back, with what they did, once they are done.
func cmdHandoff(ctx context.Context, s *session, r *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args, "--timeout")
	if err != nil {
		return result{}, err
	}
	if err := only(f, "--timeout"); err != nil || len(rest) > 1 {
		return result{}, usage("handoff [url] [--timeout 10m]")
	}
	timeout, err := parseTimeout(f["--timeout"], 10*time.Minute, time.Hour)
	if err != nil {
		return result{}, err
	}
	_, _, current, _ := s.b.Page(ctx, "")
	target := current
	if len(rest) == 1 {
		target = NormalizeURL(rest[0])
	}
	if target == "" || strings.HasPrefix(target, "about:") {
		return result{}, errors.New("the session has no page to hand over: give one, as in `openbase b handoff https://example.com/login`")
	}
	list, err := s.b.StateCookies(ctx)
	if err != nil {
		return result{}, err
	}
	state := browser.State{Cookies: list, Origins: s.b.LocalStorage(ctx)}
	w, err := onscreen.Open(ctx, s.client, s.profile, r.Browser, s.h.logger)
	if err != nil {
		return result{}, err
	}
	defer w.Close(ctx)
	ch := make(chan struct{})
	s.h.mu.Lock()
	s.handback = ch
	s.h.mu.Unlock()
	defer func() {
		s.h.mu.Lock()
		if s.handback == ch {
			s.handback = nil
		}
		s.h.mu.Unlock()
	}()
	res, err := w.Handoff(ctx, onscreen.HandoffOptions{URL: target, State: state, Timeout: timeout, Handback: ch, TestClick: r.TestClick})
	if err != nil {
		return result{}, fmt.Errorf("handoff: %w", err)
	}
	if err := s.b.SetStateCookies(ctx, res.State.Cookies, true); err != nil {
		return result{}, fmt.Errorf("take back the window's cookies: %w", err)
	}
	if err := s.openTab(ctx); err != nil {
		return result{}, err
	}
	_, active := s.b.Tabs()
	if err := s.b.RestoreLocalStorage(ctx, active, res.State.Origins); err != nil {
		return result{}, fmt.Errorf("take back the window's storage: %w", err)
	}
	back := res.URL
	if back == "" || strings.HasPrefix(back, "about:") {
		back = target
	}
	note, err := s.b.Navigate(ctx, active, back, 30*time.Second)
	if err != nil {
		return result{}, err
	}
	how := map[string]string{
		"done":     "the person clicked Done",
		"handback": "`openbase b handback` ended it",
		"closed":   "the person closed the window",
		"timeout":  "no one handed back within " + timeout.String() + "; what the window held is taken back anyway",
	}[res.How]
	out := s.landed(ctx, fmt.Sprintf("Handed back after %s (%s). The session kept the window's %d cookie(s); refs from before are stale.\nNow at", res.Waited.Round(time.Second), how, len(res.State.Cookies)), note)
	out.data = map[string]any{"how": res.How, "waitedSeconds": int(res.Waited.Seconds()), "cookies": len(res.State.Cookies), "page": out.data}
	return out, nil
}

// browserNames are the browsers cookie import reads, by --from.
var browserNames = map[string]string{"chrome": "Chrome", "edge": "Edge", "chromium": "Chromium"}

// cmdCookiesImport copies cookies into the session: from a file the agent
// names, or, with the person's consent each time, from their own browser.
func cmdCookiesImport(ctx context.Context, s *session, r *local.RunRequest, args []string) (result, error) {
	f, rest, err := flags(args, "--from", "--domain", "--user-data-dir", "--browser-profile", "--timeout")
	if err != nil {
		return result{}, err
	}
	if err := only(f, "--from", "--domain", "--user-data-dir", "--browser-profile", "--timeout"); err != nil {
		return result{}, err
	}
	var domains []string
	for _, d := range strings.Split(f["--domain"], ",") {
		if strings.TrimSpace(d) == "" {
			continue
		}
		// localhost (a dev server) is a public suffix to Domain, but names
		// exactly one site.
		dom, err := "localhost", error(nil)
		if strings.ToLower(strings.TrimSpace(d)) != "localhost" {
			dom, err = cookies.Domain(d)
		}
		if err != nil {
			return result{}, err
		}
		domains = append(domains, dom)
	}
	from, fromSet := f["--from"]
	if !fromSet {
		if len(rest) != 1 || r.Script == "" {
			return result{}, usage("cookies import <file> [--domain example.com] | cookies import --from chrome|edge [--domain example.com]")
		}
		return importFile(ctx, s, rest[0], r.Script, domains)
	}
	if len(rest) > 0 {
		return result{}, errors.New("give either a file or --from, not both")
	}
	name, ok := browserNames[from]
	if !ok {
		return result{}, fmt.Errorf("--from %s: use chrome, edge or chromium", from)
	}
	timeout, err := parseTimeout(f["--timeout"], 2*time.Minute, 10*time.Minute)
	if err != nil {
		return result{}, err
	}
	sub := f["--browser-profile"]
	if sub == "" {
		sub = "Default"
	}
	if strings.ContainsAny(sub, "/\\") || sub == ".." || sub == "." {
		return result{}, errors.New("--browser-profile names a profile directory inside the browser's user data directory, such as Default or Profile 1")
	}
	var profileDir string
	if udd := f["--user-data-dir"]; udd != "" {
		profileDir = filepath.Join(udd, sub)
	} else {
		def, err := cookies.DefaultProfile(from)
		if err != nil {
			return result{}, err
		}
		profileDir = filepath.Join(filepath.Dir(def), sub)
	}
	sites, err := cookies.Census(ctx, profileDir, domains)
	if err != nil {
		if errors.Is(err, cookies.ErrLocked) {
			return result{}, fmt.Errorf("%s keeps its cookie file locked while it runs: quit %s and run this again, or sign in by hand with `openbase b handoff <url>`", name, name)
		}
		return result{}, fmt.Errorf("read %s's cookie list in %s: %w", name, profileDir, err)
	}
	total, unreadable := 0, 0
	offer := make([]onscreen.ConsentDomain, 0, len(sites))
	census := make([]map[string]any, 0, len(sites))
	var lines []string
	for _, st := range sites {
		total += st.Cookies
		unreadable += st.Unreadable
		if st.Cookies > 0 && len(offer) < 200 {
			offer = append(offer, onscreen.ConsentDomain{Domain: st.Domain, Cookies: st.Cookies, Unreadable: st.Unreadable, Why: st.Why})
		}
		census = append(census, map[string]any{"domain": st.Domain, "cookies": st.Cookies, "unreadable": st.Unreadable, "why": st.Why})
		line := fmt.Sprintf("  %s: %d cookie(s)", st.Domain, st.Cookies)
		if st.Unreadable > 0 {
			line += fmt.Sprintf(", %d cannot be read here: %s", st.Unreadable, st.Why)
		}
		if len(lines) < 20 {
			lines = append(lines, line)
		}
	}
	if len(sites) > len(lines) {
		lines = append(lines, fmt.Sprintf("  ...and %d more site(s)", len(sites)-len(lines)))
	}
	if total == 0 {
		what := "any site"
		if len(domains) > 0 {
			what = strings.Join(domains, ", ")
		}
		return result{text: fmt.Sprintf("Nothing to import: %s's profile %s has no cookies for %s. Nothing was asked or copied.", name, profileDir, what),
			data: map[string]any{"imported": 0, "census": census}}, nil
	}
	if total == unreadable {
		return result{}, fmt.Errorf("none of the %d cookie(s) can be read by another program on this computer:\n%s\nsign in by hand instead: `openbase b handoff <url>` opens the site in a window, and the session keeps the login", total, strings.Join(lines, "\n"))
	}
	targetText := fmt.Sprintf("the agent's browser session %q on this computer (not saved)", s.name)
	if s.login != "" {
		targetText = fmt.Sprintf("the agent's browser session %q and its saved login profile %q on this computer", s.name, s.login)
	}
	var notes []string
	if unreadable > 0 {
		notes = append(notes, fmt.Sprintf("%d of these cookies use encryption only %s itself can undo; they stay behind.", unreadable, name))
	}
	w, err := onscreen.OpenConsent(ctx, s.client, s.profile, r.Browser, s.h.logger)
	if err != nil {
		return result{}, err
	}
	answer, err := w.Consent(ctx, onscreen.ConsentRequest{Browser: name, Source: profileDir, Target: targetText, Domains: offer, Notes: notes, Timeout: timeout, TestClick: r.TestClick})
	w.Close(ctx)
	if err != nil {
		return result{}, fmt.Errorf("consent page: %w", err)
	}
	summary := "the consent page showed:\n" + strings.Join(lines, "\n")
	switch answer.How {
	case "deny":
		return result{notes: []string{summary}}, errors.New("the person denied the import on the consent page: nothing was copied")
	case "timeout":
		return result{notes: []string{summary}}, fmt.Errorf("no answer on the consent page within %s: nothing was copied", timeout)
	case "closed":
		return result{notes: []string{summary}}, errors.New("the consent page was closed without an answer: nothing was copied")
	}
	list, skipped, err := cookies.ReadSites(ctx, cookies.Source{Browser: from, Profile: profileDir}, answer.Domains)
	if err != nil {
		if errors.Is(err, cookies.ErrLocked) {
			return result{}, fmt.Errorf("%s locked its cookie file after the person allowed the import: quit %s and run it again", name, name)
		}
		return result{}, fmt.Errorf("read the allowed cookies: %w", err)
	}
	if err := s.b.SetCookies(ctx, cookies.Params(list)); err != nil {
		return result{}, err
	}
	text := fmt.Sprintf("Imported %d cookie(s) for %s from %s, as the person allowed.", len(list), strings.Join(answer.Domains, ", "), name)
	reasons := make([]string, 0, len(skipped))
	left := 0
	for why, n := range skipped {
		reasons = append(reasons, fmt.Sprintf("%d: %s", n, why))
		left += n
	}
	sort.Strings(reasons)
	if left > 0 {
		text += fmt.Sprintf("\n%d could not be read (%s): sign in to those sites with `openbase b handoff <url>` instead.", left, strings.Join(reasons, "; "))
	}
	return result{text: text, data: map[string]any{"imported": len(list), "domains": answer.Domains, "unreadable": left, "census": census}}, nil
}

// importFile writes the cookies (and a Playwright storage state's
// localStorage) of a file into the session.
func importFile(ctx context.Context, s *session, name, content string, domains []string) (result, error) {
	st, err := parseCookieFile(content)
	if err != nil {
		return result{}, fmt.Errorf("%s: %w", name, err)
	}
	if len(domains) > 0 {
		var kept []browser.StateCookie
		for _, c := range st.Cookies {
			for _, d := range domains {
				if cookies.Matches(c.Domain, d) {
					kept = append(kept, c)
					break
				}
			}
		}
		st.Cookies = kept
		var origins []browser.OriginStorage
		for _, o := range st.Origins {
			host := strings.TrimPrefix(strings.TrimPrefix(o.Origin, "https://"), "http://")
			host = strings.Split(host, ":")[0]
			for _, d := range domains {
				if cookies.Matches(host, d) {
					origins = append(origins, o)
					break
				}
			}
		}
		st.Origins = origins
	}
	if err := s.b.SetStateCookies(ctx, st.Cookies, false); err != nil {
		return result{}, err
	}
	if len(st.Origins) > 0 {
		_, prev := s.b.Tabs()
		id, err := s.b.NewTab(ctx, "about:blank")
		if err != nil {
			return result{}, err
		}
		err = s.b.RestoreLocalStorage(ctx, id, st.Origins)
		_ = s.b.CloseTab(ctx, id)
		if prev != "" {
			_ = s.b.SwitchTab(ctx, prev)
		}
		if err != nil {
			return result{}, err
		}
	}
	per := map[string]int{}
	for _, c := range st.Cookies {
		per[strings.TrimPrefix(c.Domain, ".")]++
	}
	keys := make([]string, 0, len(per))
	for k := range per {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s (%d)", k, per[k]))
	}
	text := fmt.Sprintf("Imported %d cookie(s) from %s", len(st.Cookies), name)
	if len(parts) > 0 {
		text += ": " + strings.Join(parts, ", ")
	}
	if len(st.Origins) > 0 {
		text += fmt.Sprintf("; and the localStorage of %d site(s)", len(st.Origins))
	}
	return result{text: text, data: map[string]any{"imported": len(st.Cookies), "domains": per, "origins": len(st.Origins)}}, nil
}

// parseCookieFile reads cookies from JSON (a list of cookies as browsers'
// cookie export extensions, Puppeteer and CDP write them, or a Playwright
// storage state) or from a Netscape cookies.txt file. Errors never quote a
// value.
func parseCookieFile(content string) (browser.State, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(content, "\ufeff"))
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		return parseCookieJSON([]byte(trimmed))
	}
	return parseNetscape(trimmed)
}

type jsonCookie struct {
	Name           string   `json:"name"`
	Value          string   `json:"value"`
	Domain         string   `json:"domain"`
	Host           string   `json:"host"`
	Path           string   `json:"path"`
	Expires        *float64 `json:"expires"`
	ExpirationDate *float64 `json:"expirationDate"`
	HTTPOnly       bool     `json:"httpOnly"`
	Secure         bool     `json:"secure"`
	Session        bool     `json:"session"`
	SameSite       string   `json:"sameSite"`
	HostOnly       *bool    `json:"hostOnly"`
}

func parseCookieJSON(b []byte) (browser.State, error) {
	var st browser.State
	var list []jsonCookie
	if b[0] == '{' {
		var v struct {
			Cookies []jsonCookie `json:"cookies"`
			Origins []struct {
				Origin       string `json:"origin"`
				LocalStorage []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"localStorage"`
			} `json:"origins"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return st, errors.New("not a cookie list or storage state: the JSON does not parse")
		}
		list = v.Cookies
		for _, o := range v.Origins {
			origin := browser.OriginStorage{Origin: strings.TrimSuffix(o.Origin, "/")}
			for _, kv := range o.LocalStorage {
				origin.LocalStorage = append(origin.LocalStorage, [2]string{kv.Name, kv.Value})
			}
			st.Origins = append(st.Origins, origin)
		}
	} else if err := json.Unmarshal(b, &list); err != nil {
		return st, errors.New("not a cookie list: the JSON does not parse")
	}
	for i, c := range list {
		if c.Domain == "" {
			c.Domain = c.Host
		}
		if c.Name == "" || c.Domain == "" {
			return st, fmt.Errorf("cookie %d has no name or domain", i+1)
		}
		sc := browser.StateCookie{Name: c.Name, Value: c.Value, Domain: strings.ToLower(c.Domain), Path: c.Path, HTTPOnly: c.HTTPOnly, Secure: c.Secure}
		if sc.Path == "" {
			sc.Path = "/"
		}
		if c.HostOnly != nil {
			sc.Domain = strings.TrimPrefix(sc.Domain, ".")
			if !*c.HostOnly {
				sc.Domain = "." + sc.Domain
			}
		}
		exp := c.Expires
		if exp == nil {
			exp = c.ExpirationDate
		}
		if exp != nil && *exp > 0 && !c.Session {
			sc.Expires = *exp
		}
		switch strings.ToLower(c.SameSite) {
		case "lax":
			sc.SameSite = "Lax"
		case "strict":
			sc.SameSite = "Strict"
		case "none", "no_restriction":
			sc.SameSite = "None"
		}
		st.Cookies = append(st.Cookies, sc)
	}
	return st, nil
}

// parseNetscape reads cookies.txt: domain, include-subdomains, path,
// secure, expiry, name and value, tab-separated; #HttpOnly_ marks an
// HttpOnly cookie.
func parseNetscape(content string) (browser.State, error) {
	var st browser.State
	sc := bufio.NewScanner(strings.NewReader(content))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), "\r")
		httpOnly := false
		if strings.HasPrefix(line, "#HttpOnly_") {
			line, httpOnly = strings.TrimPrefix(line, "#HttpOnly_"), true
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) == 6 {
			f = append(f, "")
		}
		if len(f) != 7 {
			return st, fmt.Errorf("line %d is not a cookies.txt line (7 tab-separated fields)", n)
		}
		c := browser.StateCookie{Domain: strings.TrimPrefix(strings.ToLower(f[0]), "."), Path: f[2], Secure: strings.EqualFold(f[3], "TRUE"), Name: f[5], Value: f[6], HTTPOnly: httpOnly}
		if strings.EqualFold(f[1], "TRUE") {
			c.Domain = "." + c.Domain
		}
		if c.Domain == "" || c.Domain == "." || c.Name == "" {
			return st, fmt.Errorf("line %d has no domain or name", n)
		}
		exp, err := strconv.ParseFloat(f[4], 64)
		if err != nil {
			return st, fmt.Errorf("line %d: the expiry is not a number", n)
		}
		if exp > 0 {
			c.Expires = exp
		}
		if c.Path == "" {
			c.Path = "/"
		}
		st.Cookies = append(st.Cookies, c)
	}
	if err := sc.Err(); err != nil {
		return st, err
	}
	if len(st.Cookies) == 0 {
		return st, errors.New("no cookies in the file (expected JSON or a Netscape cookies.txt)")
	}
	return st, nil
}

// limitDepth keeps the snapshot lines at most depth levels below the
// outermost (0: the outermost only), as snapshot -d does.
func limitDepth(text string, depth int) string {
	lines := strings.Split(text, "\n")
	node := func(l string) (int, bool) {
		body := strings.TrimLeft(l, " ")
		if !strings.HasPrefix(body, "- ") && !strings.HasPrefix(body, "@e") {
			return 0, false
		}
		return len(l) - len(body), true
	}
	base := -1
	for _, l := range lines {
		if ind, ok := node(l); ok && (base < 0 || ind < base) {
			base = ind
		}
	}
	if base < 0 {
		return text
	}
	out := make([]string, 0, len(lines))
	hidden, skipping := 0, false
	for _, l := range lines {
		if ind, ok := node(l); ok {
			skipping = (ind-base)/2 > depth
		}
		if skipping {
			hidden++
			continue
		}
		out = append(out, l)
	}
	if hidden > 0 {
		out = append(out, fmt.Sprintf("(%d deeper line(s) hidden by -d %d)", hidden, depth))
	}
	return strings.Join(out, "\n")
}
