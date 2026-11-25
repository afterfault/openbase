# Demos

Every clip and screenshot here comes from a scripted run against a local
OpenBase stack, driven through the public API, the Browserbase SDK, MCP and the
`openbase` CLI, with no model in the loop. Rebuild them all with `make demos`
([`scripts/demos`](../scripts/demos/README.md)).

## Clips

| | |
|---|---|
| [![](media/demos/hero.png)](media/demos/hero.mp4) | **An agent script and the dashboard.** The Browserbase SDK opens a session and shops books.toscrape.com; the dashboard picks the session up and shows it live. [MP4](media/demos/hero.mp4), [GIF](media/demos/hero.gif) |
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
| ![](media/demos/replay.png) | After the session: see what the agent saw |
| ![](media/demos/functions.png) | Functions and recent invocations |
| ![](media/demos/check-page.png) | `check_page` tool output at mobile, tablet and desktop (a real result, laid out for this page; the dashboard has no such view) |
| ![](media/demos/visual-diff.png) | `visual_compare` tool output: the diff images (a real result, laid out for this page; the dashboard has no such view) |
| ![](media/demos/handoff.png) | The handoff page a person opens |
| ![](media/demos/terminal-kitty.png) | `openbase term` in kitty, on MDN |
