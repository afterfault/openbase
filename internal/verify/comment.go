// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// CommentOptions configure the PR comment.
type CommentOptions struct {
	// Dir is the proof folder.
	Dir string
	// ID tells this check's comment apart from others on the PR.
	ID string
	// ArtifactURL links the whole proof folder.
	ArtifactURL string
	// Links maps proof file names to URLs where each can be opened.
	Links map[string]string
}

var commentID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Marker is the hidden first line that finds this check's comment again.
func Marker(id string) string { return "<!-- openbase-verify:" + id + " -->" }

// Comment renders the PR comment for a proof folder: the claims table,
// timings and links to every file. Text from the check file and the page is
// escaped, so it can't add HTML, close the table, or mention anyone.
func Comment(o CommentOptions) (string, error) {
	if !commentID.MatchString(o.ID) {
		return "", errors.New("--id must be lower-case letters, digits, dots, dashes and underscores")
	}
	for name, u := range o.Links {
		if !safeLink(u) {
			return "", fmt.Errorf("the link for %s must be an https URL", name)
		}
	}
	if o.ArtifactURL != "" && !safeLink(o.ArtifactURL) {
		return "", errors.New("--artifact-url must be an https URL")
	}
	raw, err := os.ReadFile(filepath.Join(o.Dir, "manifest.json")) // #nosec G304 -- the proof folder the caller names
	if err != nil {
		return "", err
	}
	var m Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		return "", fmt.Errorf("manifest.json: %w", err)
	}
	var t Timings
	if b, err := os.ReadFile(filepath.Join(o.Dir, "timings.json")); err == nil { // #nosec G304 -- inside the proof folder
		_ = json.Unmarshal(b, &t)
	}
	ok := len(m.Claims) > 0
	for _, c := range m.Claims {
		ok = ok && c.Result == "pass"
	}
	verdict := "passed"
	if !ok {
		verdict = "failed"
	}
	link := func(name string) string {
		if u := o.Links[name]; u != "" {
			return "[" + esc(name) + "](" + u + ")"
		}
		return "`" + strings.ReplaceAll(esc(name), "`", "'") + "`"
	}
	var b strings.Builder
	b.WriteString(Marker(o.ID) + "\n")
	fmt.Fprintf(&b, "### OpenBase verify: %s (%s)\n\n", esc(m.Check), verdict)
	fmt.Fprintf(&b, "Ran on `%s` at %s in a real browser session: %s.\n\n", esc(short(m.SHA)), esc(m.Ran), esc(m.Environment))
	has := map[string]bool{}
	for _, f := range m.Files {
		has[f] = true
	}
	parts := func(dir string) string {
		var p []string
		for _, f := range []struct{ name, label string }{{"video.mp4", "video"}, {"network.har", "HAR"}, {"trace.json", "trace"}} {
			if has[dir+f.name] {
				p = append(p, link(dir+f.name))
			}
		}
		return strings.Join(p, " · ")
	}
	if len(m.Cells) > 0 {
		b.WriteString("| Run | Viewport | Result | Time | Video, network, trace |\n| --- | --- | --- | --- | --- |\n")
		for _, c := range m.Cells {
			res := "pass"
			if c.Result != "pass" {
				res = "**fail**"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", esc(c.Name), esc(c.Viewport), res, fmtMS(c.TotalMS), parts(c.Dir+"/"))
		}
		b.WriteString("\n")
	}
	b.WriteString("| Claim | Result | Evidence |\n| --- | --- | --- |\n")
	for i, c := range m.Claims {
		if i == maxCommentClaims {
			fmt.Fprintf(&b, "| and %d more in %s | | |\n", len(m.Claims)-i, link("manifest.json"))
			break
		}
		res := "pass"
		if c.Result != "pass" {
			res = "**fail**"
			if c.Error != "" {
				res += ": " + esc(c.Error)
			}
		}
		var ev []string
		for _, e := range c.Evidence {
			ev = append(ev, link(e))
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", esc(c.Claim), res, strings.Join(ev, " · "))
	}
	if len(t.Steps) > 0 {
		fmt.Fprintf(&b, "\n**Timings:** %s total, session start %s.\n\n", fmtMS(t.TotalMS), fmtMS(t.SessionCreateMS))
		b.WriteString("<details><summary>Per step</summary>\n\n| Step | Result | Time |\n| --- | --- | --- |\n")
		for _, s := range t.Steps {
			fmt.Fprintf(&b, "| %d. %s | %s | %s |\n", s.Index, esc(s.Name), esc(s.Result), fmtMS(s.MS))
		}
		b.WriteString("\n</details>\n")
	}
	if p := parts(""); p != "" {
		fmt.Fprintf(&b, "\n**Video, network and trace:** %s\n", p)
	}
	var shots []string
	for _, f := range m.Files {
		if imageExt.MatchString(f) && len(shots) < maxCommentShots {
			shots = append(shots, link(f))
		}
	}
	if len(shots) > 0 {
		fmt.Fprintf(&b, "\n**Screenshots:** %s\n", strings.Join(shots, " · "))
	}
	consoleN, failedN := countJSON(o.Dir, "console-errors.json"), countJSON(o.Dir, "network-failures.json")
	fmt.Fprintf(&b, "\n**Page problems:** %s (%s), %s (%s).\n", plural(consoleN, "console error"), link("console-errors.json"), plural(failedN, "failed request"), link("network-failures.json"))
	var where []string
	if o.ArtifactURL != "" {
		where = append(where, "[proof folder]("+o.ArtifactURL+")")
	}
	if m.Recording != nil {
		if m.Recording.File != "" {
			where = append(where, "session recording "+link(m.Recording.File))
		}
		if m.Recording.URL != "" && !loopback(m.Recording.URL) && safeLink(m.Recording.URL) {
			where = append(where, "[session in the OpenBase dashboard]("+m.Recording.URL+")")
		}
	}
	if len(where) > 0 {
		fmt.Fprintf(&b, "\n**Files:** %s\n", strings.Join(where, " · "))
	}
	if len(m.Commands) > 0 {
		b.WriteString("\n<details><summary>Reproduce</summary>\n\n```sh\n")
		for _, c := range m.Commands {
			b.WriteString(strings.ReplaceAll(c, "```", "'''") + "\n")
		}
		b.WriteString("```\n\n</details>\n")
	}
	if len(m.NotShown) > 0 {
		var ns []string
		for _, n := range m.NotShown {
			ns = append(ns, esc(n))
		}
		fmt.Fprintf(&b, "\n**Not shown:** %s\n", strings.Join(ns, "; "))
	}
	b.WriteString("\nCheck the proof first, then the code.\n")
	return b.String(), nil
}

// Limits that keep a comment for a big matrix readable.
const (
	maxCommentClaims = 200
	maxCommentShots  = 40
)

var commitID = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// NoProofComment is the comment for a run that wrote no proof (exit 2, 3 or
// 4). It replaces the comment an earlier run left, so the pull request never
// shows an old result as the current one.
func NoProofComment(id, sha string, code int) (string, error) {
	if !commentID.MatchString(id) {
		return "", errors.New("--id must be lower-case letters, digits, dots, dashes and underscores")
	}
	if !commitID.MatchString(sha) {
		return "", errors.New("--sha must be a commit id")
	}
	why := map[int]string{
		2: "did not start: the check file or the inputs are wrong",
		3: "could not run: the OpenBase server, the session or the proof folder failed",
		4: "wrote no proof: a file in it looked like it held a secret, so the proof was refused",
	}[code]
	if why == "" {
		return "", errors.New("--exit-code must be 2, 3 or 4; other runs write a proof")
	}
	var b strings.Builder
	b.WriteString(Marker(id) + "\n")
	fmt.Fprintf(&b, "### OpenBase verify: no proof (exit %d)\n\n", code)
	fmt.Fprintf(&b, "The check on `%s` %s. The job log says why. An earlier result shown here no longer applies.\n", short(sha), why)
	return b.String(), nil
}

// ParseLinks reads name=url pairs.
func ParseLinks(pairs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range pairs {
		name, u, ok := strings.Cut(p, "=")
		if !ok || name == "" || u == "" {
			return nil, fmt.Errorf("--link %q must be NAME=URL", p)
		}
		out[name] = u
	}
	return out, nil
}

func safeLink(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || (u.Scheme == "http" && loopback(raw))) && u.Host != "" &&
		!strings.ContainsAny(raw, " ()<>\"`\n\r")
}

func loopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified())
}

var mdSpecial = strings.NewReplacer("\\", "\\\\", "|", "\\|", "<", "&lt;", ">", "&gt;", "@", "&#64;", "[", "\\[", "]", "\\]", "*", "\\*", "_", "\\_", "`", "\\`", "\r", " ", "\n", " ")

// esc makes text safe inside a markdown table cell.
func esc(s string) string { return mdSpecial.Replace(s) }

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func fmtMS(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("%.1f s", v/1000)
	}
	return fmt.Sprintf("%.0f ms", v)
}

func countJSON(dir, name string) int {
	b, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- inside the proof folder
	if err != nil {
		return 0
	}
	var v []any
	if json.Unmarshal(b, &v) != nil {
		return 0
	}
	return len(v)
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
