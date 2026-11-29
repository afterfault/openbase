// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/secret"
)

const matrixYAML = `name: App
url: https://app.example.test/
viewports: [desktop, {name: phone, width: 390, height: 844, mobile: true}]
matrix:
  - name: ada
    vars: {user: ada}
  - name: bob
    vars: {user: bob}
steps:
  - goto: /app?user={{user}}
  - expect: {request: {method: GET, url: /api/me, status: 200, json: {path: user.name, equals: "{{user}}"}}}
  - expect: {selector: li.item, count: 3}
  - expect: {role: button, name: Sign out}
  - expect: {selector: "#nav", attribute: {name: data-layout}}
  - screenshot: app
`

func mustParse(t *testing.T, s string) *Check {
	t.Helper()
	c, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestViewportsAndMatrixExpand(t *testing.T) {
	c := mustParse(t, matrixYAML)
	if len(c.Viewports) != 2 || c.Viewports[0].Width != 1280 || c.Viewports[0].Name != "desktop" || !c.Viewports[1].Mobile {
		t.Fatalf("viewports %+v", c.Viewports)
	}
	cells, err := expand([]CheckInput{{Check: c, Path: "app.yml"}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, cl := range cells {
		names = append(names, cl.name)
	}
	if want := []string{"desktop-ada", "desktop-bob", "phone-ada", "phone-bob"}; !slices.Equal(names, want) {
		t.Fatalf("cells %v, want %v", names, want)
	}
	bob := cells[3]
	if bob.check.Steps[0].Goto != "/app?user=bob" || string(bob.check.Steps[1].Expect.Request.JSON.Equals) != `"bob"` || bob.viewport.Width != 390 {
		t.Fatalf("filled cell %+v %s", bob.check.Steps[0], bob.check.Steps[1].Expect.Request.JSON.Equals)
	}
	// The source check keeps its placeholders.
	if c.Steps[0].Goto != "/app?user={{user}}" {
		t.Fatal("expand changed the check")
	}
	// One check at one size keeps the flat layout; two files are named apart.
	one := mustParse(t, goodYAML)
	cells, _ = expand([]CheckInput{{Check: one, Path: "login.yml"}})
	if len(cells) != 1 || cells[0].name != "" || cells[0].viewport.Width != 1024 {
		t.Fatalf("one cell %+v", cells[0])
	}
	cells, _ = expand([]CheckInput{{Check: one, Path: "a/login.yml"}, {Check: one, Path: "b/login.yml"}})
	if len(cells) != 2 || cells[0].name != "login" || cells[1].name != "login-2" {
		t.Fatalf("two files %q %q", cells[0].name, cells[1].name)
	}
}

func TestParseRejectsV2(t *testing.T) {
	base := "name: x\nurl: https://a.test/\n"
	for _, tc := range []struct{ yaml, want string }{
		{"viewport: desktop\nviewports: [mobile]\nsteps: [{goto: /}]", "not both"},
		{"viewports: [watch]\nsteps: [{goto: /}]", "preset"},
		{"viewports: [desktop, desktop]\nsteps: [{goto: /}]", "twice"},
		{"viewports: [{width: 100, height: 100}]\nsteps: [{goto: /}]", "between"},
		{"viewports: [{width: 400, height: 400, depth: 3}]\nsteps: [{goto: /}]", "depth"},
		{"steps: [{goto: \"/{{user}}\"}]", "no matrix"},
		{"matrix: [{name: a, vars: {x: \"1\"}}]\nsteps: [{goto: \"/{{user}}\"}]", "no value for {{user}}"},
		{"matrix: [{name: a, vars: {user: ax}}, {name: a, vars: {user: ay}}]\nsteps: [{goto: \"/{{user}}\"}]", "used twice"},
		{"matrix: [{name: A, vars: {}}]\nsteps: [{goto: /}]", "lower-case"},
		{"context: {id: \"../x\"}\nsteps: [{goto: /}]", "context.id"},
		{"storageState: /etc/state.json\nsteps: [{goto: /}]", "relative"},
		{"resourceMap: {mode: strict}\nsteps: [{goto: /}]", "resourceMap.id"},
		{"resourceMap: {mode: record, id: m1}\nsteps: [{goto: /}]", "takes no id"},
		{"resourceMap: {mode: sometimes, id: m1}\nsteps: [{goto: /}]", "mode"},
		{"steps: [{expect: {selector: li, count: 2, text: x}}]", "count"},
		{"steps: [{expect: {count: 2}}]", "count"},
		{"steps: [{expect: {name: Save}}]", "give role"},
		{"steps: [{expect: {role: button, selector: b}}]", "role"},
		{"steps: [{expect: {attribute: {name: x}}}]", "attribute"},
		{"steps: [{expect: {request: {method: GET}}}]", "url"},
		{"steps: [{expect: {request: {url: /a, status: 99}}}]", "status"},
		{"steps: [{expect: {request: {url: /a, json: {path: \"a..b\", equals: 1}}}}]", "dotted"},
		{"steps: [{expect: {request: {url: /a}, selector: x}}]", "stands alone"},
	} {
		_, err := Parse([]byte(base + tc.yaml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.yaml, err, tc.want)
		}
	}
	// Too many cells.
	var b strings.Builder
	b.WriteString(base + "viewports: [desktop, tablet, mobile, {name: a, width: 300, height: 300}, {name: b, width: 301, height: 300}, {name: c, width: 302, height: 300}, {name: d, width: 303, height: 300}, {name: e, width: 304, height: 300}, {name: f, width: 305, height: 300}, {name: g, width: 306, height: 300}]\nmatrix:\n")
	for i := range 51 {
		b.WriteString("  - {name: m" + string(rune('a'+i/26)) + string(rune('a'+i%26)) + ", vars: {}}\n")
	}
	b.WriteString("steps: [{goto: /}]\n")
	if _, err := Parse([]byte(b.String())); err == nil || !strings.Contains(err.Error(), "matrix entries") {
		t.Errorf("51 matrix entries: %v", err)
	}
}

func TestSessionBody(t *testing.T) {
	c := mustParse(t, "name: x\nurl: https://a.test/\ncontext: {id: ctx_1}\nresourceMap: {id: map_1}\nsteps: [{goto: /}]\n")
	x := &runner{check: c}
	b, _ := json.Marshal(x.sessionBody())
	want := `{"browserSettings":{"context":{"id":"ctx_1","persist":false},"mode":"automation","recordSession":true,"resourceMap":{"id":"map_1","mode":"strict"}},"timeout":1800}`
	if string(b) != want {
		t.Fatalf("body %s\nwant %s", b, want)
	}
	x.check = mustParse(t, "name: x\nurl: https://a.test/\nsteps: [{goto: /}]\n")
	if b, _ = json.Marshal(x.sessionBody()); string(b) != `{"browserSettings":{"mode":"automation","recordSession":true},"timeout":1800}` {
		t.Fatalf("plain body %s", b)
	}
}

func TestPreflightV2(t *testing.T) {
	c := mustParse(t, "name: x\nurl: https://a.test/\ncontext: {id: ctx_1}\nsteps: [{goto: /}]\n")
	if _, err := Preflight(Options{Check: c, ForkFrom: "sess_1"}); err == nil || !strings.Contains(err.Error(), "fork") {
		t.Fatalf("fork with a context: %v", err)
	}
	if _, err := Preflight(Options{Check: c, Parallel: 51}); err == nil {
		t.Fatal("--parallel 51 was accepted")
	}
	if _, err := Preflight(Options{Check: c, ForkFrom: "a b"}); err == nil {
		t.Fatal("a bad --fork-from was accepted")
	}
	dir := t.TempDir()
	s := mustParse(t, "name: x\nurl: https://a.test/\nstorageState: state.json\nsteps: [{goto: /}]\n")
	in := CheckInput{Check: s, Path: filepath.Join(dir, "check.yml")}
	if _, err := Preflight(Options{Checks: []CheckInput{in}}); err == nil || !strings.Contains(err.Error(), "storageState") {
		t.Fatalf("a missing state file: %v", err)
	}
	state := `{"cookies":[{"name":"sid","value":"cookie-value-123","domain":"a.test","path":"/"}],"origins":[{"origin":"https://a.test","localStorage":[{"name":"t","value":"ls-value-456"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Preflight(Options{Checks: []CheckInput{in}}); err != nil {
		t.Fatal(err)
	}
	st, _ := readStorageState(in)
	sc := &scrubber{}
	st.secrets(sc)
	if got := sc.text("a cookie-value-123 and ls-value-456"); strings.Contains(got, "value-") {
		t.Fatalf("state values not masked: %s", got)
	}
	for _, bad := range []string{`{"cookies":[{"name":"a","value":"b"}]}`, `{"origins":[{"origin":"https://a.test/path"}]}`, `{}`, `[]`} {
		_ = os.WriteFile(filepath.Join(dir, "state.json"), []byte(bad), 0o600)
		if _, err := readStorageState(in); err == nil {
			t.Errorf("state %s was accepted", bad)
		}
	}
}

func TestURLPattern(t *testing.T) {
	target, _ := url.Parse("https://app.test/start")
	for _, tc := range []struct {
		pattern, u string
		want       bool
	}{
		{"/api/me", "https://app.test/api/me?user=ada", true},
		{"/api/me", "https://app.test/api/me/x", false},
		{"/api/me?user=ada", "https://app.test/api/me?user=ada", true},
		{"/api/me?user=ada", "https://app.test/api/me?user=bob", false},
		{"/api/*/items", "https://app.test/api/7/items", true},
		{"https://cdn.test/*.js", "https://cdn.test/a/b.js?v=1", true},
		{"/api/me", "https://other.test/api/me", false},
		{"/a.b", "https://app.test/aXb", false},
	} {
		p, err := compileURL(target, tc.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.match(tc.u); got != tc.want {
			t.Errorf("%s ~ %s = %v, want %v", tc.pattern, tc.u, got, tc.want)
		}
	}
	if _, err := compileURL(target, "api/me"); err == nil {
		t.Error("a relative pattern was accepted")
	}
}

func TestJSONAt(t *testing.T) {
	var doc any
	_ = json.Unmarshal([]byte(`{"user":{"name":"ada"},"items":[{"id":1},{"id":2}]}`), &doc)
	for path, want := range map[string]string{"user.name": `"ada"`, "items.1.id": "2", "items": `[{"id":1},{"id":2}]`} {
		v, ok := jsonAt(doc, path)
		b, _ := json.Marshal(v)
		if !ok || string(b) != want {
			t.Errorf("%s = %s %v", path, b, ok)
		}
	}
	for _, path := range []string{"user.age", "items.2.id", "items.x", "user.name.first"} {
		if _, ok := jsonAt(doc, path); ok {
			t.Errorf("%s was found", path)
		}
	}
}

func TestConcatList(t *testing.T) {
	got := concatList([]frame{{"f000001.jpg", 10}, {"f000002.jpg", 10.5}, {"f000003.jpg", 30}, {"f000004.jpg", 30.001}})
	want := "ffconcat version 1.0\nfile f000001.jpg\nduration 0.500\nfile f000002.jpg\nduration 10.000\nfile f000003.jpg\nduration 0.067\nfile f000004.jpg\nduration 1.000\nfile f000004.jpg\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestHARMasks(t *testing.T) {
	x := &runner{s: &scrubber{}, netByID: map[string]*netEntry{}}
	ev := func(method, params string) { x.netEvent(event{Method: method, Params: json.RawMessage(params)}) }
	ev("Network.requestWillBeSent", `{"requestId":"1","type":"Fetch","timestamp":1,"wallTime":1700000000,"request":{"url":"https://app.test/api?token=abc123secret","method":"POST","headers":{"Authorization":"Bearer zzz","Accept":"*/*","Cookie":"sid=1"},"postData":"hello"}}`)
	ev("Network.responseReceived", `{"requestId":"1","timestamp":1.2,"response":{"status":302,"statusText":"Found","headers":{"Set-Cookie":"sid=2","Content-Type":"text/plain","Location":"https://app.test/next?code=xyz"},"mimeType":"text/plain","protocol":"h2"}}`)
	ev("Network.loadingFinished", `{"requestId":"1","timestamp":1.5,"encodedDataLength":42}`)
	ev("Network.requestWillBeSent", `{"requestId":"2","timestamp":2,"wallTime":1700000001,"request":{"url":"data:image/png;base64,xx","method":"GET","headers":{}}}`)
	b, _ := json.Marshal(x.har())
	s := string(b)
	for _, leak := range []string{"abc123secret", "zzz", "sid=", "code=xyz", "hello", "data:image"} {
		if strings.Contains(s, leak) {
			t.Errorf("HAR holds %q: %s", leak, s)
		}
	}
	for _, keep := range []string{`"version":"1.2"`, `"status":302`, `"name":"Accept","value":"*/*"`, `"bodySize":5`, `"size":42`, `"time":500`, `"wait":200`} {
		if !strings.Contains(s, keep) {
			t.Errorf("HAR lacks %s: %s", keep, s)
		}
	}
	// A redirect closes the first hop and starts the next.
	ev("Network.requestWillBeSent", `{"requestId":"3","timestamp":3,"wallTime":1700000002,"request":{"url":"https://app.test/a","method":"GET","headers":{}}}`)
	ev("Network.requestWillBeSent", `{"requestId":"3","timestamp":3.1,"wallTime":1700000002.1,"request":{"url":"https://app.test/b","method":"GET","headers":{}},"redirectResponse":{"status":301,"headers":{}}}`)
	if len(x.net) != 3 || x.net[1].status != 301 || !x.net[1].done || x.net[2].url != "https://app.test/b" {
		t.Fatalf("redirect: %+v %+v", x.net[1], x.net[2])
	}
}

func TestMapClaim(t *testing.T) {
	c := mustParse(t, "name: x\nurl: https://a.test/\nresourceMap: {id: map_1}\nsteps: [{goto: /}]\n")
	x := &runner{check: c}
	if cl := x.mapClaim(); cl == nil || cl.Result != "fail" {
		t.Fatalf("no report: %+v", cl)
	}
	x.mapRep = &mapReport{Served: 5}
	if cl := x.mapClaim(); cl.Result != "pass" {
		t.Fatalf("clean report: %+v", cl)
	}
	x.mapRep = &mapReport{Served: 5, Blocked: 1, Unmapped: []mapMiss{{"blocked", "GET", "https://a.test/x?k=v"}}}
	if cl := x.mapClaim(); cl.Result != "fail" || !strings.Contains(cl.Error, "1 requests") || strings.Contains(cl.Error, "k=v") {
		t.Fatalf("unmapped: %+v", cl)
	}
	// Connections the browser makes for itself are refused, noted, and
	// don't fail the claim; a cut list counts them all.
	x.mapRep = &mapReport{Served: 5, Failed: 2, Unmapped: []mapMiss{{"socket", "CONNECT", "update.googleapis.com:443"}, {"socket", "CONNECT", "accounts.google.com:443"}}}
	if cl := x.mapClaim(); cl.Result != "pass" || len(x.notes) != 1 {
		t.Fatalf("sockets: %+v %v", cl, x.notes)
	}
	x.mapRep = &mapReport{Served: 5, Failed: 2, Unmapped: []mapMiss{{"socket", "CONNECT", "a:443"}, {"miss", "GET", "https://a.test/y"}}}
	if cl := x.mapClaim(); cl.Result != "fail" || !strings.Contains(cl.Error, "1 requests") || !strings.Contains(cl.Error, "/y") {
		t.Fatalf("socket and miss: %+v", cl)
	}
	x.mapRep = &mapReport{Served: 5, Failed: maxMapMisses, Unmapped: make([]mapMiss, maxMapMisses)}
	for i := range x.mapRep.Unmapped {
		x.mapRep.Unmapped[i].Outcome = "socket"
	}
	if cl := x.mapClaim(); cl.Result != "fail" {
		t.Fatalf("cut list: %+v", cl)
	}
	x.mapRep = &mapReport{Served: 5, Dropped: 2}
	if cl := x.mapClaim(); cl.Result != "fail" {
		t.Fatalf("dropped: %+v", cl)
	}
	x.check = mustParse(t, "name: x\nurl: https://a.test/\nresourceMap: {id: map_1, mode: passthrough}\nsteps: [{goto: /}]\n")
	if x.mapClaim() != nil {
		t.Fatal("passthrough made a claim")
	}
}

func stagedProof(t *testing.T, signer Signer) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "proof")
	st, err := newStaging(out)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"steps.json": "[]", "cells/a/steps.json": "[1]"} {
		if err := st.write(name, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	m := Manifest{SHA: "0123456", Claims: []Claim{{Claim: "c", Result: "pass"}}, Digests: st.digests()}
	if signer != nil {
		m.Signed = SignatureFile
	}
	b, _ := json.Marshal(m)
	if err := st.write("manifest.json", b); err != nil {
		t.Fatal(err)
	}
	if signer != nil {
		if err := st.sign(t.Context(), signer); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.commit(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCheckProof(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	signer, verifier := Ed25519Signer{Key: priv, KeyID: "test"}, Ed25519Verifier{Key: pub}
	dir := stagedProof(t, signer)
	if res, err := CheckProof(dir, verifier); err != nil || res.Files != 2 || !res.SignatureChecked {
		t.Fatalf("untouched proof: %+v %v", res, err)
	}
	tamper := func(name string, do func(p string)) {
		t.Helper()
		d := stagedProof(t, signer)
		do(filepath.Join(d, filepath.FromSlash(name)))
		if _, err := CheckProof(d, verifier); !errors.Is(err, ErrTampered) {
			t.Errorf("%s: got %v, want ErrTampered", name, err)
		}
	}
	tamper("cells/a/steps.json", func(p string) { _ = os.WriteFile(p, []byte("[2]"), 0o600) })
	tamper("steps.json", func(p string) { _ = os.Remove(p) })
	tamper("extra.png", func(p string) { _ = os.WriteFile(p, []byte("x"), 0o600) })
	tamper("manifest.json", func(p string) {
		b, _ := os.ReadFile(p)
		_ = os.WriteFile(p, []byte(strings.Replace(string(b), `"pass"`, `"fail"`, 1)), 0o600)
	})
	tamper(SignatureFile, func(p string) { _ = os.Remove(p) })
	// A link in the folder is refused.
	tamper("link.json", func(p string) { _ = os.Symlink(filepath.Join(filepath.Dir(p), "steps.json"), p) })
	// Without a verifier the digests are still checked; another key fails.
	other, _, _ := ed25519.GenerateKey(nil)
	if _, err := CheckProof(dir, Ed25519Verifier{Key: other}); !errors.Is(err, ErrTampered) {
		t.Fatalf("another key: %v", err)
	}
	unsigned := stagedProof(t, nil)
	if res, err := CheckProof(unsigned, nil); err != nil || res.Signed {
		t.Fatalf("unsigned proof: %+v %v", res, err)
	}
	if _, err := CheckProof(unsigned, verifier); !errors.Is(err, ErrTampered) {
		t.Fatalf("unsigned proof with a verifier: %v", err)
	}
}

// Cells add their sessions' keys while others redact.
func TestScrubberConcurrent(t *testing.T) {
	s := &scrubber{}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			k := strings.Repeat(string(rune('a'+i)), 12)
			s.add(k)
			if got := s.text("x " + k + " y"); strings.Contains(got, k) {
				t.Errorf("%s not masked: %s", k, got)
			}
		})
	}
	wg.Wait()
	st, _ := newStaging(filepath.Join(t.TempDir(), "p"))
	for i := range 50 {
		wg.Go(func() { _ = st.write("f"+strings.Repeat("x", i)+".json", []byte("{}")) })
	}
	wg.Wait()
	if len(st.files) != 50 {
		t.Fatalf("%d files", len(st.files))
	}
}

func TestCommentCells(t *testing.T) {
	dir := t.TempDir()
	m := Manifest{SHA: "0123456789ab", Check: "App", Claims: []Claim{{Claim: "desktop: it works", Result: "pass", Evidence: []string{"cells/desktop/video.mp4"}}},
		Files: []string{"cells/desktop/video.mp4", "cells/desktop/network.har", "cells/desktop/trace.json", "manifest.json"},
		Cells: []CellSummary{{Name: "desktop", Dir: "cells/desktop", Viewport: "desktop 1280x800", Result: "pass", TotalMS: 1500}}}
	b, _ := json.Marshal(m)
	_ = os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o600)
	md, err := Comment(CommentOptions{Dir: dir, ID: "x", Links: map[string]string{"cells/desktop/video.mp4": "https://example.test/v"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Run | Viewport |", "| desktop | desktop 1280x800 | pass | 1.5 s |", "[cells/desktop/video.mp4](https://example.test/v)", "cells/desktop/network.har"} {
		if !strings.Contains(md, want) {
			t.Errorf("comment lacks %q:\n%s", want, md)
		}
	}
}

func TestOptionsSecretsNeverPrintV2(t *testing.T) {
	o := Options{Key: secret.New("obk_live_supersecretvalue")}
	b, _ := json.Marshal(o.inputs())
	if strings.Contains(string(b), "supersecret") {
		t.Fatal(string(b))
	}
}

// SecretsIn skips a pattern only when its required literals are missing; it
// must find what running every pattern finds.
func TestSecretsInPrefilter(t *testing.T) {
	all := func(text string) []string {
		var kinds []string
		for _, p := range secretPatterns {
			for _, m := range p.re.FindAllStringSubmatch(text, -1) {
				if m[p.value] != Mask {
					kinds = append(kinds, p.kind)
					break
				}
			}
		}
		return kinds
	}
	samples := []string{
		"-----BEGIN RSA PRIVATE KEY-----", "AKIAABCDEFGHIJKLMNOP", "ASIAABCDEFGHIJKLMNOP",
		"ghp_" + strings.Repeat("a", 36), "gho_" + strings.Repeat("a", 36), "github_pat_" + strings.Repeat("a", 22),
		"sk-" + strings.Repeat("a", 20), "rk_live_" + strings.Repeat("a", 16), "sk_test_" + strings.Repeat("a", 16),
		"AIza" + strings.Repeat("a", 35), "xoxb-" + strings.Repeat("a", 10), "eyJabcdefgh.abcdefgh.abcdefgh",
		"Bearer " + strings.Repeat("a", 16), "BASIC " + strings.Repeat("a", 16) + "==", "bEaReR\t" + strings.Repeat("a", 16),
		`"password": "hunter22"`, `PASSWD="hunter22"`, `"Secret" = "hunter22"`, `api_key:"hunter22"`, `API-KEY:"hunter22"`,
		`apikey: "hunter22"`, `"token":"hunter22"`,
		// Letters (?i) folds to ASCII: the long s and the Kelvin sign.
		`"paſſword": "hunter22"`, `"toKen": "hunter22"`, "baſic " + strings.Repeat("a", 16),
		// Near misses.
		"Bearer short", `"password": "short"`, "AKIA123", "the token was used", "api docs", "sk-short",
		`"password": "` + Mask + `"`, "Bearer " + Mask,
	}
	for _, s := range samples {
		for _, text := range []string{s, "noise " + s + " noise", strings.Repeat("x", 4096) + "\n" + s} {
			if got, want := SecretsIn(text), all(text); !slices.Equal(got, want) {
				t.Errorf("%q: got %v, want %v", s, got, want)
			}
		}
	}
	for _, s := range []string{`"paſſword": "hunter22"`, `"toKen": "hunter22"`} {
		if len(SecretsIn(s)) == 0 {
			t.Errorf("%q: not found", s)
		}
	}
}

// A second scan checks again only what changed since the last clean one,
// and everything again once the run knows a new secret.
func TestScanRechecks(t *testing.T) {
	s := newScrubber()
	st, err := newStaging(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		if err := st.write(fmt.Sprintf("cells/r%02d/steps.json", i), []byte(`[{"name":"goto /","note":"value-later-known"}]`)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.scan(s, false); err != nil {
		t.Fatal(err)
	}
	if err := st.write("manifest.json", []byte(`{"k":"ghp_`+strings.Repeat("Z", 36)+`"}`)); err != nil {
		t.Fatal(err)
	}
	var r *Refusal
	if _, err := st.scan(s, false); !errors.As(err, &r) || !strings.Contains(err.Error(), "manifest.json") {
		t.Fatalf("new file with a token: %v", err)
	}
	delete(st.files, "manifest.json")
	if _, err := st.scan(s, false); err != nil {
		t.Fatal(err)
	}
	st.files["cells/r03/steps.json"] = []byte("ghp_" + strings.Repeat("Y", 36))
	if _, err := st.scan(s, false); !errors.As(err, &r) || !strings.Contains(err.Error(), "r03") {
		t.Fatalf("changed file: %v", err)
	}
	st.files["cells/r03/steps.json"] = []byte("[]")
	if _, err := st.scan(s, false); err != nil {
		t.Fatal(err)
	}
	s.add("value-later-known")
	_, err = st.scan(s, false)
	if !errors.As(err, &r) || len(r.Reasons) != 19 {
		t.Fatalf("after a new secret, every file holding it: %v", err)
	}
}

func TestAPIErrors(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	x := &runner{o: Options{Base: slow.URL, HTTP: &http.Client{Timeout: 100 * time.Millisecond}}}
	if _, err := x.api(t.Context(), http.MethodPost, "/v1/sessions", map[string]any{}, nil); err == nil || !strings.Contains(err.Error(), "did not answer POST /v1/sessions in time") {
		t.Fatalf("a server that does not answer: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.api(ctx, http.MethodGet, "/v1/sessions", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled call: %v", err)
	}
	x.o.Base = "http://127.0.0.1:1"
	if _, err := x.api(t.Context(), http.MethodGet, "/v1/sessions", nil, nil); err == nil || !strings.Contains(err.Error(), "could not reach OpenBase") {
		t.Fatalf("no server: %v", err)
	}
}
