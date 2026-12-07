# Set up OpenBase (for agents)

Exact steps for an agent (or a person) to go from nothing to a working browser
session that the agent's own tool can use. Run the `sh` blocks in order; each
one says what it should print. A test runs this file as written on a clean
Ubuntu container on every change ([`scripts/agent-setup-test.sh`](../../scripts/agent-setup-test.sh)).

Machine-readable versions: `/llms.txt` and `/llms-full.txt` on any running
OpenBase server, also in the repository under [`docs/llms/`](../llms/).

## 1. Check the prerequisites

OpenBase runs on Docker. You need Docker with the Compose v2 plugin, and curl.

```sh
docker info --format '{{.ServerVersion}}'
docker compose version
curl --version | head -n 1
```

Each line prints a version. If `docker info` fails, see the troubleshooting
table below.

## 2. Install the CLI

```sh
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"
openbase version
```

The installer checks the archive's SHA-256 checksum. As root it installs to
`/usr/local/bin`, otherwise to `~/.local/bin` (the `export` line covers that
case; add it to your shell profile to keep it). The last line prints a version
such as `v0.4.0`.

## 3. Start OpenBase

```sh
openbase up
```

The first run pulls the images, so it can take a few minutes. It ends with the
API URL, the dashboard URL and `export` lines for the API key. The CLI saves
the key on this machine, so the next steps need no environment variables.
Port 8080 (API) and 2525 (test inbox) must be free; otherwise pass
`--port N --smtp-port M`.

## 4. Save a login (optional, needs a person)

<!-- agent-setup-test: skip -->
```sh
openbase login https://github.com/login
```

Opens a live view of a browser session; a person signs in and presses Done. The
cookies are saved as a context that later sessions can start with. Agents
skip this step unless a person is there.

## 5. Connect your agent tool

Pick the tool the agent runs in:

| CLIENT | Tool |
|---|---|
| `claude-code` | Claude Code |
| `claude-desktop` | Claude Desktop (stdio only) |
| `codex` | Codex CLI |
| `cursor` | Cursor |
| `gemini-cli` | Gemini CLI |
| `antigravity` | Antigravity |
| `windsurf` | Windsurf |
| `vscode` | VS Code (Copilot agent mode) |
| `cline` | Cline |
| `roo` | Roo Code |
| `zed` | Zed |
| `opencode` | OpenCode |
| `freehand` | Freehand |

```sh
CLIENT=claude-code
openbase connect "$CLIENT"
```

It prints `Connected <tool> (user scope): wrote <path>`. The command adds one
`openbase` entry to the tool's own config file: it keeps every other server
and setting, backs the old file up next to it, and writes no API key (the
entry runs `openbase mcp`, which reads the key `openbase up` saved). Running
it again prints `already connected`.

The same command gives the agent what it needs to pick OpenBase for browser
work. It installs the `openbase` skill into the tool's skills folder (for
example `~/.claude/skills/openbase/SKILL.md`, or `~/.agents/skills/openbase/SKILL.md`,
which Codex, Cursor, Gemini CLI, Windsurf, Zed and OpenCode read), and adds a
short section between `<!-- openbase:begin` and `<!-- openbase:end -->` to
the instructions file the tool always loads (`~/.claude/CLAUDE.md`,
`~/.codex/AGENTS.md`, `~/.gemini/GEMINI.md` and so on). Text outside that
section is never changed. Each prints a `Skill:` and a `Rule:` line naming the
file; a tool without such a file (Cursor and Copilot keep user rules in their
settings) gets a `skipped:` line with the reason, and `--project` writes the
project's copies instead (such as `.agents/skills/` and `AGENTS.md`). A skill of
the same name that OpenBase did not write is left alone.

Variants:

- `openbase connect "$CLIENT" --no-skill` or `--no-rule` leaves out the skill or the
  instructions section.
- `openbase connect "$CLIENT" --dry-run` shows the change as a diff and writes nothing.
  It never prints an API key (keys show as `<OPENBASE_API_KEY>`), so its
  output is safe to read back; do not print key files or `env` yourself.
- `openbase connect "$CLIENT" --project` writes the project's file (such as
  `.mcp.json` or `.cursor/mcp.json`) in the current directory instead.
- `openbase connect "$CLIENT" --remove` takes the entry, the skill and the
  instructions section out again. If a backup
  of the file still holds an API key, it names the backup;
  `--remove --delete-backups` deletes those backups.
- `openbase connect "$CLIENT" --local` writes an entry for [local mode](../local-mode.md)
  instead (`openbase mcp` with `OPENBASE_MODE=local`): it drives a Chrome on this
  machine and needs no server and no key, so it works before `openbase up`.
- `openbase connect --print generic` prints a standard `mcpServers` entry for
  any other MCP client.
- `openbase connect --list` shows every client and the file it uses.

### Claude Code: the plugin instead

For Claude Code, the OpenBase plugin adds the same `openbase mcp` server and
a skill that teaches the agent how to use it (saved logins, verifying a change,
safe-action holds, handing off to a person, closing sessions). Use it instead
of `openbase connect claude-code`, not as well, or the tools are listed twice.

<!-- agent-setup-test: skip -->
```sh
claude plugin marketplace add afterfault/openbase
claude plugin install openbase@openbase
claude plugin list
```

The last line lists `openbase@openbase` as enabled. A git URL or the path of
a local clone works in place of `afterfault/openbase`. Start a new Claude
Code session afterwards; `/mcp` shows the `openbase` server. Details:
[integrations/claude-code](../../integrations/claude-code/README.md).

## 6. Verify

```sh
openbase connect --check "$CLIENT"
curl -fsS http://127.0.0.1:8080/llms.txt | head -n 1
```

`--check` reads the tool's config file, starts the server exactly as the tool
would, lists its tools, and opens and releases one browser session. It
ends with `ok: <N> tools; opened and released a browser session (<id>)`.
`openbase connect --check` with no CLIENT does this for every tool and prints
one line each (`ok`, `FAILED` and why, `not connected`). The
`curl` line prints `# OpenBase` (use your `--port` if you changed it).

Then start a new session of your tool (or reload its MCP servers); it now has
the OpenBase tools, such as `session_create`, `navigate`, `screenshot` and
`session_release`.

## 7. Next: a guide for your setup

[Guides](../guides/README.md) take it from here for a particular setup:
[T3 Code](../guides/t3-code.md), [coding agents](../guides/coding-agents.md),
[a personal agent](../guides/personal-agent.md),
[an agent product or ADE](../guides/agent-product.md),
[AgentRun](../guides/agentrun.md) and [a team server](../guides/self-hosting.md).

## Troubleshooting

| Error (exact text) | Cause | Fix |
|---|---|---|
| `docker is installed but not running` | Docker is stopped | Start Docker Desktop or OrbStack, run `colima start`, or `sudo systemctl start docker` |
| `docker is installed but this user may not use it (permission denied on the Docker socket)` | the user is not in the `docker` group | `sudo usermod -aG docker "$USER"`, then log in again |
| `openbase up needs Docker Compose v2 (the docker compose plugin)` | the Compose plugin is missing | install `docker-compose-plugin` (or Docker Desktop) |
| `port 8080 on 127.0.0.1 is in use; pass --port and --smtp-port to pick free ones` | another program uses the port | `openbase up --port 19080 --smtp-port 19025` |
| `openbase: command not found` | `~/.local/bin` is not on PATH | `export PATH="$HOME/.local/bin:$PATH"` |
| `OPENBASE_API_KEY is required (or run openbase up, which saves a key for this machine)` | no saved key and none in the environment | run `openbase up`, or export `OPENBASE_URL` and `OPENBASE_API_KEY` for a remote server |
| `cannot reach OpenBase at http://127.0.0.1:8080 (start it with openbase up)` | the server is not running | `openbase up` |
| `OpenBase at ... refused the API key (401)` | the key is wrong or was deleted | `openbase up` again, or export the right `OPENBASE_API_KEY` |
| `unknown client "..."` | a client name that is not in the table | use a name from step 5, or `openbase connect --print generic` |
| `... has no project configuration; connect it without --project` | Windsurf and Cline read only a user file | drop `--project` |
| `the API key comes from OPENBASE_API_KEY, so it would have to be written into the project file` | `--project` with a key only in the environment | run `openbase up` so a key is saved, or connect without `--project` |
| `<path>: not valid JSON at line N, column M: ...; nothing was changed` | the tool's config file is broken | fix that line (the file is left as it was), then run connect again |
| `<path> has no "openbase" server under "mcpServers"; run openbase connect <client> first` | `--check` before `connect` | run step 5 |
| `check failed: could not start the MCP server` | the `openbase` binary in the config moved | run `openbase connect "$CLIENT"` again to rewrite its path |
| Gemini CLI: `MCP servers are configured but disabled because this folder is untrusted.` | Gemini CLI starts no MCP servers in an untrusted folder | trust the folder in Gemini CLI (`/permissions`), then restart it |
