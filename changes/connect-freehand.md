### Client setup

- `openbase connect freehand` connects [Freehand](https://github.com/microsoft/FreeHand): it writes the `openbase` entry under `mcp_servers` in `~/.freehand/config.json` (`$FREEHAND_HOME` when set), installs the `openbase` skill in `~/.freehand/skills` and adds the browser-work section to `~/.freehand/AGENTS.md`. The stdio entry sets `"persistent": true`, so Freehand keeps one bridge running and the agent's current session and tunnels last between calls. Freehand has no project file, so `--project` is refused for it.
