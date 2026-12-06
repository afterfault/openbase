// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package connect writes OpenBase's MCP server into the configuration of
// agent tools (Claude Code, Codex, Cursor and others) and checks the result.
//
// Every writer edits the tool's file in place: only the OpenBase entry
// changes, other servers, comments and formatting are kept, and a file that
// cannot be parsed is refused rather than rewritten.
package connect

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Env is what config paths depend on, so tests can ask for any OS.
type Env struct {
	GOOS   string
	Home   string
	Getenv func(string) string
	Exists func(string) bool
}

// HostEnv describes this machine.
func HostEnv(goos string) (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, errors.New("cannot find the home directory")
	}
	return Env{GOOS: goos, Home: home, Getenv: os.Getenv, Exists: func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}}, nil
}

func (e Env) join(parts ...string) string {
	if e.GOOS == "windows" {
		return strings.ReplaceAll(filepath.Join(parts...), "/", "\\")
	}
	return filepath.ToSlash(filepath.Join(parts...))
}

func (e Env) get(name string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(name)
}

func (e Env) appData() (string, error) {
	if a := e.get("APPDATA"); a != "" {
		return a, nil
	}
	if e.Home == "" {
		return "", errors.New("APPDATA is not set")
	}
	return e.join(e.Home, "AppData", "Roaming"), nil
}

// xdgConfig is $XDG_CONFIG_HOME or ~/.config.
func (e Env) xdgConfig() string {
	if x := e.get("XDG_CONFIG_HOME"); x != "" {
		return x
	}
	return e.join(e.Home, ".config")
}

// vscodeUser is VS Code's user data folder (Code/User).
func (e Env) vscodeUser() (string, error) {
	switch e.GOOS {
	case "windows":
		a, err := e.appData()
		if err != nil {
			return "", err
		}
		return e.join(a, "Code", "User"), nil
	case "darwin":
		return e.join(e.Home, "Library", "Application Support", "Code", "User"), nil
	}
	return e.join(e.xdgConfig(), "Code", "User"), nil
}

// Server is what an entry starts: a command (stdio) or a URL (Streamable HTTP).
type Server struct {
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Headers map[string]string
}

// HTTP reports whether the server is reached over Streamable HTTP.
func (s Server) HTTP() bool { return s.URL != "" }

// Client is one agent tool and how it stores MCP servers.
type Client struct {
	ID    string // the name on the command line
	Name  string // as the tool calls itself
	Doc   string // the tool's documentation the format was taken from
	TOML  bool   // config.toml (Codex) instead of JSON
	After string // what to do after the file changed
	// stdioOnly is set for a tool whose file holds only servers it starts
	// itself (Claude Desktop); --transport http is refused for it.
	stdioOnly bool
	// user returns the user-scope file; project is the file relative to a
	// project's root, or "" when the tool has none.
	user    func(Env) (string, error)
	project string
	// key is the object (or TOML table) that holds servers, per scope.
	key   func(project bool) string
	entry func(s Server, project bool) any
	// read turns a stored entry back into a Server, for --check.
	read func(m map[string]any) (Server, error)
}

// Path returns the file this client reads for the scope.
func (c *Client) Path(e Env, project bool, dir string) (string, error) {
	if project {
		if c.project == "" {
			return "", fmt.Errorf("%s has no project configuration; connect it without --project", c.Name)
		}
		return filepath.Join(dir, filepath.FromSlash(c.project)), nil
	}
	if c.user == nil {
		return "", fmt.Errorf("%s has no configuration file; use openbase connect --print", c.Name)
	}
	return c.user(e)
}

// StdioOnly reports whether the tool's file takes only stdio servers.
func (c *Client) StdioOnly() bool { return c.stdioOnly }

// HasProject reports whether the tool reads a per-project file.
func (c *Client) HasProject() bool { return c.project != "" }

// ProjectFile is the project-scope path relative to the project root.
func (c *Client) ProjectFile() string { return c.project }

// Key is the object or table that holds servers in the scope's file.
func (c *Client) Key(project bool) string { return c.key(project) }

// Entry is the value written for the server.
func (c *Client) Entry(s Server, project bool) any {
	if c.TOML {
		return tomlEntry(s)
	}
	return c.entry(s, project)
}

func mcpServers(bool) string { return "mcpServers" }

func envObj(env map[string]string) obj {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	o := obj{}
	for _, k := range keys {
		o = append(o, kv{k, env[k]})
	}
	return o
}

func args(a []string) []string {
	if a == nil {
		return []string{}
	}
	return a
}

// stdio builds {[type], command, args, [env], extra...}.
func stdio(s Server, typ string, extra ...kv) obj {
	o := obj{}
	if typ != "" {
		o = append(o, kv{"type", typ})
	}
	o = append(o, kv{"command", s.Command}, kv{"args", args(s.Args)})
	if len(s.Env) > 0 {
		o = append(o, kv{"env", envObj(s.Env)})
	}
	return append(o, extra...)
}

// remote builds {[type], <urlField>, [headers], extra...}.
func remote(s Server, typ, urlField string, extra ...kv) obj {
	o := obj{}
	if typ != "" {
		o = append(o, kv{"type", typ})
	}
	o = append(o, kv{urlField, s.URL})
	if len(s.Headers) > 0 {
		o = append(o, kv{"headers", envObj(s.Headers)})
	}
	return append(o, extra...)
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func strMap(m map[string]any, k string) (map[string]string, error) {
	v, ok := m[k]
	if !ok || v == nil {
		return nil, nil
	}
	in, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%q is not an object", k)
	}
	out := map[string]string{}
	for name, x := range in {
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s is not a string", k, name)
		}
		out[name] = s
	}
	return out, nil
}

// readEntry reads the common shapes: command/args/env, or one of the URL
// fields with headers.
func readEntry(urlFields []string, headers string) func(map[string]any) (Server, error) {
	return func(m map[string]any) (Server, error) {
		var s Server
		var err error
		for _, f := range urlFields {
			if u := str(m, f); u != "" {
				s.URL = u
				s.Headers, err = strMap(m, headers)
				return s, err
			}
		}
		if s.Command = str(m, "command"); s.Command == "" {
			return s, errors.New("the entry has neither a command nor a URL")
		}
		if raw, ok := m["args"].([]any); ok {
			for _, a := range raw {
				x, ok := a.(string)
				if !ok {
					return s, errors.New("args holds a value that is not a string")
				}
				s.Args = append(s.Args, x)
			}
		}
		s.Env, err = strMap(m, "env")
		return s, err
	}
}

// Clients lists every tool openbase connect knows, by ID.
func Clients() []*Client { return clients }

// Find returns the client with the ID (or one of its aliases).
func Find(id string) (*Client, bool) {
	id = strings.ToLower(id)
	if a, ok := aliases[id]; ok {
		id = a
	}
	for _, c := range clients {
		if c.ID == id {
			return c, true
		}
	}
	return nil, false
}

var aliases = map[string]string{
	"claude": "claude-code", "copilot": "vscode", "vs-code": "vscode", "code": "vscode",
	"gemini": "gemini-cli", "roo-code": "roo", "roocode": "roo",
	"claude-app": "claude-desktop", "devin": "windsurf", "open-code": "opencode",
}

// The paths and formats below were taken from each tool's documentation on
// 2026-11-26 and checked again on 2026-12-04 (the Doc URL); check there
// first when a tool changes them.
var clients = []*Client{
	{
		// https://code.claude.com/docs/en/mcp: user scope is ~/.claude.json
		// (top-level mcpServers; under CLAUDE_CONFIG_DIR when set), project
		// scope is .mcp.json. "type": "stdio" or "http".
		ID: "claude-code", Name: "Claude Code", Doc: "https://code.claude.com/docs/en/mcp",
		After: "Start a new Claude Code session (or run /mcp) to load it.",
		user: func(e Env) (string, error) {
			if d := e.get("CLAUDE_CONFIG_DIR"); d != "" {
				return e.join(d, ".claude.json"), nil
			}
			return e.join(e.Home, ".claude.json"), nil
		},
		project: ".mcp.json", key: mcpServers,
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "http", "url")
			}
			return stdio(s, "stdio")
		},
		read: readEntry([]string{"url"}, "headers"),
	},
	{
		// https://modelcontextprotocol.io/docs/develop/connect-local-servers:
		// claude_desktop_config.json in ~/Library/Application Support/Claude
		// (macOS), %APPDATA%\Claude (Windows) or ~/.config/Claude (Linux);
		// mcpServers with command/args/env. The file holds local (stdio)
		// servers only; remote servers are added in the app as connectors.
		ID: "claude-desktop", Name: "Claude Desktop", Doc: "https://modelcontextprotocol.io/docs/develop/connect-local-servers",
		After: "Quit Claude Desktop completely and open it again to load it.", stdioOnly: true,
		user: func(e Env) (string, error) {
			switch e.GOOS {
			case "windows":
				a, err := e.appData()
				if err != nil {
					return "", err
				}
				return e.join(a, "Claude", "claude_desktop_config.json"), nil
			case "darwin":
				return e.join(e.Home, "Library", "Application Support", "Claude", "claude_desktop_config.json"), nil
			}
			return e.join(e.Home, ".config", "Claude", "claude_desktop_config.json"), nil
		},
		key:   mcpServers,
		entry: func(s Server, _ bool) any { return stdio(s, "") },
		read:  readEntry(nil, "headers"),
	},
	{
		// https://learn.chatgpt.com/docs/extend/mcp?surface=cli (formerly
		// developers.openai.com/codex/mcp): ~/.codex/config.toml
		// ($CODEX_HOME/config.toml when set), [mcp_servers.NAME] with command,
		// args and an env table, or url with http_headers. Project scope is
		// .codex/config.toml, read for trusted projects only.
		ID: "codex", Name: "Codex", Doc: "https://learn.chatgpt.com/docs/extend/mcp?surface=cli", TOML: true,
		After: "Start a new Codex session to load it (codex mcp list shows it).",
		user: func(e Env) (string, error) {
			if d := e.get("CODEX_HOME"); d != "" {
				return e.join(d, "config.toml"), nil
			}
			return e.join(e.Home, ".codex", "config.toml"), nil
		},
		project: ".codex/config.toml", key: func(bool) string { return "mcp_servers" },
		read: func(m map[string]any) (Server, error) {
			s, err := readEntry([]string{"url"}, "http_headers")(m)
			if err == nil && s.HTTP() {
				// Only OpenBase's own key: the file names the variable, and
				// --check must not send any other secret to the file's URL.
				if v := str(m, "bearer_token_env_var"); v == "OPENBASE_API_KEY" {
					if s.Headers == nil {
						s.Headers = map[string]string{}
					}
					s.Headers["Authorization"] = "Bearer " + os.Getenv(v)
				}
			}
			return s, err
		},
	},
	{
		// https://antigravity.google/docs/mcp: ~/.gemini/config/mcp_config.json
		// for every project, <workspace>/.agents/mcp_config.json for one;
		// mcpServers with command/args/env, or serverUrl with headers.
		ID: "antigravity", Name: "Antigravity", Doc: "https://antigravity.google/docs/mcp",
		After: "In Antigravity open MCP Servers, Manage MCP Servers, and refresh.",
		user: func(e Env) (string, error) {
			return e.join(e.Home, ".gemini", "config", "mcp_config.json"), nil
		},
		project: ".agents/mcp_config.json", key: mcpServers,
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "", "serverUrl")
			}
			return stdio(s, "")
		},
		read: readEntry([]string{"serverUrl", "url"}, "headers"),
	},
	{
		// https://cursor.com/docs/context/mcp: ~/.cursor/mcp.json and
		// .cursor/mcp.json; mcpServers with type stdio, command, args, env, or
		// url with headers.
		ID: "cursor", Name: "Cursor", Doc: "https://cursor.com/docs/context/mcp",
		After: "Cursor picks it up in Settings, MCP (toggle the server if it shows as off).",
		user: func(e Env) (string, error) {
			return e.join(e.Home, ".cursor", "mcp.json"), nil
		},
		project: ".cursor/mcp.json", key: mcpServers,
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "", "url")
			}
			return stdio(s, "stdio")
		},
		read: readEntry([]string{"url"}, "headers"),
	},
	{
		// https://docs.devin.ai/windsurf/plugins/cascade/mcp (formerly
		// docs.windsurf.com): Cascade's "Open MCP config file" opens
		// $XDG_CONFIG_HOME/devin/mcp_config.json (~/.config/devin on macOS
		// and Linux, %AppData%\devin on Windows), the same file Devin reads.
		// Earlier builds read ~/.codeium/windsurf/mcp_config.json, which is
		// kept when it exists and the new file does not. mcpServers with
		// command/args/env, or serverUrl with headers. No project file.
		ID: "windsurf", Name: "Windsurf", Doc: "https://docs.devin.ai/windsurf/plugins/cascade/mcp",
		After: "Press Refresh in Windsurf's MCP panel; it does not re-read the file by itself.",
		user: func(e Env) (string, error) {
			var cur string
			if e.GOOS == "windows" {
				a, err := e.appData()
				if err != nil {
					return "", err
				}
				cur = e.join(a, "devin", "mcp_config.json")
			} else {
				cur = e.join(e.xdgConfig(), "devin", "mcp_config.json")
			}
			legacy := e.join(e.Home, ".codeium", "windsurf", "mcp_config.json")
			if e.Exists != nil && !e.Exists(cur) && e.Exists(legacy) {
				return legacy, nil
			}
			return cur, nil
		},
		key: mcpServers,
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "", "serverUrl")
			}
			return stdio(s, "")
		},
		read: readEntry([]string{"serverUrl", "url"}, "headers"),
	},
	{
		// https://code.visualstudio.com/docs/agents/reference/mcp-configuration:
		// the Copilot harness reads $COPILOT_HOME/mcp-config.json
		// (~/.copilot/mcp-config.json) with mcpServers, type stdio or http and
		// a tools list. For a workspace the page names .mcp.json at the root
		// (mcpServers) and calls .vscode/mcp.json (servers) deprecated. The
		// project entry has no tools list, so it is the same entry Claude
		// Code's .mcp.json holds and the two tools can share the file.
		ID: "vscode", Name: "VS Code (Copilot agent mode)", Doc: "https://code.visualstudio.com/docs/agents/reference/mcp-configuration",
		After: "In VS Code run MCP: List Servers and start openbase if it is stopped.",
		user: func(e Env) (string, error) {
			if d := e.get("COPILOT_HOME"); d != "" {
				return e.join(d, "mcp-config.json"), nil
			}
			return e.join(e.Home, ".copilot", "mcp-config.json"), nil
		},
		project: ".mcp.json", key: mcpServers,
		entry: func(s Server, project bool) any {
			var extra []kv
			if !project {
				extra = []kv{{"tools", []string{"*"}}}
			}
			if s.HTTP() {
				return remote(s, "http", "url", extra...)
			}
			return stdio(s, "stdio", extra...)
		},
		read: readEntry([]string{"url"}, "headers"),
	},
	{
		// https://github.com/google-gemini/gemini-cli/blob/main/docs/tools/mcp-server.md:
		// ~/.gemini/settings.json and .gemini/settings.json; mcpServers with
		// command/args/env, or httpUrl (Streamable HTTP) with headers.
		ID: "gemini-cli", Name: "Gemini CLI", Doc: "https://github.com/google-gemini/gemini-cli/blob/main/docs/tools/mcp-server.md",
		After: "Start a new Gemini CLI session (gemini mcp list shows it).",
		user: func(e Env) (string, error) {
			return e.join(e.Home, ".gemini", "settings.json"), nil
		},
		project: ".gemini/settings.json", key: mcpServers,
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "", "httpUrl")
			}
			return stdio(s, "")
		},
		read: readEntry([]string{"httpUrl", "url"}, "headers"),
	},
	{
		// https://docs.cline.bot/mcp/configuring-mcp-servers: the Cline CLI
		// reads ~/.cline/data/settings/cline_mcp_settings.json
		// (CLINE_MCP_SETTINGS_PATH overrides it); the VS Code extension keeps
		// the same file in its global storage. mcpServers; remote servers need
		// "type": "streamableHttp".
		ID: "cline", Name: "Cline", Doc: "https://docs.cline.bot/mcp/configuring-mcp-servers",
		After: "Cline reloads the file by itself; check the MCP Servers panel.",
		user: func(e Env) (string, error) {
			if p := e.get("CLINE_MCP_SETTINGS_PATH"); p != "" {
				return p, nil
			}
			if u, err := e.vscodeUser(); err == nil {
				dir := e.join(u, "globalStorage", "saoudrizwan.claude-dev")
				if e.Exists != nil && e.Exists(dir) {
					return e.join(dir, "settings", "cline_mcp_settings.json"), nil
				}
			}
			return e.join(e.Home, ".cline", "data", "settings", "cline_mcp_settings.json"), nil
		},
		key: mcpServers,
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "streamableHttp", "url", kv{"disabled", false})
			}
			return stdio(s, "", kv{"disabled", false})
		},
		read: readEntry([]string{"url"}, "headers"),
	},
	{
		// https://docs.roocode.com/features/mcp/using-mcp-in-roo: global
		// mcp_settings.json in the extension's VS Code storage, project
		// .roo/mcp.json; mcpServers; remote servers need
		// "type": "streamable-http".
		ID: "roo", Name: "Roo Code", Doc: "https://docs.roocode.com/features/mcp/using-mcp-in-roo",
		After: "Roo Code reloads the file by itself; check its MCP settings view.",
		user: func(e Env) (string, error) {
			u, err := e.vscodeUser()
			if err != nil {
				return "", err
			}
			return e.join(u, "globalStorage", "rooveterinaryinc.roo-cline", "settings", "mcp_settings.json"), nil
		},
		project: ".roo/mcp.json", key: mcpServers,
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "streamable-http", "url")
			}
			return stdio(s, "")
		},
		read: readEntry([]string{"url"}, "headers"),
	},
	{
		// https://zed.dev/docs/ai/mcp: context_servers in settings.json
		// (~/.config/zed/settings.json on macOS and Linux, %APPDATA%\Zed on
		// Windows; .zed/settings.json per project), command/args/env or url
		// with headers. The file is JSONC; comments are kept.
		ID: "zed", Name: "Zed", Doc: "https://zed.dev/docs/ai/mcp",
		After: "Zed reloads settings by itself; the server shows in the Agent panel's settings.",
		user: func(e Env) (string, error) {
			if e.GOOS == "windows" {
				a, err := e.appData()
				if err != nil {
					return "", err
				}
				return e.join(a, "Zed", "settings.json"), nil
			}
			return e.join(e.xdgConfig(), "zed", "settings.json"), nil
		},
		project: ".zed/settings.json", key: func(bool) string { return "context_servers" },
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "", "url")
			}
			return stdio(s, "")
		},
		read: readEntry([]string{"url"}, "headers"),
	},
	{
		// https://opencode.ai/docs/mcp-servers/: ~/.config/opencode/opencode.json
		// ($XDG_CONFIG_HOME/opencode/opencode.json, or opencode.jsonc when only
		// that one exists; $OPENCODE_CONFIG or $OPENCODE_CONFIG_DIR override)
		// and opencode.json per project; top-level "mcp" with "type": "local",
		// "command": [bin, args...], "environment", "enabled": true, or
		// "type": "remote", "url", "headers", "enabled": true.
		ID: "opencode", Name: "OpenCode", Doc: "https://opencode.ai/docs/mcp-servers/",
		After: "Start a new OpenCode session (or run opencode mcp list) to load it.",
		user: func(e Env) (string, error) {
			if p := e.get("OPENCODE_CONFIG"); p != "" {
				return p, nil
			}
			dir := e.join(e.xdgConfig(), "opencode")
			if d := e.get("OPENCODE_CONFIG_DIR"); d != "" {
				dir = d
			}
			cur := e.join(dir, "opencode.json")
			jsonc := e.join(dir, "opencode.jsonc")
			if e.Exists != nil && !e.Exists(cur) && e.Exists(jsonc) {
				return jsonc, nil
			}
			return cur, nil
		},
		project: "opencode.json", key: func(bool) string { return "mcp" },
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "remote", "url", kv{"enabled", true})
			}
			cmd := make([]string, 0, 1+len(s.Args))
			cmd = append(cmd, s.Command)
			cmd = append(cmd, s.Args...)
			o := obj{{"type", "local"}, {"command", cmd}}
			if len(s.Env) > 0 {
				o = append(o, kv{"environment", envObj(s.Env)})
			}
			return append(o, kv{"enabled", true})
		},
		read: func(m map[string]any) (Server, error) {
			if u := str(m, "url"); u != "" {
				var s Server
				var err error
				s.URL = u
				s.Headers, err = strMap(m, "headers")
				return s, err
			}
			if raw, ok := m["command"].([]any); ok {
				if len(raw) == 0 {
					return Server{}, errors.New("command is empty")
				}
				parts := make([]string, 0, len(raw))
				for _, a := range raw {
					x, ok := a.(string)
					if !ok {
						return Server{}, errors.New("command holds a value that is not a string")
					}
					parts = append(parts, x)
				}
				var s Server
				s.Command = parts[0]
				if len(parts) > 1 {
					s.Args = parts[1:]
				}
				var err error
				s.Env, err = strMap(m, "environment")
				return s, err
			}
			return readEntry([]string{"url"}, "headers")(m)
		},
	},
	{
		// https://github.com/microsoft/FreeHand/blob/main/docs/usage.md#mcp-servers:
		// $FREEHAND_HOME/config.json (~/.freehand/config.json); "mcp_servers"
		// with command/args/env, or url with headers. No project file: a
		// repository cannot add servers. Freehand starts a stdio server for
		// every call unless "persistent": true keeps one running, and the
		// bridge holds the current session and tunnels per connection, so
		// the stdio entry asks for it.
		ID: "freehand", Name: "Freehand", Doc: "https://github.com/microsoft/FreeHand/blob/main/docs/usage.md#mcp-servers",
		After: "Start a new Freehand session (freehand mcp lists it).",
		user: func(e Env) (string, error) {
			return e.join(freehandHome(e), "config.json"), nil
		},
		key: func(bool) string { return "mcp_servers" },
		entry: func(s Server, _ bool) any {
			if s.HTTP() {
				return remote(s, "", "url")
			}
			return stdio(s, "", kv{"persistent", true})
		},
		read: readEntry([]string{"url"}, "headers"),
	},
}

// freehandHome is $FREEHAND_HOME or ~/.freehand.
func freehandHome(e Env) string {
	if d := e.get("FREEHAND_HOME"); d != "" {
		return d
	}
	return e.join(e.Home, ".freehand")
}

// Generic is the plain mcpServers shape most other MCP clients accept.
var Generic = &Client{
	ID: "generic", Name: "any MCP client", Doc: "https://modelcontextprotocol.io",
	key: mcpServers,
	entry: func(s Server, _ bool) any {
		if s.HTTP() {
			return remote(s, "http", "url")
		}
		return stdio(s, "")
	},
	read: readEntry([]string{"url"}, "headers"),
}
