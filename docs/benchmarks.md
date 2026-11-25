# Benchmarks

OpenBase runs three kinds of benchmark, all in this repository:

| What | Where | Measures |
| --- | --- | --- |
| Deterministic hard suite | `bench/` (`src/cases.ts`) | 34 pass/fail cases on browser features agents rely on |
| Performance | `bench/` (`src/perf.ts`) | Session start, CDP latency, page load, throughput, concurrency, memory and CPU, recording, live view, replay, API latency |
| Agent eval | `tasks/` ([tasks.md](tasks.md)) | Success rate, cost and duration of Stagehand and browser-use agents on 16 tasks |

The latest full numbers are in [bench/RESULTS.md](../bench/RESULTS.md), generated from the raw rows in
[bench/results-raw.jsonl](../bench/results-raw.jsonl). This page explains the method and summarises the results.

## Providers

- **local**: Playwright's Chromium launched on the host. There is no container, no gateway and no session API, so it is the floor for latency. Cases that need a session API (keepAlive, timeouts, live view, recording, proxy) are skipped for it.
- **openbase**: a full OpenBase stack (`bench/compose.bench.yml`, started by `bench/scripts/stack.sh`) with its Chromium in a container behind the CDP gateway.
- **browserbase**: supported when `BROWSERBASE_API_KEY` and `BROWSERBASE_PROJECT_ID` are set. It was not run for these results (no key).

## Setup for these results

- Machine: Intel Xeon Platinum 8280 @ 2.70 GHz, 8 cores, 62.8 GiB RAM, Linux 6.8, Docker 29.1.3, Node 22.22.
- The VPS is shared with other workloads. Load average ranged from about 3 to over 400 during the runs, so latency numbers carry noise; compare p50s within one run.
- Browsers: local Chrome 159 (Playwright build, headless); OpenBase Chrome 156 (the browser image, not headless).
- Code: the suite and perf numbers were measured at commits 9c6dfa1 and 37a684e, which are 9625a41 and 6d0d7b0 after rebasing onto main. RESULTS.md shows the original hashes.
- Model for the agent eval: `anthropic/claude-haiku-5-5` at $0.10 per million input tokens and $0.50 per million output tokens, 5x for calls with prompts over 100K tokens (`tasks/src/pricing.ts`).

## Deterministic suite

Each case drives a fixture page served by `bench/fixtures/server.ts` on two origins (`fixa.test`, `fixb.test`) and checks the result in the page or on the server, so nothing outside the repository changes the answer. A case is retried once; it fails only if every attempt fails.

| Area | Cases |
| --- | --- |
| Frames, DOM, SPA | cross-site OOPIF, shadow DOM, client-side routing on a heavy SPA |
| Network | WebSocket, SSE, service worker, authenticated proxy |
| Files | 100 MiB upload (OpenBase's default upload limit), 200 MiB HTTPS download checked byte for byte, a download from a plain-HTTP page, 20 simultaneous downloads from one click |
| Tabs and dialogs | popups and many tabs, alert/confirm/prompt, beforeunload |
| Permissions and input | geolocation, clipboard, drag and drop, CDP input |
| Rendering and media | canvas and WebGL, video autoplay |
| Security | strict CSP, HTTP basic auth |
| State and lifecycle | cookies persisted through a context, reconnect to a keepAlive session, disconnect ends a session, session timeout, renderer crash recovery, isolation between concurrent sessions |
| CDP and stealth | network interception, emulation, `navigator.webdriver`, user agent and window metrics |
| Observability | live-view screencast, recording and replay |

**Result: OpenBase 34/34. Local 24/28, with 6 skipped** because local has no session API. Local fails the plain-HTTP and simultaneous downloads (no download policy is set for it), WebGL (no GPU and no SwiftShader flag) and the stealth case (headless shell: `navigator.webdriver` is true and the user agent says HeadlessChrome). That is the raw-Chromium baseline, which is why the cases exist.

## Performance

Every metric reports p50, p95 and p99 with the sample count. Selected p50s (full table in RESULTS.md):

| Metric | local | openbase |
| --- | --- | --- |
| Create to first CDP command, cold (session API, connect, first command) | 587 ms | 1392 ms (p95 2409) |
| Connect to first command, warm | 7.6 ms | 10.5 ms |
| CDP round trip, page target | 1.1 ms | 2.6 ms |
| Simple page load / heavy page load | 47 / 410 ms | 105 / 1325 ms |
| Throughput (create, load, close in a loop) | 74 sessions/min | 40 sessions/min |
| Max stable concurrency (no errors, CDP p95 < 500 ms, create p95 < 30 s) | 5 (host memory guard at 10) | 15 (host guard stopped the ramp at 20) |
| Memory per session | 405 MiB | 255 MiB |
| Heavy page load, recording off / on | - | 723 / 1310 ms; memory 391 / 465 MiB |
| Live-view frame latency (page change to frame received) | - | 172 ms (p95 246) |
| Replay render / colour fidelity | - | 22 ms / 4 of 4 frames |
| API latency, 10 concurrent clients | - | 9-11 ms (p95 25-31) |

OpenBase pays for a container start and a gateway hop: cold creation is about 0.8 s slower and CDP adds about 1.5 ms per call. Recording almost doubles heavy page load time on this host, so leave it off for latency-sensitive work. Local throughput is higher because it skips the container; OpenBase scales further because each session is cheaper in memory.

## Agent eval

The 10 public-site tasks from [tasks.md](tasks.md) plus 6 fixture tasks with server-side graders. Runs per task: 5, except Stagehand on `fx-crash-recovery` (1 per provider: it hangs until the 240 s runner deadline) and the oracle (1; 2 for `fx-report-download-verify` after its fix). Intervals are 95% Wilson intervals.

| Task | Provider | Runner | Passed | Success rate | 95% Wilson interval | Median duration | Failures |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Overall | local | browser-use | 71/80 | 88.8% | 80.0%–94.0% | 23444.5 ms | agent_error (2), grader_mismatch (7) |
| Overall | local | stagehand | 39/76 | 51.3% | 40.3%–62.2% | 29342.5 ms | agent_error (3), grader_mismatch (33), timeout (1) |
| Overall | openbase | browser-use | 71/80 | 88.8% | 80.0%–94.0% | 24423 ms | agent_error (2), grader_mismatch (6), site_changed (1) |
| Overall | openbase | oracle | 16/17 | 94.1% | 73.0%–99.0% | 6475 ms | site_changed (1) |
| Overall | openbase | stagehand | 56/76 | 73.7% | 62.8%–82.3% | 29044 ms | grader_mismatch (19), timeout (1) |

The oracle is a scripted, non-model runner that checks each task can be done on the provider. Its one failure was a public site returning HTTP 503 (`site_changed`). The `fx-report-download-verify` oracle first failed on OpenBase every time, because it read Playwright's `download.path()`, which is not available over a remote CDP connection. It now counts rows from the same URL in the page. That was a harness bug; the provider stored the download correctly.

Per task:

| Task | Provider | Runner | Passed | Success rate | 95% Wilson interval | Median duration | Failures |
| --- | --- | --- | --- | --- | --- | --- | --- |
| checkout-reconnect | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 40310 ms | — |
| checkout-reconnect | local | stagehand | 2/5 | 40.0% | 11.8%–76.9% | 61198 ms | grader_mismatch (3) |
| checkout-reconnect | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 41986 ms | — |
| checkout-reconnect | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 5118 ms | — |
| checkout-reconnect | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 77087 ms | — |
| cookie-banner-search | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 27886 ms | — |
| cookie-banner-search | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 36481 ms | — |
| cookie-banner-search | openbase | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 24425 ms | grader_mismatch (1) |
| cookie-banner-search | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 6475 ms | — |
| cookie-banner-search | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 24355 ms | — |
| download-invoice | local | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 142865 ms | grader_mismatch (1) |
| download-invoice | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 16487 ms | — |
| download-invoice | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 26570 ms | — |
| download-invoice | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 9477 ms | — |
| download-invoice | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 16248 ms | — |
| form-validation-datepicker | local | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 27168 ms | grader_mismatch (1) |
| form-validation-datepicker | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 111029 ms | agent_error (3), grader_mismatch (2) |
| form-validation-datepicker | openbase | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 33592 ms | grader_mismatch (2) |
| form-validation-datepicker | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 13116 ms | — |
| form-validation-datepicker | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 99951 ms | — |
| fx-blocked-popup-invoice | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 28896 ms | — |
| fx-blocked-popup-invoice | local | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 24786 ms | grader_mismatch (1) |
| fx-blocked-popup-invoice | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 24531 ms | — |
| fx-blocked-popup-invoice | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 14298 ms | — |
| fx-blocked-popup-invoice | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 24408 ms | — |
| fx-cheapest-multitab | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 10798 ms | — |
| fx-cheapest-multitab | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 35217 ms | grader_mismatch (5) |
| fx-cheapest-multitab | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13941 ms | — |
| fx-cheapest-multitab | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 4398 ms | — |
| fx-cheapest-multitab | openbase | stagehand | 1/5 | 20.0% | 3.6%–62.4% | 34631 ms | grader_mismatch (4) |
| fx-crash-recovery | local | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 105046 ms | agent_error (2) |
| fx-crash-recovery | local | stagehand | 0/1 | 0.0% | 0.0%–79.3% | 243521 ms | timeout (1) |
| fx-crash-recovery | openbase | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 114354 ms | agent_error (2) |
| fx-crash-recovery | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 5508 ms | — |
| fx-crash-recovery | openbase | stagehand | 0/1 | 0.0% | 0.0%–79.3% | 249252 ms | timeout (1) |
| fx-iframe-shadow-checkout | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 24853 ms | — |
| fx-iframe-shadow-checkout | local | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 31965 ms | grader_mismatch (1) |
| fx-iframe-shadow-checkout | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 21406 ms | — |
| fx-iframe-shadow-checkout | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 3633 ms | — |
| fx-iframe-shadow-checkout | openbase | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 32652 ms | grader_mismatch (1) |
| fx-login-otp-context | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 27753 ms | — |
| fx-login-otp-context | local | stagehand | 1/5 | 20.0% | 3.6%–62.4% | 49974 ms | grader_mismatch (4) |
| fx-login-otp-context | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 33043 ms | — |
| fx-login-otp-context | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 7536 ms | — |
| fx-login-otp-context | openbase | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 46314 ms | grader_mismatch (1) |
| fx-report-download-verify | local | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 25009 ms | grader_mismatch (2) |
| fx-report-download-verify | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 44157 ms | grader_mismatch (5) |
| fx-report-download-verify | openbase | browser-use | 2/5 | 40.0% | 11.8%–76.9% | 28736 ms | grader_mismatch (3) |
| fx-report-download-verify | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 6633.5 ms | — |
| fx-report-download-verify | openbase | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 49299 ms | grader_mismatch (5) |
| hn-top-story | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 11807 ms | — |
| hn-top-story | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 18952 ms | — |
| hn-top-story | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 16047 ms | — |
| hn-top-story | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 13772 ms | — |
| hn-top-story | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 22019 ms | — |
| infinite-scroll | local | browser-use | 2/5 | 40.0% | 11.8%–76.9% | 16196 ms | grader_mismatch (3) |
| infinite-scroll | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 20683 ms | grader_mismatch (5) |
| infinite-scroll | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 16933 ms | — |
| infinite-scroll | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 6633 ms | — |
| infinite-scroll | openbase | stagehand | 2/5 | 40.0% | 11.8%–76.9% | 52029 ms | grader_mismatch (3) |
| login-saved-context | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 18390 ms | — |
| login-saved-context | local | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 51749 ms | grader_mismatch (1) |
| login-saved-context | openbase | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 27227 ms | site_changed (1) |
| login-saved-context | openbase | oracle | 0/1 | 0.0% | 0.0%–79.3% | 11224 ms | site_changed (1) |
| login-saved-context | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 34657 ms | — |
| nested-frames | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 10737 ms | — |
| nested-frames | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 8400 ms | — |
| nested-frames | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13281 ms | — |
| nested-frames | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 4156 ms | — |
| nested-frames | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 7757 ms | — |
| shadow-dom | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 12434 ms | — |
| shadow-dom | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 15794 ms | grader_mismatch (5) |
| shadow-dom | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13573 ms | — |
| shadow-dom | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 3805 ms | — |
| shadow-dom | openbase | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 16790 ms | grader_mismatch (5) |
| upload-file | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13538 ms | — |
| upload-file | local | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 14209 ms | grader_mismatch (1) |
| upload-file | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 16320 ms | — |
| upload-file | openbase | oracle | 1/1 | 100.0% | 20.7%–100.0% | 5789 ms | — |
| upload-file | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 15324 ms | — |

Total model spend for all agent runs in this round, including debugging and excluded batches: about $2.90 (estimated from token counts).

### What the failures mean

- **browser-use matches across providers** (71/80 on both). Its misses are `fx-report-download-verify` (it reads the CSV without making the browser download it, so the file is missing from the session downloads), `fx-crash-recovery` (the agent errors out after the renderer crash) and the date picker in `form-validation-datepicker`.
- **Stagehand scores 0/5 on `shadow-dom` (it does not return both shadow-root texts) and `fx-report-download-verify` (wrong row count) on both providers**, and times out on `fx-crash-recovery` because its `act` call does not return after the renderer crashes. These are runner limits, not provider differences.
- **Local Stagehand (51%) scores below OpenBase Stagehand (74%).** The local runs were collected on 2026-11-24 and 2026-11-25 while the local launch fixes below were landing, and they use headless Chrome 159 instead of headful Chrome 156. Treat the gap as indicative, not as a provider effect.

### Excluded runs

Kept under `tasks/.results/before-image/` and `excluded-debug/` on the benchmark host, not in the tables above:

- browser-use runs before the tab fix (local 47/96, OpenBase 24/48): the runner closed the agent's tab, so every state-graded task failed.
- five OpenBase browser-use `upload-file` runs (0/5) from before the upload fix; the task was rerun 5 times after it.
- one OpenBase browser-use batch stopped by hand when the runner changed mid-batch, and debugging runs.
- OpenBase Stagehand before the download and WebGL fixes: 35/45 (77.8%, interval 63.7-87.5%).

## Before and after

The suite found these, and they were fixed at the root:

| Problem | Where | Fix | Before | After |
| --- | --- | --- | --- | --- |
| Plain-HTTP, repeated and large downloads stalled after the client disconnected | product (`internal/agent/downloads.go`) | The agent keeps a private CDP connection that re-applies `Browser.setDownloadBehavior` once the last client leaves | 3 download cases failed | pass |
| No WebGL context in the GPU-less container | product (browser flags) | `--enable-unsafe-swiftshader` | canvas-webgl failed | pass |
| browser-use started in its own blank tab and closed it before grading | agent runner | Adopt the prepared tab | state-graded tasks 0% | 71/80 |
| browser-use could not upload to a remote browser | agent runner | Give it a local copy of the file | upload-file 0/5 on OpenBase | 5/5 |
| Stagehand could not attach on OpenBase | agent harness | Release the harness connection before the runner attaches (one client at a time) | infra errors | 56/76 |
| First page load took about 25 s locally | local launch | `--password-store=basic` | 25 s stall | none |
| The download oracle read a path that does not exist over remote CDP | oracle | Count rows from the page instead | 0/1 on OpenBase | 2/2 |

Suite: OpenBase went from 27/34 to 34/34. The product failures were the download cases and WebGL. The other early failures were bugs in the cases (an upload above the 100 MiB default limit, the popup, proxy-auth and emulation checks), fixed before the final run.

## Reproduce

```sh
cd bench && bun install
bench/scripts/stack.sh up                      # OpenBase plus the fixture server, under BENCH_TAG
set -a; . .state/$BENCH_TAG/env; set +a
bunx tsx src/cli.ts suite --provider openbase --out .results/run/suite-openbase.jsonl
bunx tsx src/cli.ts perf  --provider openbase --out .results/run/perf-openbase.jsonl
bunx tsx src/cli.ts report --results .results/run --out RESULTS.md
bench/scripts/stack.sh down
```

Use `--provider local` for the baseline. Agent runs: see [tasks.md](tasks.md); always pass `--budget-usd`.

## CI gate

The `bench` job in `.github/workflows/ci.yml` starts a stack, runs the light subset of the suite (30 cases, one retry each) and a quick perf pass, then runs `gate` against `bench/thresholds.json`. A required case fails the job only if both attempts failed and the case is not listed in `knownFailing`. Perf ceilings are p95 values well above the numbers above, to catch large regressions rather than noise on shared runners.
