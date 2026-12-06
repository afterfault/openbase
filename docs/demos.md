# Demos

Every clip and screenshot here comes from a scripted run against a local
OpenBase stack, driven through the public API, the Browserbase SDK, MCP and the
`openbase` CLI, with no model in the loop. Rebuild them all with `make demos`
([`scripts/demos`](../scripts/demos/README.md)).

## Boot log: `openbase demo`

`openbase demo` checks that an OpenBase server works end to end and shows how
long each part takes. It talks to the server configured for the CLI
(`OPENBASE_URL` and `OPENBASE_API_KEY`, or the key `openbase up` saved), so
start one first with `openbase up`.

| Step | What it measures |
|---|---|
| Reached OpenBase | `GET /readyz`: the server answers, and its database and session runtime are up |
| Started browser session | `POST /v1/sessions` until the session is `RUNNING` |
| Connected over CDP | Opening the session's `connectUrl` and the first command (`Browser.getVersion`) |
| Opened the demo page | A new tab navigates to `http://openbase-demo.test/` and finishes loading. The CLI answers the request over CDP (`Fetch`), so no network is used |
| Typed into 2 fields and clicked Send | Mouse clicks and typed text, as an agent sends them, then the form's POST and the next page load |
| Read the result | Reads the confirmation text from the page and checks it matches what was typed |
| Closed the session | Releases the session and checks it ended as `COMPLETED` |

The closing line gives two totals: *browser ready*, from start until the CDP
connection answered (when an agent could send its first command), and *all steps
done*.

In a terminal each line shows `[  ..  ]` while its step runs and is rewritten
in place when it finishes; piped or redirected, the command prints one line per
finished step. `NO_COLOR` turns the colours off.

`--json` prints one JSON object instead: `server`, `cliVersion`, `browser`,
`sessionId`, `startedAt`, `host` (`os`, `arch`, `cpus`), `ok`, `steps`
(each with `id`, `title`, `ok`, `durationMs`, and `error` when it failed),
`browserReadyMs` and `totalMs`. Step ids are `server`, `session`, `cdp`,
`navigate`, `act`, `read` and `close`.

When a step fails, its line reads `[ FAIL ]` with the error, the remaining steps
are skipped, a session already created is released, and the command exits 1.
URL query values in errors (connect URLs carry signing tokens) are shown as
`REDACTED`:

```text
[ FAIL ] Reaching OpenBase at http://127.0.0.1:1: could not reach http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused (start a server with openbase up) (after 0.3 ms)
Failed after 0.4 ms.
```

A recorded run, and the hardware it ran on, is in [`demo/`](demo/README.md).

## Clips

| | |
|---|---|
| [![](media/demos/hero.png)](media/demos/hero.mp4) | **An agent app on OpenBase.** Four scripted agents each drive their own session on a real site, and a small app ([`scripts/demos/fleet`](../scripts/demos/fleet)) embeds all four live with `@afterfault/openbase-embed`. One reaches a sign-in; a person takes control, signs in and gives the browser back; the agent finishes and the app shows the run's steps and page snapshots. [MP4](media/demos/hero.mp4), [GIF](media/demos/hero.gif) |
| [![](media/demos/mcp-coding-agent.png)](media/demos/mcp-coding-agent.mp4) | **A coding agent over MCP.** A dev server on localhost goes through `openbase tunnel`; the agent runs `check_page`, saves a visual baseline, edits the CSS, runs `visual_compare`, proves sign-up with `record_flow` and ends its run, and a grader posts a verdict. [MP4](media/demos/mcp-coding-agent.mp4) |
| [![](media/demos/human-handoff.png)](media/demos/human-handoff.mp4) | **Human handoff.** The agent calls `handoff` at a sign-in, waits with `wait_for_human`, and continues in the signed-in session after the person presses Done. [MP4](media/demos/human-handoff.mp4) |
| [![](media/demos/terminal-wikipedia.png)](media/demos/terminal-wikipedia.mp4) | **`openbase term` in kitty.** Scroll Wikipedia, edit the URL, go back. [MP4](media/demos/terminal-wikipedia.mp4) |
| [![](media/demos/fetch-search.png)](media/demos/fetch-search.mp4) | **Fetch and Search.** `/v1/fetch` with both engines and `/v1/search`, with curl. [MP4](media/demos/fetch-search.mp4) |
| [MP4](media/demos/record-flow.mp4) | **`record_flow` output**, exactly as the agent received it. |

## Screenshots

2560×1600 (1280×800 at 2x).

| | |
|---|---|
| ![](media/demos/dashboard-sessions.png) | Sessions list |
| ![](media/demos/session-live-view.png) | A session with its live view and the agent's run |
| ![](media/demos/runs-verdict.png) | Run steps, outcome and grader verdict |
| ![](media/demos/replay.png) | After the session: watch the recording of what the agent saw |
| ![](media/demos/functions.png) | Functions and recent invocations |
| ![](media/demos/check-page.png) | `check_page` tool output at mobile, tablet and desktop (a real result, laid out for this page; the dashboard has no such view) |
| ![](media/demos/visual-diff.png) | `visual_compare` tool output: the diff images (a real result, laid out for this page; the dashboard has no such view) |
| ![](media/demos/handoff.png) | The handoff page a person opens |
| ![](media/demos/terminal-kitty.png) | `openbase term` in kitty, on MDN |
