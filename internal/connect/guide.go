// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/afterfault/openbase/internal/safefile"
	"github.com/afterfault/openbase/skills"
)

// Besides the MCP entry, openbase connect gives the agent two things so it
// knows when to use OpenBase: the openbase skill (skills/openbase/SKILL.md)
// in the tool's skills folder, and a short marked section in the
// instructions file the tool always loads.

// skillSource marks a SKILL.md as the openbase skill, so a skill of the same
// name from somewhere else is never overwritten or deleted.
const skillSource = "<!-- source: https://github.com/afterfault/openbase/tree/main/skills/openbase -->"

// The rule section sits between these two lines.
const (
	ruleBegin = "<!-- openbase:begin"
	ruleEnd   = "<!-- openbase:end -->"
)

const ruleText = ruleBegin + " (added by openbase connect; openbase connect CLIENT --remove takes it out) -->\n" +
	"## Browser work\n" +
	"\n" +
	"Use OpenBase for anything in a web browser: opening pages, testing a localhost\n" +
	"app or a UI change, forms, console and network, screenshots, signed-in sites.\n" +
	"Use its tools (the `openbase` MCP server, or `openbase b` in a shell) before any\n" +
	"other browser tool; the `openbase` skill has the details. If OpenBase fails, say\n" +
	"what failed, then use another browser tool.\n" +
	ruleEnd

// guide says where one client loads skills and always-on instructions.
// Skill folders hold <name>/SKILL.md. An empty field means the tool has no
// such file in that scope; noUserRule then says why.
type guide struct {
	skills        func(Env) string
	projectSkills string
	rules         func(Env) string
	projectRules  string
	noUserRule    string
}

func agentsSkills(e Env) string { return e.join(e.Home, ".agents", "skills") }

func claudeDir(e Env) string {
	if d := e.get("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return e.join(e.Home, ".claude")
}

// The paths below were taken from each tool's documentation on 2026-12-06:
// Agent Skills folders (most tools read ~/.agents/skills and .agents/skills)
// and the instructions file each loads on every turn.
var guides = map[string]guide{
	// https://code.claude.com/docs/en/skills, https://code.claude.com/docs/en/memory
	"claude-code": {
		skills:        func(e Env) string { return e.join(claudeDir(e), "skills") },
		projectSkills: ".claude/skills",
		rules:         func(e Env) string { return e.join(claudeDir(e), "CLAUDE.md") },
		projectRules:  "CLAUDE.md",
	},
	"claude-desktop": {noUserRule: "Claude Desktop keeps skills and instructions in its settings, not in files"},
	// https://developers.openai.com/codex/skills, https://developers.openai.com/codex/guides/agents-md
	"codex": {
		skills: agentsSkills, projectSkills: ".agents/skills",
		rules: func(e Env) string {
			if d := e.get("CODEX_HOME"); d != "" {
				return e.join(d, "AGENTS.md")
			}
			return e.join(e.Home, ".codex", "AGENTS.md")
		},
		projectRules: "AGENTS.md",
	},
	// https://antigravity.google/docs/skills, https://antigravity.google/docs/rules
	"antigravity": {
		skills:        func(e Env) string { return e.join(e.Home, ".gemini", "config", "skills") },
		projectSkills: ".agents/skills",
		rules:         func(e Env) string { return e.join(e.Home, ".gemini", "config", "AGENTS.md") },
		projectRules:  "AGENTS.md",
	},
	// https://cursor.com/docs/skills; user rules live in Cursor's settings.
	"cursor": {
		skills: agentsSkills, projectSkills: ".agents/skills", projectRules: "AGENTS.md",
		noUserRule: "Cursor keeps user rules in its settings; --project adds the section to a project's AGENTS.md",
	},
	// https://docs.devin.ai/desktop/devin-local/customizations
	"windsurf": {
		skills: agentsSkills, projectSkills: ".agents/skills",
		rules:        func(e Env) string { return e.join(e.Home, ".devin", "global_rules.md") },
		projectRules: "AGENTS.md",
	},
	// https://code.visualstudio.com/docs/agents/reference/agent-skills-reference
	"vscode": {
		skills:        func(e Env) string { return e.join(e.Home, ".copilot", "skills") },
		projectSkills: ".github/skills", projectRules: "AGENTS.md",
		noUserRule: "Copilot keeps personal instructions in its settings; --project adds the section to a project's AGENTS.md",
	},
	// https://geminicli.com/docs/cli/skills/, https://geminicli.com/docs/cli/gemini-md
	"gemini-cli": {
		skills: agentsSkills, projectSkills: ".agents/skills",
		rules:        func(e Env) string { return e.join(e.Home, ".gemini", "GEMINI.md") },
		projectRules: "GEMINI.md",
	},
	// https://docs.cline.bot/customization/skills, https://docs.cline.bot/customization/cline-rules
	"cline": {
		skills:        func(e Env) string { return e.join(e.Home, ".cline", "skills") },
		projectSkills: ".cline/skills", projectRules: ".clinerules/openbase.md",
		noUserRule: "Cline's global rules folder moves with the Documents folder; --project adds .clinerules/openbase.md to a project",
	},
	// https://docs.roocode.com/features/skills, https://docs.roocode.com/features/custom-instructions
	"roo": {
		skills: agentsSkills, projectSkills: ".roo/skills",
		rules:        func(e Env) string { return e.join(e.Home, ".roo", "rules", "openbase.md") },
		projectRules: ".roo/rules/openbase.md",
	},
	// https://zed.dev/docs/ai/skills, https://zed.dev/docs/ai/instructions
	"zed": {
		skills: agentsSkills, projectSkills: ".agents/skills",
		rules: func(e Env) string {
			if e.GOOS == "windows" {
				if a, err := e.appData(); err == nil {
					return e.join(a, "Zed", "AGENTS.md")
				}
			}
			return e.join(e.xdgConfig(), "zed", "AGENTS.md")
		},
		projectRules: "AGENTS.md",
	},
	// https://opencode.ai/docs/skills, https://opencode.ai/docs/rules
	"opencode": {
		skills: agentsSkills, projectSkills: ".agents/skills",
		rules: func(e Env) string {
			if d := e.get("OPENCODE_CONFIG_DIR"); d != "" {
				return e.join(d, "AGENTS.md")
			}
			return e.join(e.xdgConfig(), "opencode", "AGENTS.md")
		},
		projectRules: "AGENTS.md",
	},
	// https://github.com/microsoft/FreeHand (src/freehand/session.py:
	// skill_dirs, user_instructions): $FREEHAND_HOME/skills and
	// $FREEHAND_HOME/AGENTS.md. Freehand has no project MCP file, so there is
	// no project scope to give a skill or a rule to.
	"freehand": {
		skills: func(e Env) string { return e.join(freehandHome(e), "skills") },
		rules:  func(e Env) string { return e.join(freehandHome(e), "AGENTS.md") },
	},
}

// SkillPath is the SKILL.md the client loads the openbase skill from, or ""
// when it has no skills folder in that scope.
func SkillPath(c *Client, e Env, project bool, dir string) string {
	g := guides[c.ID]
	switch {
	case project && g.projectSkills != "":
		return filepath.Join(dir, filepath.FromSlash(g.projectSkills), "openbase", "SKILL.md")
	case !project && g.skills != nil:
		return e.join(g.skills(e), "openbase", "SKILL.md")
	}
	return ""
}

// RulePath is the instructions file the client always loads, or "" and the
// reason when it has none in that scope.
func RulePath(c *Client, e Env, project bool, dir string) (string, string) {
	g := guides[c.ID]
	switch {
	case project && g.projectRules != "":
		return filepath.Join(dir, filepath.FromSlash(g.projectRules)), ""
	case !project && g.rules != nil:
		return g.rules(e), ""
	case !project && g.noUserRule != "":
		return "", g.noUserRule
	}
	return "", c.Name + " has no instructions file openbase connect knows"
}

// FileChange is a planned change to the skill or the rule file.
type FileChange struct {
	Path          string
	Before, After []byte
	Existed       bool
	Delete        bool   // remove the file (and an empty skill folder)
	Skip          string // why the file is left alone; Path may be ""
	skill         bool
}

// Changed reports whether applying would touch the file.
func (f FileChange) Changed() bool {
	return f.Skip == "" && (f.Delete || !bytes.Equal(f.Before, f.After))
}

// SkillContent is the SKILL.md openbase connect installs, with LF line ends
// whatever the checkout used.
func SkillContent() []byte {
	return bytes.ReplaceAll(skills.OpenBase, []byte("\r\n"), []byte("\n"))
}

func readOptional(p string) ([]byte, bool, error) {
	b, err := os.ReadFile(p) //nolint:gosec // the user's own agent configuration
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return b, true, nil
}

// PlanSkill computes installing (or, with r.Remove, removing) the openbase
// skill. A SKILL.md that is not this skill, and a skill folder or file that
// is a symbolic link (another installer's copy), are left alone.
func PlanSkill(r Request) (FileChange, error) {
	p := SkillPath(r.Client, r.Env, r.Project, r.Dir)
	if p == "" {
		return FileChange{Skip: r.Client.Name + " has no skills folder openbase connect knows"}, nil
	}
	f := FileChange{Path: p, skill: true}
	if r.Project {
		if err := insideProject(r.Dir, p); err != nil {
			return f, err
		}
	}
	for _, x := range []string{filepath.Dir(p), p} {
		if st, err := os.Lstat(x); err == nil && st.Mode()&fs.ModeSymlink != 0 {
			f.Skip = x + " is a link to another copy; left as it is"
			return f, nil
		}
	}
	var err error
	if f.Before, f.Existed, err = readOptional(p); err != nil {
		return f, err
	}
	if f.Existed && !bytes.Contains(f.Before, []byte(skillSource)) {
		f.Skip = "a different openbase skill is already at " + p + "; left it"
		return f, nil
	}
	switch {
	case r.Remove && f.Existed:
		f.Delete = true
	case r.Remove:
		f.After = f.Before
	default:
		f.After = SkillContent()
	}
	return f, nil
}

// PlanRule computes adding (or, with r.Remove, removing) the OpenBase
// section of the client's instructions file. Everything outside the section
// is kept byte for byte, and the section is written with the file's line
// ends.
func PlanRule(r Request) (FileChange, error) {
	p, why := RulePath(r.Client, r.Env, r.Project, r.Dir)
	if p == "" {
		return FileChange{Skip: why}, nil
	}
	f := FileChange{Path: p}
	if r.Project {
		if err := insideProject(r.Dir, p); err != nil {
			return f, err
		}
	}
	var err error
	if f.Before, f.Existed, err = readOptional(p); err != nil {
		return f, err
	}
	text := string(f.Before)
	nl := "\n"
	if strings.Contains(text, "\r\n") {
		nl = "\r\n"
	}
	block := strings.ReplaceAll(ruleText, "\n", nl)
	start, end, err := findRule(text)
	if err != nil {
		return f, fmt.Errorf("%s: %w; nothing was changed", p, err)
	}
	switch {
	case r.Remove && start < 0:
		f.After = f.Before
	case r.Remove:
		pre := strings.TrimRight(text[:start], "\r\n")
		post := strings.TrimLeft(text[end:], "\r\n")
		var after string
		switch {
		case pre == "":
			after = post
		case post == "":
			after = pre + nl
		default:
			after = pre + nl + nl + post
		}
		f.After = []byte(after)
		f.Delete = strings.TrimSpace(after) == "" && filepath.Base(p) == "openbase.md"
	case start >= 0:
		f.After = []byte(text[:start] + block + text[end:])
	case text == "":
		f.After = []byte(block + nl)
	default:
		if !strings.HasSuffix(text, "\n") {
			text += nl
		}
		f.After = []byte(text + nl + block + nl)
	}
	return f, nil
}

// findRule returns where the OpenBase section starts and where its end line
// ends, or -1, -1 when the file has none.
func findRule(text string) (int, int, error) {
	start := strings.Index(text, ruleBegin)
	if start < 0 {
		return -1, -1, nil
	}
	n := strings.Index(text[start:], ruleEnd)
	if n < 0 {
		return -1, -1, errors.New("it has an OpenBase section without its end line (" + ruleEnd + "); fix or delete the section by hand")
	}
	end := start + n + len(ruleEnd)
	if strings.Contains(text[end:], ruleBegin) {
		return -1, -1, errors.New("it has more than one OpenBase section; delete the extra ones by hand")
	}
	return start, end, nil
}

// ApplyFile writes a planned skill or rule change. A rule file that is a
// symbolic link is edited where it points, like the MCP configuration.
func ApplyFile(f FileChange) error {
	if !f.Changed() {
		return nil
	}
	path := f.Path
	if !f.skill {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
	}
	mode := fs.FileMode(0o644)
	if f.Existed {
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		mode = st.Mode().Perm()
		current, err := os.ReadFile(path) //nolint:gosec // the user's own agent configuration
		if err != nil {
			return err
		}
		if !bytes.Equal(current, f.Before) {
			return fmt.Errorf("%s changed while openbase connect was running; run it again", f.Path)
		}
	}
	if f.Delete {
		if err := os.Remove(path); err != nil {
			return err
		}
		if f.skill {
			_ = os.Remove(filepath.Dir(path)) // removes the folder only when it is empty
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // an agent's skills or rules folder, like ~/.claude/skills
		return err
	}
	return safefile.WriteAtomic(path, f.After, mode)
}
