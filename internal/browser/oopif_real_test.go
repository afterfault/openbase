// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"errors"
	"image/png"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Three sites on one test server: Chromium maps *.test to it, and with
// --site-per-process each site's frame runs in its own renderer.
var oopifFlags = []string{"--site-per-process", "--host-resolver-rules=MAP *.test 127.0.0.1"}

var oopifPages = map[string]string{
	// The frame sits below the fold, with a margin, border and padding, so
	// an action on it needs scrolling and the frame's offset right.
	"/parent": `<h1>Parent</h1><div style="height:1400px">spacer</div>
<iframe id=f title="Cross" style="margin-left:60px;border:7px solid #000;padding:5px" width=520 height=320></iframe>
<script>document.getElementById('f').src='http://b.test:'+location.port+'/child'</script>`,
	"/child": `<main><h2>Child form</h2><input aria-label="Code" id=i>
<button onclick="document.getElementById('out').textContent='sent '+document.getElementById('i').value">Send</button>
<button onmouseover="document.getElementById('out').textContent='hovered'">Hover me</button><p id=out>idle</p></main>
<iframe id=g width=300 height=100></iframe><script>document.getElementById('g').src='http://c.test:'+location.port+'/grand'</script>`,
	"/grand": `<button onclick="document.getElementById('o').textContent='deep clicked'">Deep</button><p id=o>deep idle</p>`,
	"/same":  `<h1>Same</h1><iframe src="/inner" width=300 height=120></iframe>`,
	"/inner": `<button onclick="this.textContent='Inside done'">Inside</button>`,
}

func refIn(t *testing.T, snap, role, name string) string {
	t.Helper()
	m := regexp.MustCompile(regexp.QuoteMeta(role+" "+strconvQuote(name)) + `[^\n]*?\[ref=((?:f\d+)?e\d+)\]`).FindStringSubmatch(snap)
	if m == nil {
		t.Fatalf("no %s %q in:\n%s", role, name, snap)
	}
	return m[1]
}

func strconvQuote(s string) string { return `"` + s + `"` }

// waitSnapshot snapshots until the page shows want.
func waitSnapshot(t *testing.T, b *Browser, o SnapshotOptions, want string) string {
	t.Helper()
	var snap string
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		var err error
		if snap, _, err = b.Snapshot(t.Context(), "", o); err == nil && strings.Contains(snap, want) {
			return snap
		}
	}
	t.Fatalf("the page never showed %q; last snapshot:\n%s", want, snap)
	return ""
}

func TestRealOOPIFSnapshotAndActions(t *testing.T) {
	t.Setenv(oopifEnv, "1")
	b, base := realBrowserArgs(t, oopifPages, oopifFlags...)
	port := base[strings.LastIndex(base, ":")+1:]
	open(t, b, "http://a.test:"+port+"/parent")
	snap := waitSnapshot(t, b, SnapshotOptions{}, `button "Deep"`)
	if strings.Contains(snap, "content not inspected") {
		t.Fatalf("a frame was left unread:\n%s", snap)
	}
	code, send, hover, deep := refIn(t, snap, "textbox", "Code"), refIn(t, snap, "button", "Send"), refIn(t, snap, "button", "Hover me"), refIn(t, snap, "button", "Deep")
	for _, r := range []string{code, send, hover, deep} {
		if !strings.HasPrefix(r, "f") {
			t.Fatalf("ref %s of a cross-site frame does not name its frame:\n%s", r, snap)
		}
	}
	if code[:strings.Index(code, "e")] == deep[:strings.Index(deep, "e")] {
		t.Fatalf("the nested frame shares its parent's frame number: %s %s", code, deep)
	}
	ctx := t.Context()
	if err := b.Fill(ctx, "", Target{Ref: code}, "abc"); err != nil {
		t.Fatal(err)
	}
	if err := b.Click(ctx, "", Target{Ref: send}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, b, SnapshotOptions{}, "sent abc")
	if err := b.Type(ctx, "", Target{Ref: code}, "d", false); err != nil {
		t.Fatal(err)
	}
	if err := b.Click(ctx, "", Target{Ref: send}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, b, SnapshotOptions{}, "sent abcd")
	if err := b.Hover(ctx, "", Target{Ref: hover}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, b, SnapshotOptions{}, "hovered")
	if err := b.Click(ctx, "", Target{Ref: deep}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	// find reaches into frames, and so does a snapshot scoped to a frame's element.
	found := waitSnapshot(t, b, SnapshotOptions{Find: "deep clicked"}, "1 match")
	if !strings.Contains(found, "deep clicked") {
		t.Fatalf("find: %s", found)
	}
	main := regexp.MustCompile(`- main \[ref=(f\d+e\d+)\]`).FindStringSubmatch(snap)
	if main == nil {
		t.Fatalf("no main landmark in the frame:\n%s", snap)
	}
	part, _, err := b.Snapshot(ctx, "", SnapshotOptions{Ref: main[1]})
	if err != nil || !strings.Contains(part, `button "Send"`) || strings.Contains(part, "Parent") {
		t.Fatalf("scoped snapshot (%v):\n%s", err, part)
	}
	shot, err := b.Screenshot(ctx, "", ScreenshotOptions{Target: Target{Ref: send}})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil || img.Bounds().Dx() < 20 || img.Bounds().Dx() > 200 || img.Bounds().Dy() > 80 {
		t.Fatalf("element screenshot of a frame's button: %v %v", img.Bounds(), err)
	}
	// The frame goes away: its refs say so instead of acting on anything.
	if _, err := b.Evaluate(ctx, "", "document.getElementById('f').remove()"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err = b.Click(ctx, "", Target{Ref: send, Wait: time.Millisecond}, ClickOptions{})
		var se *StaleError
		if errors.As(err, &se) && strings.Contains(err.Error(), "no longer on the page") {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("a ref of a removed frame: %v", err)
		}
	}
}

// A same-origin frame keeps the page's refs and its behaviour.
func TestRealOOPIFSameOriginFrameUnchanged(t *testing.T) {
	t.Setenv(oopifEnv, "1")
	b, base := realBrowserArgs(t, oopifPages, oopifFlags...)
	open(t, b, base+"/same")
	snap := waitSnapshot(t, b, SnapshotOptions{}, `button "Inside"`)
	ref := refIn(t, snap, "button", "Inside")
	if strings.HasPrefix(ref, "f") {
		t.Fatalf("a same-origin frame got a frame ref %s", ref)
	}
	if err := b.Click(t.Context(), "", Target{Ref: ref}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, b, SnapshotOptions{}, "Inside done")
}

// Off by default: a cross-site frame is listed without content, as before.
func TestRealOOPIFOffByDefault(t *testing.T) {
	t.Setenv(oopifEnv, "")
	b, base := realBrowserArgs(t, oopifPages, oopifFlags...)
	port := base[strings.LastIndex(base, ":")+1:]
	open(t, b, "http://a.test:"+port+"/parent")
	snap := waitSnapshot(t, b, SnapshotOptions{}, "content not inspected")
	if regexp.MustCompile(`\[ref=f\d+e\d+\]`).MatchString(snap) {
		t.Fatalf("frame refs with frames off:\n%s", snap)
	}
}
