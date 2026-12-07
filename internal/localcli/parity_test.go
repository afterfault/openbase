// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package localcli

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the fixture Chrome cookie database

	"github.com/afterfault/openbase/internal/cookies"
	"github.com/afterfault/openbase/internal/logins"
	"github.com/afterfault/openbase/internal/onscreen"
)

// both runs a command and returns stdout and stderr together.
func (w *world) both(session string, args ...string) (string, int) {
	out, errOut, code := w.b(session, args...)
	return out + "\n" + errOut, code
}

func needDisplay(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		t.Skip("handoff and the consent page open a window: run under xvfb-run")
	}
}

func TestUploadReadsTheFileNameBack(t *testing.T) {
	w := newWorld(t)
	const s = "upload"
	a, b := filepath.Join(w.out, "report.txt"), filepath.Join(w.out, "photo.csv")
	if err := os.WriteFile(a, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("x,y\n1,2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.ok(s, "goto", w.site+"/upload.html")
	contains(t, "upload by selector", w.ok(s, "upload", "#files", a, b), "Uploaded to #files: report.txt (5 bytes), photo.csv (8 bytes)")
	if got := w.ok(s, "text", "#out"); got != "report.txt:5,photo.csv:8" {
		t.Fatalf("the page read %q", got)
	}
	snap := w.ok(s, "snapshot", "-i")
	r := ref(t, snap, "Files")
	contains(t, "upload by ref", w.ok(s, "upload", r, a), "report.txt (5 bytes)")
	if got := w.ok(s, "text", "#out"); got != "report.txt:5" {
		t.Fatalf("after the ref upload the page read %q", got)
	}
	contains(t, "a missing file", w.fails(s, "upload", "#files", filepath.Join(w.out, "nope.txt")), "no such file")
}

func TestDialogsAcceptedAndDismissed(t *testing.T) {
	w := newWorld(t)
	const s = "dialogs"
	w.ok(s, "goto", w.site+"/dialogs.html")
	out, code := w.both(s, "click", "#confirm")
	if code != 0 {
		t.Fatalf("click with a confirm: %s", out)
	}
	contains(t, "default policy", out, "confirm dialog \"Delete the file?\" was accepted")
	if got := w.ok(s, "text", "#out"); got != "confirm: true" {
		t.Fatalf("accepted confirm: %q", got)
	}
	out, _ = w.both(s, "click", "#alert")
	contains(t, "alert", out, "alert dialog \"Saved!\" was accepted")
	if got := w.ok(s, "text", "#out"); got != "alert done" {
		t.Fatalf("after the alert: %q", got)
	}
	contains(t, "dismiss policy", w.ok(s, "dialog", "dismiss"), "dismissed as they open")
	out, _ = w.both(s, "click", "#confirm")
	contains(t, "dismissed", out, "was dismissed")
	if got := w.ok(s, "text", "#out"); got != "confirm: false" {
		t.Fatalf("dismissed confirm: %q", got)
	}
	w.ok(s, "dialog", "accept", "Ada Lovelace")
	out, _ = w.both(s, "click", "#prompt")
	contains(t, "prompt", out, "prompt dialog \"Your name?\" was accepted with \"Ada Lovelace\"")
	if got := w.ok(s, "text", "#out"); got != "prompt: Ada Lovelace" {
		t.Fatalf("prompt: %q", got)
	}
	contains(t, "dialog list", w.ok(s, "dialog"), "Delete the file?", "Saved!", "Your name?", "(dialogs are answered as they open: accept)")
	w.ok(s, "dialog", "--clear")
	contains(t, "cleared", w.ok(s, "dialog"), "no dialogs yet")
	contains(t, "the old alias", w.ok(s, "dialog-dismiss"), "dismissed as they open")
}

func TestDiff(t *testing.T) {
	w := newWorld(t)
	const s = "diff"
	w.ok(s, "goto", w.site+"/index.html")
	out := w.ok(s, "diff", w.site+"/diff-a.html", w.site+"/diff-b.html")
	contains(t, "diff", out, "--- http://"+w.site+"/diff-a.html", "+++ http://"+w.site+"/diff-b.html", "-Price: 10", "+Price: 12", " Starter plan")
	if strings.Contains(out, "-Starter plan") {
		t.Fatalf("an unchanged line shows as removed:\n%s", out)
	}
	contains(t, "same", w.ok(s, "diff", w.site+"/diff-a.html", w.site+"/diff-a.html"), "no differences")
	if got := w.ok(s, "title"); got != "Fixture home" {
		t.Fatalf("diff moved the session's page: %q", got)
	}
	if tabs := w.ok(s, "tabs"); strings.Count(tabs, "\n") != 0 {
		t.Fatalf("diff left tabs open:\n%s", tabs)
	}
}

func TestChain(t *testing.T) {
	w := newWorld(t)
	const s = "chain"
	out := w.ok(s, "chain", "goto "+w.site+"/index.html", "fill #name 'Grace Hopper'", "click #go", "text #out")
	contains(t, "chain", out, "> goto "+w.site+"/index.html", "> fill #name Grace Hopper", "> text #out", "hello Grace Hopper red")
	_, errOut, code := w.b(s, "chain", "title", "click #nope", "title")
	if code == 0 {
		t.Fatal("a chain with a failing command succeeded")
	}
	contains(t, "stops", errOut, "chain stopped at command 2 of 3")
	chainInput = strings.NewReader("# a comment\ngoto " + w.site + "/next.html\ntitle\n")
	defer func() { chainInput = os.Stdin }()
	contains(t, "stdin lines", w.ok(s, "chain"), "Fixture next")
	chainInput = strings.NewReader(`[["goto","` + w.site + `/index.html"],["title"]]`)
	contains(t, "stdin JSON", w.ok(s, "chain"), "Fixture home")
	var res []json.RawMessage
	chainInput = strings.NewReader("title\nurl")
	for _, l := range strings.Split(w.ok(s, "--json", "chain"), "\n") {
		res = append(res, json.RawMessage(l))
	}
	if len(res) != 2 || !json.Valid(res[0]) || !json.Valid(res[1]) {
		t.Fatalf("--json chain prints one JSON line per command: %q", res)
	}
}

func TestSnapshotDepthAndCursor(t *testing.T) {
	w := newWorld(t)
	const s = "snap"
	w.ok(s, "goto", w.site+"/cursor.html")
	full := w.ok(s, "snapshot")
	shallow := w.ok(s, "snapshot", "-d", "0")
	contains(t, "-d 0", shallow, "hidden by -d 0")
	if strings.Contains(shallow, "Deep text") || !strings.Contains(full, "Deep text") {
		t.Fatalf("-d 0 kept the deep text, or the full snapshot lost it:\nfull:\n%s\n-d 0:\n%s", full, shallow)
	}
	w.fails(s, "snapshot", "-d", "x")
	out := w.ok(s, "snapshot", "-C")
	contains(t, "-C", out, "clickable without an accessible role", "@c1 ", "Open card")
	contains(t, "-i includes -C", w.ok(s, "snapshot", "-i"), "@c1 ")
	contains(t, "-C scoped by -s", w.ok(s, "snapshot", "-C", "-s", "#cards"), "@c1 ")
	w.ok(s, "click", "@c1")
	if got := w.ok(s, "text", "#out"); got != "card clicked" {
		t.Fatalf("click @c1: %q", got)
	}
	w.ok(s, "reload")
	contains(t, "stale @c", w.fails(s, "click", "@c1"), "stale")
}

// A saved login profile keeps a session's cookies across a daemon (and
// browser) restart; a session without one starts empty.
func TestLoginProfileSurvivesRestart(t *testing.T) {
	w := newWorld(t)
	var said strings.Builder
	for _, args := range [][]string{{"goto", w.site + "/login.html"}, {"fill", "#user", "ada"}, {"fill", "#pass", "x"}, {"click", "#signin"}, {"goto", w.site + "/account.html"}} {
		said.WriteString(w.ok("a", append([]string{"--profile", "work"}, args...)...) + "\n")
	}
	if got := w.ok("a", "--profile", "work", "text", "#who"); got != "signed in" {
		t.Fatalf("after signing in: %q", got)
	}
	// Saved without a keyring, the profile is plain JSON: the session says
	// so once.
	want := 0
	if logins.Plain() != "" {
		want = 1
	}
	if n := strings.Count(said.String(), "saved unencrypted"); n != want {
		t.Fatalf("the plain-file note showed %d time(s), want %d:\n%s", n, want, said.String())
	}
	fi, err := os.Stat(filepath.Join(w.dir, "logins", "work.json"))
	if err != nil {
		t.Fatalf("no saved login profile: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("login profile mode %v, want 0600", fi.Mode().Perm())
	}
	contains(t, "another profile on the same session", w.fails("a", "--profile", "home", "url"), "work")
	w.restart()
	contains(t, "restore note", w.ok("b", "--profile", "work", "goto", w.site+"/whoami"), "login profile work: 2 cookie(s)")
	contains(t, "after the restart", w.ok("b", "--profile", "work", "text"), "fixture-ada")
	if got := w.ok("b", "--profile", "work", "goto", w.site+"/account.html"); !strings.Contains(got, "Fixture account") {
		t.Fatal(got)
	}
	if got := w.ok("b", "--profile", "work", "text", "#who"); got != "signed in" {
		t.Fatalf("the session cookie did not come back: %q", got)
	}
	w.ok("c", "goto", w.site+"/whoami")
	if got := w.ok("c", "text"); !strings.Contains(got, "nobody") {
		t.Fatalf("the default session saw the saved login: %q", got)
	}
	w.ok("b", "stop")
	w.restart()
	w.ok("d", "goto", w.site+"/whoami")
	if got := w.ok("d", "text"); !strings.Contains(got, "nobody") {
		t.Fatalf("a session without --profile kept cookies across a restart: %q", got)
	}
}

func TestHandoffDoneAndHandback(t *testing.T) {
	needDisplay(t)
	w := newWorld(t)
	const s = "handoff"
	w.ok(s, "goto", w.site+"/index.html")
	w.ok(s, "js", "document.cookie = 'agent=1; path=/; max-age=3600'")
	t.Setenv("OPENBASE_TEST_CLICK", "done")
	out := w.ok(s, "handoff", w.site+"/setcookie.html", "--timeout", "60s")
	contains(t, "handoff", out, "Handed back after", "the person clicked Done", "setcookie.html")
	got := w.ok(s, "js", "document.cookie")
	contains(t, "cookies after handoff", got, "agent=1", "fromwindow=1")
	contains(t, "storage after handoff", w.ok(s, "js", "localStorage.getItem('fromwindow')"), "yes")

	// handback ends a handoff from another shell.
	t.Setenv("OPENBASE_TEST_CLICK", "")
	type res struct {
		out  string
		code int
	}
	done := make(chan res, 1)
	go func() {
		o, code := w.both(s, "handoff", w.site+"/next.html", "--timeout", "60s")
		done <- res{o, code}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		o, code := w.both(s, "handback")
		if code == 0 {
			contains(t, "handback", o, "Handing back")
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("handback: %s", o)
		}
		time.Sleep(300 * time.Millisecond)
	}
	select {
	case r := <-done:
		if r.code != 0 {
			t.Fatalf("handoff ended by handback: %s", r.out)
		}
		contains(t, "handoff ended by handback", r.out, "handback")
	case <-time.After(30 * time.Second):
		t.Fatal("handoff did not return after handback")
	}
	contains(t, "handback with none waiting", w.fails(s, "handback"), "no handoff")
}

func TestCookieImportFromFile(t *testing.T) {
	w := newWorld(t)
	const s = "import"
	host := strings.Split(w.site, ":")[0]
	exp := time.Now().Add(time.Hour).Unix()
	txt := "# Netscape HTTP Cookie File\n" +
		host + "\tFALSE\t/\tFALSE\t0\tsid\tfixture-file\n" +
		"#HttpOnly_" + host + "\tFALSE\t/\tFALSE\t" + strconv.FormatInt(exp, 10) + "\thidden\th1\n" +
		".other.test\tTRUE\t/\tFALSE\t0\tother\tx\n"
	p := filepath.Join(w.out, "cookies.txt")
	if err := os.WriteFile(p, []byte(txt), 0o600); err != nil {
		t.Fatal(err)
	}
	out := w.ok(s, "cookies", "import", p, "--domain", host)
	contains(t, "import", out, "Imported 2 cookie(s) from cookies.txt", host+" (2)")
	w.ok(s, "goto", w.site+"/whoami")
	contains(t, "the site sees it", w.ok(s, "text"), "fixture-file")
	js := w.ok(s, "js", "document.cookie")
	if strings.Contains(js, "hidden") || strings.Contains(js, "other") {
		t.Fatalf("HttpOnly or out-of-domain cookie visible: %q", js)
	}
	contains(t, "a bad file", w.fails(s, "cookies", "import", filepath.Join(w.out, "missing.txt")), "missing.txt")
	bad := filepath.Join(w.out, "bad.txt")
	_ = os.WriteFile(bad, []byte("localhost\tFALSE\t/\tFALSE\tsoon\tsid\tSECRET-VALUE\n"), 0o600)
	errOut := w.fails(s, "cookies", "import", bad)
	contains(t, "bad expiry", errOut, "line 1")
	if strings.Contains(errOut, "SECRET-VALUE") {
		t.Fatalf("an error quoted a cookie value: %s", errOut)
	}
}

// chromeProfile writes a Linux Chrome profile whose cookie database holds
// fixture cookies (v10, and one v20 that cannot be read).
func chromeProfile(t *testing.T) string {
	t.Helper()
	udd := filepath.Join(t.TempDir(), "udd")
	net := filepath.Join(udd, "Default", "Network")
	if err := os.MkdirAll(net, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(net, "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		"CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR)",
		"CREATE TABLE cookies(creation_utc INTEGER NOT NULL, host_key TEXT NOT NULL, top_frame_site_key TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, value TEXT NOT NULL, encrypted_value BLOB NOT NULL, path TEXT NOT NULL, expires_utc INTEGER NOT NULL, is_secure INTEGER NOT NULL, is_httponly INTEGER NOT NULL, samesite INTEGER NOT NULL DEFAULT -1)",
		"INSERT INTO meta VALUES('version','24')",
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exp := (time.Now().Add(48*time.Hour).Unix() + 11644473600) * 1e6
	for _, r := range []struct{ host, name, value, enc string }{
		{".example.com", "sid", "fixture-sid", "v10"},
		{"www.example.com", "pref", "fixture-pref", "v10"},
		{".example.com", "locked", "", "v20"},
		{".other.test", "other", "fixture-other", "v10"},
	} {
		var enc []byte
		if r.enc == "v20" {
			enc = append([]byte("v20"), make([]byte, 40)...)
		} else {
			h := sha256.Sum256([]byte(r.host))
			if enc, err = cookies.EncryptCBC(cookies.LinuxV10Password, 1, append(h[:], r.value...)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO cookies(creation_utc,host_key,name,value,encrypted_value,path,expires_utc,is_secure,is_httponly,samesite) VALUES(1,?,?,'',?,'/',?,1,0,1)",
			r.host, r.name, enc, exp); err != nil {
			t.Fatal(err)
		}
	}
	return udd
}

// Importing from the person's browser waits for their answer on the
// consent page: Deny and no answer copy nothing; Allow copies only the
// domains offered.
func TestCookieImportNeedsConsent(t *testing.T) {
	needDisplay(t)
	w := newWorld(t)
	const s = "consent"
	udd := chromeProfile(t)
	args := []string{"cookies", "import", "--from", "chrome", "--user-data-dir", udd, "--domain", "example.com"}

	t.Setenv("OPENBASE_TEST_CLICK", "deny")
	out, code := w.both(s, args...)
	if code == 0 {
		t.Fatalf("deny imported: %s", out)
	}
	contains(t, "deny", out, "denied the import", "nothing was copied")
	if got := w.ok(s, "cookies"); strings.Contains(got, "example.com") {
		t.Fatalf("deny left cookies in the session:\n%s", got)
	}
	// connect --local's setup imports into a saved login: a denial leaves
	// the login without the browser's cookies, in a later session too.
	if out, code = w.both("setup", append([]string{"--profile", "agent"}, args...)...); code == 0 {
		t.Fatalf("deny imported into the saved login: %s", out)
	}
	w.ok("setup", "stop")
	if got := w.ok("later", "--profile", "agent", "cookies"); strings.Contains(got, "example.com") {
		t.Fatalf("deny left cookies in the saved login:\n%s", got)
	}

	t.Setenv("OPENBASE_TEST_CLICK", "")
	start := time.Now()
	out, code = w.both(s, append(args, "--timeout", "3s")...)
	if code == 0 {
		t.Fatalf("no answer imported: %s", out)
	}
	contains(t, "timeout", out, "no answer on the consent page within 3s", "nothing was copied")
	if time.Since(start) < 3*time.Second {
		t.Fatalf("the consent page gave up after %s, before its timeout", time.Since(start))
	}

	t.Setenv("OPENBASE_TEST_CLICK", "allow")
	contains(t, "allow without the in-process switch", w.fails(s, args...), "allow")
	onscreen.TestAllowClick = true
	defer func() { onscreen.TestAllowClick = false }()
	out = w.ok(s, args...)
	contains(t, "allow", out, "Imported 2 cookie(s) for example.com from Chrome", "1 could not be read", "app-bound")
	got := w.ok(s, "cookies")
	contains(t, "imported cookies", got, "sid  .example.com/", "pref  www.example.com/")
	if strings.Contains(got, "other.test") || strings.Contains(got, "locked") {
		t.Fatalf("a cookie that was not allowed was imported:\n%s", got)
	}
}
