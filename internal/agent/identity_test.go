// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func scrubCase(method, field, script string) []byte {
	b, _ := json.Marshal(map[string]any{"id": 7, "sessionId": "S1", "method": method, "params": map[string]any{field: script, "returnByValue": true}})
	return b
}

func scriptOf(t *testing.T, msg []byte, field string) string {
	t.Helper()
	var v struct{ Params map[string]any }
	if err := json.Unmarshal(msg, &v); err != nil {
		t.Fatalf("%s: %v", msg, err)
	}
	s, _ := v.Params[field].(string)
	return s
}

// A client's trailing source URL comment is removed from the scripts it
// runs; nothing else in a script or a command changes.
func TestScrubSourceURL(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"playwright", "() => 1\n//# sourceURL=__playwright_evaluation_script__", "() => 1\n"},
		{"puppeteer", "1 + 1\n//# sourceURL=pptr:evaluate;foo%20bar", "1 + 1\n"},
		{"old at form and spaces", "x\n  //@ sourceURL=a.js  \n\t", "x\n"},
		{"carriage return", "x\r//# sourceURL=a.js", "x\r"},
		{"line separator", "x\u2028//# sourceURL=a.js", "x\u2028"},
		{"only line", "//# sourceURL=a.js", ""},
		{"not last line", "//# sourceURL=a.js\nwork()", "//# sourceURL=a.js\nwork()"},
		{"inside a string", "x = '\n//# sourceURL=a.js'", "x = '\n//# sourceURL=a.js'"},
		{"string on one line", "f(\"//# sourceURL=a.js\")", "f(\"//# sourceURL=a.js\")"},
		{"template literal", "s = `a\n//# sourceURL=b`", "s = `a\n//# sourceURL=b`"},
		{"block comment", "/*\n//# sourceURL=a*/", "/*\n//# sourceURL=a*/"},
		{"after code on its line", "x() //# sourceURL=a.js", "x() //# sourceURL=a.js"},
		{"source map", "x\n//# sourceMappingURL=a.map", "x\n//# sourceMappingURL=a.map"},
		{"html in script", "a < b && c > d\n//# sourceURL=a", "a < b && c > d\n"},
	} {
		for method, field := range scrubbedFields {
			out := scrubSourceURL(scrubCase(method, field, c.in))
			if got := scriptOf(t, out, field); got != c.want {
				t.Errorf("%s %s: got %q, want %q", c.name, method, got, c.want)
			}
			var v struct {
				ID        int
				SessionID string
				Method    string
				Params    map[string]any
			}
			if err := json.Unmarshal(out, &v); err != nil || v.ID != 7 || v.SessionID != "S1" || v.Method != method || v.Params["returnByValue"] != true {
				t.Errorf("%s %s: the rest of the command changed: %s", c.name, method, out)
			}
		}
	}
}

// Commands other than the script ones, a sourceURL in another parameter
// (a call's argument), and messages it cannot read pass untouched.
func TestScrubSourceURLLeavesOthers(t *testing.T) {
	keep := [][]byte{
		scrubCase("Runtime.getProperties", "expression", "x\n//# sourceURL=a"),
		[]byte(`{"id":1,"method":"Runtime.callFunctionOn","params":{"functionDeclaration":"(a) => a","arguments":[{"value":"x\n//# sourceURL=a"}]}}`),
		[]byte(`{"id":1,"method":"Runtime.evaluate","params":{"expression":42,"note":"sourceURL="}}`),
		[]byte(`{"id":1,"method":"Runtime.evaluate","params":"sourceURL="}`),
		[]byte(`{"id":1,"method":"Runtime.evaluate","params":{"expression":"x\n//# sourceURL=a"`),
		[]byte(`{"id":1,"method":"Runtime.compileScript","params":{"expression":"x","sourceURL":"a.js","persistScript":true}}`),
	}
	for _, msg := range keep {
		if out := scrubSourceURL(msg); string(out) != string(msg) {
			t.Errorf("changed %s into %s", msg, out)
		}
	}
	// The caller's buffer is never written to.
	msg := scrubCase("Runtime.evaluate", "expression", "1\n//# sourceURL=a")
	orig := slices.Clone(msg)
	_ = scrubSourceURL(msg)
	if string(msg) != string(orig) {
		t.Fatal("scrubSourceURL modified its input")
	}
}

func TestIdentityScript(t *testing.T) {
	s := identityScript("de-DE")
	tail := regexp.MustCompile(`\)\((\{.*\})\);\n//# sourceURL=([0-9a-f]{24})\n$`).FindStringSubmatch(s)
	if !strings.HasPrefix(s, "(") || !strings.Contains(s, "\nfunction (cfg) {") || tail == nil {
		t.Fatalf("unexpected shape: %.80s ... %s", s, s[max(0, len(s)-200):])
	}
	var id identitySettings
	if err := json.Unmarshal([]byte(tail[1]), &id); err != nil {
		t.Fatal(err)
	}
	if id.Tag != tail[2] || id.Platform != windowsNavigatorPlatform || id.GPU == nil || id.GPU.Renderer != windowsGPU.Renderer || id.MaxCores != desktopCores {
		t.Fatalf("settings %+v", id)
	}
	if len(id.Voices) == 0 || id.Voices[0].Lang != "de-DE" || !id.Voices[0].Default {
		t.Fatalf("voices %+v", id.Voices)
	}
	// Each session's tag is its own: no page can predict it.
	other := regexp.MustCompile(`sourceURL=([0-9a-f]{24})`).FindStringSubmatch(identityScript("de-DE"))
	if other == nil || other[1] == id.Tag {
		t.Fatalf("tags repeat: %v %s", other, id.Tag)
	}
}

func TestSpeechVoices(t *testing.T) {
	for _, locale := range []string{"en-US", "de-DE", "ja-JP", "xx-YY", ""} {
		v := speechVoices(locale)
		names := map[string]bool{}
		defaults := 0
		for _, x := range v {
			if names[x.Name] || x.VoiceURI != x.Name || x.Name == "" || x.Lang == "" {
				t.Errorf("%s: bad or repeated voice %+v", locale, x)
			}
			names[x.Name] = true
			if x.Default {
				defaults++
			}
			// Windows' own voices are local; Chrome's Google voices are not.
			if strings.HasPrefix(x.Name, "Microsoft ") != x.LocalService {
				t.Errorf("%s: %+v", locale, x)
			}
		}
		want := locale
		if _, ok := windowsVoices[locale]; !ok {
			want = "en-US"
		}
		if defaults != 1 || !v[0].Default || v[0].Lang != want || !strings.HasPrefix(v[0].Name, "Microsoft ") {
			t.Errorf("%s: the default must be the first, a Windows voice of %s: %+v", locale, want, v[:2])
		}
		if len(v) != len(windowsVoices[want])+len(googleVoices) {
			t.Errorf("%s: %d voices", locale, len(v))
		}
	}
}

// The WebGL profile is one GPU: Direct3D 11 through ANGLE, with limits
// that agree with each other (a page can derive some from others).
func TestWindowsGPUIsConsistent(t *testing.T) {
	g := windowsGPU
	if !strings.HasPrefix(g.Renderer, "ANGLE (Intel, ") || !strings.HasSuffix(g.Renderer, "Direct3D11 vs_5_0 ps_5_0, D3D11)") || g.Vendor != "Google Inc. (Intel)" {
		t.Fatalf("renderer %q vendor %q", g.Renderer, g.Vendor)
	}
	for _, s := range []string{"SwiftShader", "Mesa", "llvmpipe", "Linux", "OpenGL"} {
		if strings.Contains(g.Renderer+g.Vendor, s) {
			t.Fatalf("renderer names %s", s)
		}
	}
	n := func(m map[string]any, e int) int {
		t.Helper()
		v, ok := m[strconv.Itoa(e)].(int)
		if !ok {
			t.Fatalf("limit 0x%X missing", e)
		}
		return v
	}
	w1, w2 := g.WebGL, g.WebGL2
	for k, v := range w1 {
		if !jsonEqual(w2[k], v) {
			t.Errorf("WebGL 2 limit %s = %v, WebGL 1 %v", k, w2[k], v)
		}
	}
	if n(w2, glMaxVaryingComponents) != 4*n(w1, glMaxVaryingVectors) {
		t.Error("varying components != 4 * varying vectors")
	}
	if n(w2, glMaxVertexUniformComponents) != 4*n(w1, glMaxVertexUniformVectors) || n(w2, glMaxFragmentUniformComponents) != 4*n(w1, glMaxFragmentUniformVectors) {
		t.Error("uniform components != 4 * uniform vectors")
	}
	const blockComponents = 16384 // MAX_UNIFORM_BLOCK_SIZE, 65536 bytes
	if n(w2, glMaxCombinedVertexUniformComponents) != n(w2, glMaxVertexUniformBlocks)*blockComponents+n(w2, glMaxVertexUniformComponents) ||
		n(w2, glMaxCombinedFragmentUniformComponents) != n(w2, glMaxFragmentUniformBlocks)*blockComponents+n(w2, glMaxFragmentUniformComponents) {
		t.Error("combined uniform components disagree with the blocks")
	}
	if n(w2, glMaxCombinedUniformBlocks) != n(w2, glMaxVertexUniformBlocks)+n(w2, glMaxFragmentUniformBlocks) {
		t.Error("combined uniform blocks")
	}
	if n(w1, glMaxCombinedTextureImageUnits) != n(w1, glMaxTextureImageUnits)+n(w1, glMaxVertexTextureImageUnits) {
		t.Error("combined texture units")
	}
	for _, e := range g.HideExtensions {
		if !strings.HasPrefix(e, "WEBGL_compressed_texture_") {
			t.Errorf("hides %s", e)
		}
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// The stealth font configuration is used only by stealth sessions, and
// only where the image has it.
func TestStealthEnv(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "fonts.conf")
	saved := stealthFontConfig
	t.Cleanup(func() { stealthFontConfig = saved })
	stealthFontConfig = conf
	on := stealthCfg().Browser
	if env := stealthEnv(on); env != nil {
		t.Fatalf("missing file still set %v", env)
	}
	if err := os.WriteFile(conf, []byte("<fontconfig/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if env := stealthEnv(on); !slices.Equal(env, []string{"FONTCONFIG_FILE=" + conf}) {
		t.Fatalf("got %v", env)
	}
	if env := stealthEnv(contract.SessionConfig{}); env != nil {
		t.Fatalf("an automation session got %v", env)
	}
	cfg := stealthCfg()
	if env := childEnv(cfg, t.TempDir()); !slices.Contains(env, "FONTCONFIG_FILE="+conf) {
		t.Fatalf("childEnv lacks the font configuration: %v", env)
	}
	cfg.Browser.Stealth = nil
	for _, e := range childEnv(cfg, t.TempDir()) {
		if strings.HasPrefix(e, "FONTCONFIG_FILE=") {
			t.Fatalf("an automation session's env has %s", e)
		}
	}
}

func TestStealthUserAgent(t *testing.T) {
	if got, want := reducedWindowsUserAgent("156"), "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36"; got != want {
		t.Fatalf("got %q", got)
	}
	dir := t.TempDir()
	fake := func(out string) string {
		p := filepath.Join(dir, "chromium")
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+out+"'\n"), 0o700); err != nil { //nolint:gosec // test script
			t.Fatal(err)
		}
		return p
	}
	ua, err := stealthUserAgent(t.Context(), fake("Chromium 156.0.8078.114 built on Debian GNU/Linux 13 (trixie)"))
	if err != nil || ua != reducedWindowsUserAgent("156") {
		t.Fatalf("%q %v", ua, err)
	}
	if _, err := stealthUserAgent(t.Context(), fake("something else")); err == nil {
		t.Fatal("an unrecognized version was accepted")
	}
	if _, err := stealthUserAgent(t.Context(), filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing binary was accepted")
	}
}

func TestReplaceEnv(t *testing.T) {
	got := replaceEnv([]string{"A=1", "LANG=en_US.UTF-8", "TZ=UTC"}, []string{"TZ=Europe/Berlin", "LANGUAGE=de", "LANG=de_DE.UTF-8"})
	want := []string{"A=1", "LANG=de_DE.UTF-8", "TZ=Europe/Berlin", "LANGUAGE=de"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := replaceEnv([]string{"A=1"}, nil); !slices.Equal(got, []string{"A=1"}) {
		t.Fatal(got)
	}
}
