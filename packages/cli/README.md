# @afterfault/openbase

Run or install the [OpenBase](https://github.com/afterfault/openbase) CLI with `npx` or `npm` (no global shell script needed):

```sh
# Try immediately with zero Docker (connects your agent to a browser on this machine)
npx @afterfault/openbase connect claude-code --local

# Or install globally so `openbase` is on your PATH
npm install -g @afterfault/openbase
openbase connect claude-code --local
```

## How it works

`@afterfault/openbase` has zero runtime dependencies. On first run it downloads the official `openbase` release archive for your OS and CPU (`darwin`, `linux`, `windows`; `amd64`, `arm64`, including native `arm64` under macOS Rosetta 2) over HTTPS, verifies its SHA-256 against the release's `SHA256SUMS` (refusing to run on any mismatch), and caches the verified binary in a persistent user cache directory:

- macOS: `~/Library/Caches/openbase/cli/<version>/<os>_<arch>/openbase`
- Linux: `$XDG_CACHE_HOME/openbase/cli/<version>/<os>_<arch>/openbase` (`~/.cache/...`)
- Windows: `%LOCALAPPDATA%\openbase\cli\<version>\windows_<arch>\openbase.exe`

Because the cached path is persistent (not an ephemeral temp folder), `npx @afterfault/openbase connect <client> --local` writes a stable binary path that keeps working across restarts. Subsequent runs invoke the cached binary directly with no network requests.

## Environment variables

| Variable | Effect |
|---|---|
| `OPENBASE_VERSION` | Release tag to download, e.g. `v0.2.0` or `latest` (default: this package's version) |
| `OPENBASE_DOWNLOAD_BASE` | Mirror or local test URL (`https://`, or `http://` only on `127.0.0.1` / `localhost`) |
| `OPENBASE_CLI_CACHE_DIR` | Override the binary cache directory |
| `OPENBASE_BINARY` | Path to an existing `openbase` binary to run instead of downloading |

## License

`AGPL-3.0-only`, matching the `openbase` binary it runs. See [LICENSE](../../LICENSE).
