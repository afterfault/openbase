# Real-world browser tasks

This suite measures how often agents finish the same public tasks across OpenBase and
Browserbase. Each task has a deterministic Playwright oracle that exercises the public
site and runs the same grader as the model runners. Local Chromium is the development
baseline.

| Task | Phase | Product category | Grading and known sources of variance |
| --- | ---: | --- | --- |
| `hn-top-story` | 0 | Navigation and extraction | The agent opens the comments for the lead Hacker News story and reports its title and a positive integer for points. The grader checks the comments URL and the title against the Firebase API's current top five. Front-page rank and Firebase updates can move independently. |
| `login-saved-context` | 1 | Authentication and context persistence | The first session signs in on The Internet demo using credentials shown on the page. The harness releases it and creates a second session with the same saved context. The second session must reach `/secure` while still signed in, and the grader verifies the logout link. Local Chromium reuses the profile directory and restores session-only cookies from memory. The public mirror can cold-start. |
| `form-validation-datepicker` | 0 | Forms, validation, and date picking | DemoQA must first show validation on a blank submission. The harness records this and the March 15, 1990 date-picker interaction in browser session storage. The fresh grader checks both observations and the confirmation modal for the requested name, email, gender, mobile, birth date and subject. Widget markup can change. |
| `upload-file` | 1 | File upload | The harness provisions a synthetic `report-q3.csv` through Session Uploads. The oracle uses the uploaded browser-side path. Local runs create the same file and use Playwright `setInputFiles` for the oracle. browser-use sends an upload's bytes through the page from its own machine, so for a remote provider its runner gets a local copy of the file instead of the browser-side path. The grader checks that the demo's confirmation names the file. The public mirror can cold-start or refuse POST requests. |
| `download-invoice` | 1 | File download and integrity | The agent uses the download control on a public GitHub file page. The grader reads the filename from the Session Downloads ZIP, or from a Playwright download event on local, and compares PDF magic bytes, size, and SHA-256 against the raw PDF fetched from a pinned commit. The page uses GitHub's public file view for the sample. If the branch file changes, the checksum check will flag it. [Sample invoice file](https://github.com/sandeshnaroju/sample-invoice-html-template/blob/master/invoice.pdf) |
| `nested-frames` | 0 | Nested browsing contexts | The grader reads the live child frames and compares their visible texts in left, middle, right, bottom order. The public mirror can cold-start. |
| `shadow-dom` | 0 | Shadow DOM | The grader reads each rendered slot from its live shadow root and compares the two strings in document order. Both examples must have rendered content. The public mirror can cold-start. |
| `infinite-scroll` | 0 | Dynamic content and extraction | The page must have loaded at least 42 quotes. The grader compares quote 42's author and first five words with item two on page five of the JSON API used by the website. This depends on the site's page size and ordering. |
| `cookie-banner-search` | 0 | Consent and site search | The grader checks the GOV.UK consent cookie and verifies the reported passport title against the page reached by opening the first result for “renew passport.” The search index and consent UI can change. |
| `checkout-reconnect` | 0 | Session lifecycle and multi-step workflow | The Sauce Demo cart must contain the backpack and bike light before all task clients disconnect. A second run attaches to the same keep-alive session. The grader checks the order confirmation after checkout. Sauce Demo simulates checkout. No payment is taken. |

The four The Internet tasks use [the public Render mirror](https://the-internet.onrender.com)
because all four requested Heroku endpoints returned HTTP 503 during verification. The mirror
serves the same paths and preserves the form, nested frames and shadow-slot behavior.

## Fixture tasks

Six harder tasks run against the bench fixture server (`bench/fixtures/server.ts`)
instead of a public site, so their graders read exact server-side state and nothing
outside the repository can change the answer. They are added when
`TASKS_FIXTURE_URL` is set: the origin the browser opens, for example
`http://fixa.test:18110` on the bench session network. `TASKS_FIXTURE_API` is the
same server as the harness reaches it, for example `http://127.0.0.1:18110`. Each
run gets its own id from an `evrun` cookie (HttpOnly, so page scripts cannot read
or change it), so runs do not share state. The server's `/…/state` endpoints that
graders read answer only requests carrying `x-fixture-grader: $FIX_GRADER_TOKEN`;
`bench/scripts/stack.sh` generates the token and the harness reads it from
`TASKS_FIXTURE_TOKEN` (or `BENCH_FIXTURE_GRADER_TOKEN` in the bench state file).
An agent's page JavaScript gets 403, so it cannot read the expected answer.

| Task | Requires | What makes it hard | Grader |
| --- | --- | --- | --- |
| `fx-cheapest-multitab` | - | Product details open in new tabs; the price is only on the details page. | The reported SKU and price match the cheapest product and the server saw every details page. |
| `fx-login-otp-context` | contexts | Sign in with a one-time code, then change the display name in a second session that reuses the saved context. | The server records exactly one sign-in and the new display name. |
| `fx-report-download-verify` | downloads | Download a CSV over plain HTTP, confirm it with a code shown after the download, and count its rows. | The server checks the downloaded file's SHA-256 and the confirmation; the answer must give the row count. |
| `fx-crash-recovery` | - | The renderer crashes on the first visit to the review step; the agent must reload and finish. | An order exists with the requested name and city, and the server saw the review step load at least twice; a run whose crash never fired is an infrastructure error, not a pass. |
| `fx-blocked-popup-invoice` | - | The invoice opens in a popup after 5.5 seconds; a direct link is the fallback. | The reported invoice id and total match the server. |
| `fx-iframe-shadow-checkout` | - | Checkout runs in a cross-site iframe with a shadow-DOM quantity stepper. | The server records 3 Teal Mugs and the reported order number. |

Local runs need the fixture host names to resolve: pass
`TASKS_LOCAL_CHROMIUM_ARGS='--host-resolver-rules=MAP fixa.test 127.0.0.1,MAP fixb.test 127.0.0.1'`
(newline-separated for several flags).

To match another provider's launch, `TASKS_LOCAL_HEADFUL=1` runs the local
Stagehand browser windowed instead of `--headless`, and
`TASKS_LOCAL_IGNORE_DEFAULT_ARGS=1` drops Stagehand's default flags so
`TASKS_LOCAL_CHROMIUM_ARGS` is the whole set. `STAGEHAND_CHROME_PATH` picks the
executable; `bench/scripts/chromium-docker.sh` is an executable that runs the OpenBase
browser image's own Chromium for the matched baseline ([benchmarks](benchmarks.md#agent-eval)).

## Run the suite

Use Node 22.18 or newer, Bun, and uv. From the repository root:

```sh
cd tasks
bun install --frozen-lockfile
uv sync --locked --project browser_use
bunx playwright install chromium --only-shell
bunx tsx src/cli.ts run --provider local --runner oracle --runs 3
bunx tsx src/cli.ts report .results/*/local-oracle.jsonl
```

Pass repeated `--task <id>` flags to select tasks and `--concurrency N` to run them
in parallel. The results file uses the UTC date and appends one JSON line per
attempt to `.results/YYYY-MM-DD/<provider>-<runner>.jsonl`. Unsupported tasks print
a skip reason and stay outside the success-rate denominator. The report accepts
multiple JSONL files and includes the 95% Wilson interval, median duration and
failure breakdown for every task and provider/runner pair, plus an overall row per
pair. Keep separate result files when comparing models for the same provider and runner.

| Provider | Configuration |
| --- | --- |
| `local` | Playwright Chromium. For the Stagehand runner use Chrome or Chromium with extension support. Set `STAGEHAND_CHROME_PATH` if the Stagehand SDK cannot locate the browser. |
| `openbase` | `OPENBASE_BASE_URL` and `OPENBASE_API_KEY`. Defaults to Phase 0 capabilities. Set `OPENBASE_TASK_FEATURES` to a comma-separated list of deployed Phase 1 capabilities from `contexts,uploads,downloads` to enable those tasks. |
| `browserbase` | `BROWSERBASE_API_KEY`. The SDK uses `https://api.browserbase.com`. The project's plan must allow the capabilities used by the selected tasks. |

The model runners require `--model <provider/model>` and `--budget-usd X`. Priced
model IDs and source rates are recorded in [pricing.ts](../tasks/src/pricing.ts).
The runner subprocess reads the corresponding model provider key at runtime.
OpenAI uses `OPENAI_API_KEY`, Anthropic uses `ANTHROPIC_API_KEY`, and Google uses
`GOOGLE_API_KEY` or `GEMINI_API_KEY`. Stagehand 4.4 exposes browser and AI tools
for a tool-calling agent loop. Its estimated cost includes both the agent loop
and Stagehand's metrics. browser-use is pinned to
[1.0.3](https://pypi.org/project/browser-use/1.0.3/) and supplies its usage counts
from the run result.

Some models charge more for a call whose prompt exceeds a size threshold
(`longContext` in pricing.ts; for `anthropic/claude-haiku-5-5`, 5x above 100K input
tokens). The Stagehand runner sees each model call and counts the tokens of calls
over the threshold separately; the estimate charges them the multiplied rate on
uncached input, which overstates cost when part of a long prompt was a cache read.
browser-use reports only aggregate usage, so its estimate cannot apply the surcharge
and understates the cost of runs with long prompts.

The budget caps scheduling based on completed runs. Runs already in flight finish,
so estimated spend can exceed the cap. The harness stops scheduling if a runner
exits without a usable usage report. The Stagehand runner stops its agent at
200 s, inside the 240 s subprocess deadline, and replies with the usage of the
steps that finished, marked `usagePartial`; the run is recorded as a timeout
and still counts toward the budget. Pricing estimates cover model tokens.
Browser time, proxies and other provider charges are billed separately.

Each final grader attaches via fresh CDP to the same live browser, before release.
State-changing tasks grade browser or provider evidence. Tasks that request an
answer check it against browser state or the public source. The harness retries transient gateway errors on the initial page load before taking
any task action. The result categories distinguish provider/CDP failures, agent failures, timeouts, grader mismatches,
access blocks, CAPTCHA and site changes. An oracle that cannot complete or verify
the public task records `site_changed`. Provider and browser failures record
`infra_error` for every runner.
