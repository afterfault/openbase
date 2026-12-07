// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func guideEnv(t *testing.T) Env {
	t.Helper()
	return Env{GOOS: runtime.GOOS, Home: t.TempDir(), Getenv: func(string) string { return "" }}
}

func guideReq(t *testing.T, e Env, id string) Request {
	t.Helper()
	c, ok := Find(id)
	if !ok {
		t.Fatalf("no client %q", id)
	}
	return Request{Client: c, Env: e, Name: "openbase"}
}

func applyGuide(t *testing.T, plan func(Request) (FileChange, error), r Request) FileChange {
	t.Helper()
	f, err := plan(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyFile(f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestGuidesCoverEveryClient(t *testing.T) {
	for _, c := range Clients() {
		if _, ok := guides[c.ID]; !ok {
			t.Errorf("%s has no guide entry", c.ID)
		}
	}
	for id := range guides {
		if _, ok := Find(id); !ok {
			t.Errorf("guide entry %q names no client", id)
		}
	}
}

func TestSkillContent(t *testing.T) {
	s := SkillContent()
	if !bytes.HasPrefix(s, []byte("---\nname: openbase\ndescription: ")) {
		t.Fatalf("SKILL.md must start with its frontmatter, got %q", s[:40])
	}
	if !bytes.Contains(s, []byte(skillSource)) {
		t.Fatal("SKILL.md lacks the source line that marks it as the openbase skill")
	}
	if bytes.Contains(s, []byte("\r")) {
		t.Fatal("SKILL.md has CR line ends")
	}
}

func TestSkillInstallUpdateRemove(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "claude-code")
	p := filepath.Join(e.Home, ".claude", "skills", "openbase", "SKILL.md")
	if got := SkillPath(r.Client, e, false, ""); filepath.Clean(got) != p {
		t.Fatalf("path %s, want %s", got, p)
	}
	if f := applyGuide(t, PlanSkill, r); !f.Changed() || f.Existed {
		t.Fatalf("first install: %+v", f)
	}
	if b, _ := os.ReadFile(p); !bytes.Equal(b, SkillContent()) {
		t.Fatal("installed SKILL.md differs from the embedded one")
	}
	if f, _ := PlanSkill(r); f.Changed() {
		t.Fatal("second run would change the skill")
	}
	old := "---\nname: openbase\n---\n" + skillSource + "\nold text\n"
	if err := os.WriteFile(p, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if f := applyGuide(t, PlanSkill, r); !f.Changed() || !f.Existed {
		t.Fatalf("update: %+v", f)
	}
	if b, _ := os.ReadFile(p); !bytes.Equal(b, SkillContent()) {
		t.Fatal("an older openbase skill was not updated")
	}
	r.Remove = true
	if f := applyGuide(t, PlanSkill, r); !f.Delete {
		t.Fatalf("remove: %+v", f)
	}
	if _, err := os.Stat(filepath.Dir(p)); !os.IsNotExist(err) {
		t.Fatalf("skill folder still there: %v", err)
	}
	if f, _ := PlanSkill(r); f.Changed() {
		t.Fatal("removing twice would change something")
	}
}

func TestSkillLeavesAnotherSkillAlone(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "codex")
	p := SkillPath(r.Client, e, false, "")
	if !strings.Contains(filepath.ToSlash(p), "/.agents/skills/openbase/SKILL.md") {
		t.Fatalf("codex skill path %s", p)
	}
	mine := []byte("---\nname: openbase\ndescription: my own\n---\n")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, mine, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, remove := range []bool{false, true} {
		r.Remove = remove
		if f := applyGuide(t, PlanSkill, r); f.Skip == "" {
			t.Fatalf("remove=%v: a foreign skill was not skipped", remove)
		}
		if b, _ := os.ReadFile(p); !bytes.Equal(b, mine) {
			t.Fatalf("remove=%v: a foreign skill was changed", remove)
		}
	}
}

func TestSkillLeavesALinkedCopyAlone(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "claude-code")
	p := SkillPath(r.Client, e, false, "")
	src := filepath.Join(t.TempDir(), "openbase")
	_ = os.MkdirAll(src, 0o755)
	_ = os.MkdirAll(filepath.Dir(filepath.Dir(p)), 0o755)
	if err := os.Symlink(src, filepath.Dir(p)); err != nil {
		t.Skipf("cannot make a symbolic link here: %v", err)
	}
	if f := applyGuide(t, PlanSkill, r); f.Skip == "" {
		t.Fatal("a linked skill folder was not skipped")
	}
	if _, err := os.Stat(filepath.Join(src, "SKILL.md")); !os.IsNotExist(err) {
		t.Fatal("wrote through the link")
	}
}

func TestRuleAddKeepsFileAndRemoveRestoresIt(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "claude-code")
	p, _ := RulePath(r.Client, e, false, "")
	orig := "# My rules\n\nAlways run the tests.\n"
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	applyGuide(t, PlanRule, r)
	got, _ := os.ReadFile(p)
	if want := orig + "\n" + ruleText + "\n"; string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if f, _ := PlanRule(r); f.Changed() {
		t.Fatal("second run would change the rule file")
	}
	r.Remove = true
	if f := applyGuide(t, PlanRule, r); f.Delete {
		t.Fatal("removing the section would delete the user's file")
	}
	if got, _ := os.ReadFile(p); string(got) != orig {
		t.Fatalf("after remove got %q, want %q", got, orig)
	}
}

func TestRuleNewFileAndCRLF(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "gemini-cli")
	p, _ := RulePath(r.Client, e, false, "")
	applyGuide(t, PlanRule, r)
	if got, _ := os.ReadFile(p); string(got) != ruleText+"\n" {
		t.Fatalf("new file: %q", got)
	}
	crlf := "one\r\ntwo\r\n"
	if err := os.WriteFile(p, []byte(crlf), 0o644); err != nil {
		t.Fatal(err)
	}
	applyGuide(t, PlanRule, r)
	got, _ := os.ReadFile(p)
	if strings.Count(string(got), "\n") != strings.Count(string(got), "\r\n") {
		t.Fatalf("mixed line ends: %q", got)
	}
}

func TestRuleReplacesAnOlderSectionInPlace(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "codex")
	p, _ := RulePath(r.Client, e, false, "")
	before := "top\n\n" + ruleBegin + " old -->\nold words\n" + ruleEnd + "\n\nbottom\n"
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	applyGuide(t, PlanRule, r)
	if got, _ := os.ReadFile(p); string(got) != "top\n\n"+ruleText+"\n\nbottom\n" {
		t.Fatalf("got %q", got)
	}
}

func TestRuleRefusesABrokenSection(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "codex")
	p, _ := RulePath(r.Client, e, false, "")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	for _, text := range []string{
		"a\n" + ruleBegin + " -->\nno end\n",
		ruleText + "\n" + ruleText + "\n",
	} {
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanRule(r); err == nil {
			t.Fatalf("no error for %q", text)
		}
	}
}

func TestRuleOwnFileIsDeletedOnRemove(t *testing.T) {
	e := guideEnv(t)
	r := guideReq(t, e, "roo")
	p, _ := RulePath(r.Client, e, false, "")
	if filepath.Base(p) != "openbase.md" {
		t.Fatalf("roo rule path %s", p)
	}
	applyGuide(t, PlanRule, r)
	r.Remove = true
	if f := applyGuide(t, PlanRule, r); !f.Delete {
		t.Fatalf("own rule file not deleted: %+v", f)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("openbase.md still there")
	}
}

func TestGuideSkipsWhatAToolDoesNotHave(t *testing.T) {
	e := guideEnv(t)
	for id, want := range map[string]string{"cursor": "settings", "vscode": "settings", "claude-desktop": "settings"} {
		f, err := PlanRule(guideReq(t, e, id))
		if err != nil || !strings.Contains(f.Skip, want) {
			t.Errorf("%s rule: %+v %v", id, f, err)
		}
	}
	if f, _ := PlanSkill(guideReq(t, e, "claude-desktop")); f.Skip == "" {
		t.Error("claude-desktop has no skills folder but was not skipped")
	}
}

func TestGuideProjectPaths(t *testing.T) {
	e := guideEnv(t)
	dir := t.TempDir()
	for id, want := range map[string][2]string{
		"claude-code": {".claude/skills/openbase/SKILL.md", "CLAUDE.md"},
		"codex":       {".agents/skills/openbase/SKILL.md", "AGENTS.md"},
		"vscode":      {".github/skills/openbase/SKILL.md", "AGENTS.md"},
		"cline":       {".cline/skills/openbase/SKILL.md", ".clinerules/openbase.md"},
	} {
		c, _ := Find(id)
		if got := SkillPath(c, e, true, dir); got != filepath.Join(dir, filepath.FromSlash(want[0])) {
			t.Errorf("%s skill: %s", id, got)
		}
		if got, _ := RulePath(c, e, true, dir); got != filepath.Join(dir, filepath.FromSlash(want[1])) {
			t.Errorf("%s rule: %s", id, got)
		}
	}
}
