# Demo media

`make demos` (this directory's `run.sh`) rebuilds every clip and screenshot in
[`docs/media/demos`](../../docs/media/demos) from scratch. Each one is a scripted
run against a throwaway local stack, driven through the public API, the
Browserbase SDK, MCP and the `openbase` CLI. No model is called and no model API
key is needed: the "agents" here are scripts that make the same calls an agent
would.

| Scene | Script | What it shows |
|---|---|---|
| README hero | `hero.mjs` + `hero-flow.mjs` | A scripted coding agent checks a local dev server through a tunnel with `check_page`, signs up and records the run; the dashboard shows the same browser live, then the run |
| Terminal browser | `term.mjs`, `term-shot.mjs` | `openbase term` in kitty, on MDN by default (`terminal-mdn.mp4`) or Wikipedia (`terminal-wikipedia.mp4`) |
| Coding agent | `mcp.mjs` + `mcp-flow.mjs` | A local dev server through `openbase tunnel`, then `check_page`, `visual_compare`, `record_flow` and a graded run |
| Human handoff | `handoff.mjs` + `handoff-flow.mjs` | The agent hands the browser to a person, who signs in and presses Done; the agent carries on |
| Fetch and Search | `api.mjs` + `api-tour.sh` | `/v1/fetch` and `/v1/search` with curl |
| Screenshots | `shots.mjs` | Dashboard, live view, runs and verdicts, recording, Functions, handoff page, check_page and visual diff results |

`app/` is the small "Fieldnotes" site the coding-agent and handoff scenes work
on (with two deliberate bugs for `check_page` to find), served by
`devserver.mjs`. `fn/` is the Function the screenshots deploy.

## Running

Linux with Docker, Xvfb, kitty, ffmpeg, xdotool, xsetroot, node, bun, jq, curl
and Go. Captures happen on private X displays (:185 to :189), so no desktop is
needed.

```bash
make demos                              # build images, run every scene, encode
DEMOS_SKIP_BUILD=1 make demos           # reuse openbase/*:demos images
DEMOS_SCENES="mcp handoff" make demos   # some scenes only
DEMOS_KEEP_STACK=1 make demos           # leave the stack up afterwards
```

| Variable | Default | Meaning |
|---|---|---|
| `DEMOS_TAG` | `demos` | Image tag and compose project suffix (`openbase-demos-$DEMOS_TAG`) |
| `DEMOS_PORT` | `18600` | Where the stack's API listens on 127.0.0.1 |
| `DEMOS_WORK` | `.demos-work` | Stack keys (mode 600), raw captures, artifacts |
| `DEMOS_MEDIA` | `docs/media/demos` | Where encoded media goes |
| `DEMOS_CHROMIUM` | playwright-core's | Chromium for the dashboard windows |
| `DEMOS_TERM_SITE` | `mdn` | Site for the terminal scenes: `mdn` or `wikipedia` (`sites.mjs`) |

The stack's keys stay in `$DEMOS_WORK/stack/demo.env`; the scripts print
neither keys nor tokenised links (`redact` in `lib.mjs`). Live sites
(books.toscrape.com, MDN, Wikipedia, the search backend) can change, so a rerun
can differ in detail. The terminal scenes wait until their site answers 200.
Wikipedia rate-limits an address that loads it often, which is why it is opt-in:
the README's Wikipedia clip comes from `DEMOS_TERM_SITE=wikipedia DEMOS_SCENES=term`.
