### Browse commands from the shell

- `openbase b <command>` drives a browser on your own machine from the shell: `goto`, `snapshot` with `@e` refs (`-i`, `-c`, `-s`, `-D` diffs, `-a` annotated screenshots), `click`, `fill`, `type`, `press`, `select`, `hover`, `scroll`, `wait`, `text`, `html`, `js`, `eval`, `screenshot`, `responsive`, `pdf`, `console`, `network`, `perf`, `cookies`, tabs, `viewport`, `status` and `stop`. See [docs/cli-browse.md](../docs/cli-browse.md).
- It runs in the local-mode daemon and browser. The first command starts them; a warm command takes about 30-50 ms.
- Each caller gets its own session (browser context, tabs, cookies, refs, logs): `--session`, then `OPENBASE_SESSION`, then the Claude Code session, then the nearest non-shell parent process.
- Refs stay stable across snapshots of one page and fail with a clear message once the page navigates.
- Screenshots are written with form fields masked, network URLs hide credentials, and cookie values need `--values`.
- Fixed: a tab opened while target discovery was attaching it could be used before its network and console tracking was on, so the first page load in a new local-mode context went unrecorded.
