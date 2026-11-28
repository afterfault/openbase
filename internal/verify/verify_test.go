// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/secret"
)

const goodYAML = `name: Sign-in works
url: https://app.example.test/
viewport: {width: 1024, height: 768}
timeout: 20s
notShown: [Safari]
steps:
  - claim: The sign-in page opens
    goto: /login
  - expect: {selector: "form#login"}
  - screenshot: login
  - claim: A wrong password is refused
    fill: {selector: "#password", env: TEST_PASSWORD}
  - click: "button[type=submit]"
  - expect: {text: "That password is wrong"}
  - wait: 250ms
  - expect: {selector: ".spinner", absent: true}
`

func TestParseYAMLAndJSONAgree(t *testing.T) {
	y, err := Parse([]byte(goodYAML))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(y)
	if err != nil {
		t.Fatal(err)
	}
	j, err := Parse(raw)
	if err != nil {
		t.Fatalf("the JSON form of a parsed check does not parse: %v\n%s", err, raw)
	}
	again, _ := json.Marshal(j)
	if string(again) != string(raw) {
		t.Fatalf("YAML and JSON parse differently:\n%s\n%s", raw, again)
	}
	if len(y.Steps) != 8 || y.Steps[0].Kind() != "goto" || y.Steps[3].Fill.Env != "TEST_PASSWORD" ||
		time.Duration(y.Steps[6].Wait) != 250*time.Millisecond || !y.Steps[7].Expect.Absent || time.Duration(y.Timeout) != 20*time.Second {
		t.Fatalf("parsed %+v", y)
	}
	if got := y.EnvNames(); len(got) != 1 || got[0] != "TEST_PASSWORD" {
		t.Fatalf("env names %v", got)
	}
	if _, err := Parse(append([]byte("\xef\xbb\xbf"), goodYAML...)); err != nil {
		t.Fatalf("BOM: %v", err)
	}
}

func TestParseRejects(t *testing.T) {
	for name, in := range map[string]string{
		"duplicate key (YAML)":     "name: a\nname: b\nsteps: [{goto: /}]",
		"duplicate key (JSON)":     `{"name":"a","steps":[{"goto":"/","goto":"/other"}]}`,
		"duplicate key in a step":  "name: a\nsteps:\n  - goto: /\n    goto: /admin",
		"unknown field":            "name: a\nsteps: [{goto: /}]\nretries: 3",
		"unknown step field":       "name: a\nsteps: [{goto: /, clik: '#x'}]",
		"two actions":              "name: a\nsteps: [{goto: /, click: '#x'}]",
		"no action":                "name: a\nsteps: [{name: nothing}]",
		"no steps":                 "name: a\nsteps: []",
		"no name":                  "steps: [{goto: /}]",
		"bad duration":             "name: a\nsteps: [{wait: soon}]",
		"number for a duration":    "name: a\nsteps: [{wait: 5}]",
		"negative duration":        "name: a\nsteps: [{wait: -1s}]",
		"wait too long":            "name: a\nsteps: [{wait: 2m}]",
		"step timeout too long":    "name: a\nsteps: [{goto: /, timeout: 1h}]",
		"YAML 1.1 boolean as text": "name: a\nsteps: [{expect: {text: no}}]",
		"screenshot path":          "name: a\nsteps: [{screenshot: ../../etc/x}]",
		"screenshot upper case":    "name: a\nsteps: [{screenshot: Login}]",
		"screenshot reserved":      "name: a\nsteps: [{screenshot: failure}]",
		"screenshot twice":         "name: a\nsteps: [{screenshot: a}, {screenshot: a}]",
		"fill value and env":       "name: a\nsteps: [{fill: {selector: '#a', value: x, env: X}}]",
		"fill neither":             "name: a\nsteps: [{fill: {selector: '#a'}}]",
		"fill bad env name":        "name: a\nsteps: [{fill: {selector: '#a', env: 'A;B'}}]",
		"expect nothing":           "name: a\nsteps: [{expect: {absent: true}}]",
		"script without a program": "name: a\nsteps: [{script: {run: []}}]",
		"two documents":            "name: a\nsteps: [{goto: /}]\n---\nname: b\nsteps: [{goto: /}]",
		"two documents, CRLF":      "---\r\nname: a\r\nsteps: [{goto: /}]\r\n--- \r\nname: b\r\n",
		"viewport too small":       "name: a\nviewport: {width: 10, height: 10}\nsteps: [{goto: /}]",
		"not UTF-8":                "name: \xff\nsteps: [{goto: /}]",
	} {
		t.Run(name, func(t *testing.T) {
			if c, err := Parse([]byte(in)); err == nil {
				t.Fatalf("parsed %+v", c)
			}
		})
	}
	big := "name: a\nsteps:\n" + strings.Repeat("  - wait: 1ms\n", maxSteps+1)
	if _, err := Parse([]byte(big)); err == nil {
		t.Fatal("too many steps parsed")
	}
	if _, err := Parse(make([]byte, MaxCheckBytes+1)); err == nil {
		t.Fatal("an oversized file parsed")
	}
}

func TestResolveOrigins(t *testing.T) {
	target, _ := url.Parse("https://App.Example.test:443/base/")
	for ref, want := range map[string]string{
		"/login":                         "https://App.Example.test:443/login",
		"next":                           "https://App.Example.test:443/base/next",
		"https://app.example.test./x":    "https://app.example.test./x",
		"HTTPS://APP.EXAMPLE.TEST/y?q=1": "https://APP.EXAMPLE.TEST/y?q=1",
		"#/p/1":                          "https://App.Example.test:443/base/#/p/1",
	} {
		u, err := Resolve(target, ref, nil)
		if err != nil || u.String() != want {
			t.Errorf("%s: got %v, %v; want %s", ref, u, err, want)
		}
	}
	for _, ref := range []string{
		"https://evil.test/", "//evil.test/x", "http://app.example.test/", "https://app.example.test:8443/",
		"https://app.example.test.evil.test/", "javascript:alert(1)", "file:///etc/passwd", "data:text/html,x",
		"https://user:pw@app.example.test/",
	} {
		if u, err := Resolve(target, ref, nil); err == nil {
			t.Errorf("%s resolved to %s with no allowlist", ref, u)
		}
	}
	login, err := ParseOrigin("https://login.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(target, "https://login.example.test/sso", []string{login}); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(target, "https://other.example.test/", []string{login}); err == nil {
		t.Fatal("an origin outside the allowlist opened")
	}
	for _, bad := range []string{"https://*.example.test", "https://example.test/path", "ftp://example.test", "example.test", "https://u@example.test", "https://example.test?x=1", ""} {
		if _, err := ParseOrigin(bad); err == nil {
			t.Errorf("--allow-origin %q accepted", bad)
		}
	}
}

func TestPreflightFailsClosed(t *testing.T) {
	c, err := Parse([]byte("name: a\nsteps:\n  - fill: {selector: '#k', env: SECRET}\n  - script: {run: [node, check.mjs]}\n  - goto: https://elsewhere.test/"))
	if err != nil {
		t.Fatal(err)
	}
	base := Options{Check: c, Target: "https://app.test/", Env: map[string]secret.Secret{"SECRET": secret.New("x")}, AllowScripts: true, AllowOrigins: []string{"https://elsewhere.test"}}
	if _, err := Preflight(base); err != nil {
		t.Fatalf("allowed run refused: %v", err)
	}
	for name, change := range map[string]func(o *Options){
		"scripts not allowed":  func(o *Options) { o.AllowScripts = false },
		"env not allowed":      func(o *Options) { o.Env = map[string]secret.Secret{} },
		"origin not allowed":   func(o *Options) { o.AllowOrigins = nil },
		"target not http":      func(o *Options) { o.Target = "file:///etc/" },
		"target with password": func(o *Options) { o.Target = "https://u:p@app.test/" },
	} {
		o := base
		change(&o)
		if _, err := Preflight(o); err == nil {
			t.Errorf("%s: preflight passed", name)
		}
	}
}

const (
	apiKey     = "Q2s9xLm4Rt7vB1nK8pZc3WfY6hJd0aEe"
	signingKey = "c2Vzc2lvbi0x.Zm9vYmFyYmF6cXV4cXV1eHh5enp5eQ"
)

func newScrubber() *scrubber {
	s := &scrubber{}
	s.add(apiKey)
	s.add(signingKey)
	s.add("hunter2-typed")
	return s
}

func TestScrubberMasksSecrets(t *testing.T) {
	s := newScrubber()
	in := strings.Join([]string{
		"key " + apiKey, "ws://gw.test/?signingKey=" + url.QueryEscape(signingKey), "typed hunter2-typed",
		`{"password":"hunter2-typed"}`, "Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345",
		"ghp_" + strings.Repeat("a", 36), "AKIAABCDEFGHIJKLMNOP", "sk-" + strings.Repeat("b", 24),
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlLXZhbHVl",
		"-----BEGIN RSA PRIVATE KEY-----", "https://u:p@site.test/cb?code=oauthcode&state=s#access_token=tok",
		`"api_key": "abcdef123456"`,
	}, "\n")
	out := s.text(in)
	for _, leak := range []string{apiKey, signingKey, "hunter2-typed", "abcdefghijklmnopqrstuvwxyz012345", "ghp_aaaa", "AKIAABCDEFGHIJKLMNOP",
		"sk-bbbb", "eyJhbGciOiJIUzI1NiJ9", "oauthcode", "access_token=tok", "u:p@", "abcdef123456", "BEGIN RSA PRIVATE KEY"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q survived redaction:\n%s", leak, out)
		}
	}
	if k := SecretsIn(out); len(k) > 0 {
		t.Errorf("the redacted text still looks secret (%v):\n%s", k, out)
	}
	if s.knownIn(out) {
		t.Errorf("the redacted text still holds a known value:\n%s", out)
	}
	weird := &scrubber{}
	const w = `p@ss/"w rd&x`
	weird.add(w)
	for _, form := range []string{url.QueryEscape(w), `p@ss/\"w rd&x`} {
		if got := weird.text("v=" + form); strings.Contains(got, "ss") {
			t.Errorf("%s -> %s", form, got)
		}
	}
	if got := s.text("Request sent for Ada <ada@example.com>."); got != "Request sent for Ada <ada@example.com>." {
		t.Errorf("plain text changed: %s", got)
	}
}

func TestMaskURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://a.test/p?q=1&token=abc": "https://a.test/p?q=%5Bredacted%5D&token=%5Bredacted%5D",
		"https://u:p@a.test/":            "https://%5Bredacted%5D@a.test/",
		"https://a.test/#/p/x?k=1":       "https://a.test/#%5Bredacted%5D",
		"https://a.test/plain":           "https://a.test/plain",
		"https://a.test/d/#/p/x/s/y":     "https://a.test/d/#/p/x/s/y",
		"ws://gw/?signingKey=a.b":        "ws://gw/?signingKey=%5Bredacted%5D",
		"https://a.test/p?flag":          "https://a.test/p?flag=%5Bredacted%5D",
	} {
		if got := MaskURL(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestHeadersAllowlist(t *testing.T) {
	s := newScrubber()
	got := s.headers(map[string]any{
		"Cookie": "sid=1", "Authorization": "Bearer x", "X-Custom-Auth": "zzz", "X-Totally-New": "value",
		"Content-Type": "application/json", "Referer": "https://a.test/p?token=t", "User-Agent": "Chrome",
	})
	for _, k := range []string{"Cookie", "Authorization", "X-Custom-Auth", "X-Totally-New"} {
		if got[k] != Mask {
			t.Errorf("%s kept as %q", k, got[k])
		}
	}
	if got["Content-Type"] != "application/json" || got["User-Agent"] != "Chrome" || got["Referer"] != "https://a.test/p?token=%5Bredacted%5D" {
		t.Errorf("headers %v", got)
	}
}

func write(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScanRefuses(t *testing.T) {
	s := newScrubber()
	png1x1 := realPNG(t)
	ok := func(t *testing.T) string {
		dir := t.TempDir()
		write(t, dir, "shot.png", png1x1)
		write(t, dir, "steps.json", []byte(`[{"name":"goto /"}]`))
		write(t, dir, "scripts/step-01.log", []byte("all good\n"))
		return dir
	}
	files, err := scan(ok(t), s, false)
	if err != nil || strings.Join(files, ",") != "scripts/step-01.log,shot.png,steps.json" {
		t.Fatalf("clean folder: %v %v", files, err)
	}
	token := "ghp_" + strings.Repeat("Z", 36)
	for name, setup := range map[string]func(t *testing.T, dir string){
		"token in a log":               func(t *testing.T, dir string) { write(t, dir, "scripts/step-01.log", []byte("token "+token)) },
		"known key in JSON":            func(t *testing.T, dir string) { write(t, dir, "extra.json", []byte(`{"k":"`+apiKey+`"}`)) },
		"text renamed .png":            func(t *testing.T, dir string) { write(t, dir, "fake.png", []byte("password=hunter2-typed")) },
		"archive unconfirmed":          func(t *testing.T, dir string) { write(t, dir, "trace.zip", []byte("PK\x03\x04binary")) },
		"unknown extension, binary":    func(t *testing.T, dir string) { write(t, dir, "blob.bin", []byte{0, 1, 2, 3}) },
		"text extension, binary bytes": func(t *testing.T, dir string) { write(t, dir, "x.json", []byte{0, 0xff, 0xfe}) },
		"symlink out of the folder": func(t *testing.T, dir string) {
			if err := os.Symlink("/etc/passwd", filepath.Join(dir, "passwd.txt")); err != nil {
				t.Skip(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := ok(t)
			setup(t, dir)
			_, err := scan(dir, s, false)
			var r *Refusal
			if !errors.As(err, &r) || !errors.Is(err, ErrRefused) {
				t.Fatalf("not refused: %v", err)
			}
			for _, leak := range []string{token, apiKey, "hunter2"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("the refusal quotes the secret: %v", err)
				}
			}
		})
	}
	dir := ok(t)
	write(t, dir, "trace.bin", []byte{0, 1, 2, 3, 4})
	if _, err := scan(dir, s, true); err != nil {
		t.Fatalf("confirmed binary file refused: %v", err)
	}
	write(t, dir, "trace2.bin", []byte("\x00\x01"+apiKey))
	if _, err := scan(dir, s, true); err == nil {
		t.Fatal("a confirmed file holding the API key was accepted")
	}
}

func TestStaging(t *testing.T) {
	parent := t.TempDir()
	out := filepath.Join(parent, "proof")
	st, err := newStaging(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.write("a.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := st.write("a.json", []byte("{}")); err == nil {
		t.Fatal("a second write to one name succeeded")
	}
	for _, bad := range []string{"../escape.txt", "/abs.txt", "a/../../b.txt", "./x.txt", "", ".", "a.json/x.txt"} {
		if err := st.write(bad, []byte("x")); err == nil {
			t.Errorf("wrote %q", bad)
		}
	}
	if err := st.write("d/x.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := st.write("d", []byte("x")); err == nil {
		t.Fatal("wrote a file over a folder")
	}
	// Nothing is on disk before commit.
	if left, _ := os.ReadDir(parent); len(left) != 0 {
		t.Fatalf("staging wrote %v before commit", left)
	}
	if err := os.Mkdir(out, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := st.commit(); err == nil {
		t.Fatal("commit replaced a folder created meanwhile")
	}
	if left, _ := os.ReadDir(parent); len(left) != 1 {
		t.Fatalf("a failed commit left %v", left)
	}
	if _, err := newStaging(out); err == nil {
		t.Fatal("an existing proof folder was accepted")
	}
	outside := filepath.Join(parent, "outside")
	if err := os.Mkdir(outside, 0o750); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "proof-link")
	if err := os.Symlink(outside, link); err == nil {
		if _, err := newStaging(link); err == nil {
			t.Fatal("a symlink as --out was accepted")
		}
	}
	out2 := filepath.Join(parent, "new", "proof")
	st2, err := newStaging(out2)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.write("scripts/step-01/x.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := st2.commit(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(out2, "scripts", "step-01", "x.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("committed %q %v", b, err)
	}
}

// adopt reads a folder once; changing it afterwards changes nothing in the
// proof, and links and special files are refused.
func TestAdoptSnapshots(t *testing.T) {
	work := t.TempDir()
	write(t, work, "late.log", []byte("first"))
	write(t, work, "sub/a.txt", []byte("a"))
	st := &staging{files: map[string][]byte{}}
	names, err := st.adopt(work, "scripts/step-02")
	if err != nil || strings.Join(names, ",") != "scripts/step-02/late.log,scripts/step-02/sub/a.txt" {
		t.Fatalf("%v %v", names, err)
	}
	write(t, work, "late.log", []byte("token ghp_"+strings.Repeat("Q", 36)))
	if got := string(st.files["scripts/step-02/late.log"]); got != "first" {
		t.Fatalf("the proof changed after adopt: %q", got)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(work, "passwd.txt")); err == nil {
		st2 := &staging{files: map[string][]byte{}}
		if _, err := st2.adopt(work, "s"); err != nil {
			t.Fatal(err)
		}
		if _, err := st2.scan(newScrubber(), false); err == nil {
			t.Fatal("a symlink was adopted")
		}
	}
}

func TestWriteJSONRedacts(t *testing.T) {
	st, err := newStaging(filepath.Join(t.TempDir(), "proof"))
	if err != nil {
		t.Fatal(err)
	}
	s := newScrubber()
	v := map[string]any{"url": "ws://x/?signingKey=" + signingKey, apiKey: []any{"typed hunter2-typed"}}
	if err := st.writeJSON("v.json", v, s); err != nil {
		t.Fatal(err)
	}
	b := st.files["v.json"]
	if s.knownIn(string(b)) || len(SecretsIn(string(b))) > 0 || !json.Valid(b) {
		t.Fatalf("written %s", b)
	}
}

func TestGroups(t *testing.T) {
	c, err := Parse([]byte("name: Flow\nsteps:\n  - goto: /\n  - claim: A\n    click: '#a'\n  - screenshot: a\n  - claim: B\n    expect: {text: done}"))
	if err != nil {
		t.Fatal(err)
	}
	claims, of := groups(c)
	if len(claims) != 3 || claims[0].Claim != "Flow: every step passes" || claims[1].Claim != "A" || claims[2].Claim != "B" {
		t.Fatalf("claims %+v", claims)
	}
	if want := []int{0, 1, 1, 2}; len(of) != 4 || of[0] != want[0] || of[1] != want[1] || of[2] != want[2] || of[3] != want[3] {
		t.Fatalf("groups %v", of)
	}
}

func TestCommentEscapes(t *testing.T) {
	dir := t.TempDir()
	m := Manifest{SHA: "0123456789abcdef0123", Ran: "2026-11-28T00:00:00Z", Environment: "Chrome/141",
		Check: "Check | <img src=x onerror=alert(1)> @afterfault/everyone",
		Claims: []Claim{
			{Claim: "Shows **bold** [link](https://evil.test) `code`\n<!-- openbase-verify:other -->", Result: "pass", Evidence: []string{"login.png", "steps.json"}},
			{Claim: "Fails", Result: "fail", Error: "step 2 failed: <b>x</b>", Evidence: []string{"failure.png"}},
		},
		Commands: []string{"openbase verify c.yml --url https://a.test/"}, NotShown: []string{"Safari | @someone"},
		Recording: &Recording{URL: "http://127.0.0.1:8080/dashboard/#/p/x/s/y", File: "recording.json"},
		Files:     []string{"failure.png", "login.png", "manifest.json", "steps.json"}}
	b, _ := json.Marshal(m)
	write(t, dir, "manifest.json", b)
	write(t, dir, "timings.json", []byte(`{"unit":"ms","totalMs":1234,"sessionCreateMs":800,"steps":[{"index":1,"name":"goto | /","ms":12,"result":"pass"}]}`))
	write(t, dir, "console-errors.json", []byte(`[{"text":"x"}]`))
	md, err := Comment(CommentOptions{Dir: dir, ID: "dogfood", ArtifactURL: "https://github.com/o/r/actions/runs/1/artifacts/2",
		Links: map[string]string{"login.png": "https://github.com/o/r/actions/runs/1/artifacts/3"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(md, Marker("dogfood")+"\n") || strings.Count(md, "<!--") != 1 {
		t.Fatalf("marker: %s", md)
	}
	for _, bad := range []string{"<img", "<b>", "@afterfault", "@someone", "[link](https://evil.test)", "**bold**", "http://127.0.0.1"} {
		if strings.Contains(md, bad) {
			t.Errorf("comment contains %q:\n%s", bad, md)
		}
	}
	for _, want := range []string{"(failed)", "0123456789ab", "[login.png](https://github.com/o/r/actions/runs/1/artifacts/3)", "1.2 s total",
		"1 console error (", "0 failed requests", "[proof folder](https://github.com/o/r/actions/runs/1/artifacts/2)", "step 2 failed"} {
		if !strings.Contains(md, want) {
			t.Errorf("comment lacks %q:\n%s", want, md)
		}
	}
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "| ") && strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") != 4 {
			t.Errorf("a table row has the wrong number of cells: %s", line)
		}
	}
	for _, bad := range []CommentOptions{
		{Dir: dir, ID: "Bad ID"},
		{Dir: dir, ID: "x", ArtifactURL: "javascript:alert(1)"},
		{Dir: dir, ID: "x", Links: map[string]string{"a.png": "https://ok.test/a) [x](https://evil.test"}},
		{Dir: dir, ID: "x", Links: map[string]string{"a.png": "http://evil.test/a.png"}},
	} {
		if _, err := Comment(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := ParseLinks([]string{"novalue"}); err == nil {
		t.Error("a link without a URL parsed")
	}
}

func TestKind(t *testing.T) {
	for name, want := range map[string]string{"a.png": "media", "a.json": "text", "a.zip": "unscanned", "a.webm": "unscanned"} {
		head := []byte("{}")
		if strings.HasSuffix(name, ".png") {
			head = realPNG(t)
		}
		if got := kind(name, head); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if got := kind("a.webm", []byte{0x1a, 0x45, 0xdf, 0xa3, 0}); got != "media" {
		t.Errorf("webm: %s", got)
	}
}
