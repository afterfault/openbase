### Connecting agent tools

- `openbase connect <client> --local` connects a tool to a Chrome on this machine (local mode): it writes `openbase mcp` with `OPENBASE_MODE=local` and needs no server and no API key, so it works on a machine without Docker. It never writes a key, even when one is configured.
- `openbase connect <client>` with no server configured now names `--local` in its error.
- The Windows installer's last line names `openbase connect claude-code --local` as a first step that needs no Docker.
