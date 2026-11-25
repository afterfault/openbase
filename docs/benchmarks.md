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
- The VPS is shared with other workloads. Load average ranged from about 4 to 51 during the suite and perf runs, so latency numbers carry noise; compare p50s within one run.
- Browsers for the suite and perf: local Chrome 159 (Playwright build, headless); OpenBase Chrome 156 (the browser image, headful under Xvfb). The agent eval's local browsers are described under [Agent eval](#agent-eval).
- Code: the suite and perf numbers were measured at commit fac2e8c, the one RESULTS.md shows. The agent runs used the same `tasks/` harness and an OpenBase stack built from the same changes before they were rebased onto main's Kubernetes merge.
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

**Result: OpenBase 34/34. Local 24/28, with 6 skipped** because local has no session API (so `suite --provider local` exits non-zero: the exit code is the gate's verdict). Local fails the plain-HTTP and simultaneous downloads (no download policy is set for it), WebGL (no GPU and no SwiftShader flag) and the stealth case (headless shell: `navigator.webdriver` is true and the user agent says HeadlessChrome). That is the raw-Chromium baseline, which is why the cases exist.

## Performance

Every metric reports p50, p95 and p99 with the sample count. A p95 is shown only from 20 samples and a p99 only from 100; below that they would just be the maximum. Selected values (full table in RESULTS.md):

| Metric | local | openbase |
| --- | --- | --- |
| Create to first CDP command, cold (session API, connect, first command) | 291 ms (p95 404) | 1272 ms (p95 1934) |
| Create to first page load, cold | 423 ms (p95 662) | 1447 ms (p95 2065) |
| Connect to first command, warm | 2.7 ms (p95 6.3) | 6.4 ms (p95 15.8) |
| CDP round trip, page target | 0.5 ms (p95 1.6) | 1.2 ms (p95 4.6) |
| Simple / heavy page load | 18 / 441 ms | 99 / 1477 ms |
| Throughput (create, load, close in a loop) | 137 sessions/min | 72 sessions/min |
| Heavy page load, recording off / on | - | 530 / 713 ms (p95 951 / 1091) |
| Session memory, recording off / on (PSS of the session's processes) | - | 644 / 672 MiB |
| Live-view frame latency (page change to frame received) | - | 66 ms (p95 82) |
| Replay render / colours seen | - | 1014 ms / 3 of 4 (the first, red, frame was missed) |
| API latency, 10 concurrent clients | - | 5.5-7.1 ms (p95 12-15) |

OpenBase pays for a container start and a gateway hop: a cold session is about 1 s slower to its first command and CDP adds under 1 ms per call at p50. Recording adds about a third to heavy page load time on this host. Local throughput is higher because it skips the container.

### Memory and scale

Both providers were measured the same way at the same session counts. Each step opens N sessions at once, loads the heavy fixture page in each, sends 20 CDP probes per session, and reads the proportional set size (PSS) of each session's processes: the whole process tree, and the Chromium processes alone. PSS splits shared pages between the processes that share them, so per-session memory falls as N grows.

| Sessions | local: create p95 / CDP p95 | local MiB per session | openbase: create p95 / CDP p95 | openbase MiB per session (Chromium only) |
| --- | --- | --- | --- | --- |
| 1 | 165 / 4.9 ms | 420 | 2084 / 11.4 ms | 443 (415) |
| 5 | 374 / 4.4 ms | 265 | 3540 / 9.3 ms | 280 (262) |
| 10 | 1941 / 11.1 ms | 241 | 6404 / 39 ms | 253 (235) |
| 15 | 5351 / 18.2 ms | 224 | 8975 / 30.7 ms | 244 (226) |

- Both were stable (no errors, CDP p95 under 500 ms, create p95 under 30 s) at every step up to 15 sessions. At 20 the host memory guard, which keeps 4 GiB free on this shared machine, stopped both ramps. So 15 is the limit of this host, not of either provider, and this run does not show one scaling further than the other.
- Chromium itself uses about the same memory on both. An OpenBase session's agent and Xvfb add about 18-28 MiB on top.

## Agent eval

The 10 public-site tasks from [tasks.md](tasks.md) plus 6 fixture tasks with server-side graders. Each model runner ran every task 5 times on each provider with `anthropic/claude-haiku-5-5`. The oracle is a scripted, non-model runner that checks each task can be done on the provider; it ran once per task and session, and more often on the fixture tasks while their graders were being fixed.

Two intervals are shown. The 95% Wilson interval treats every run as independent. The 95% task bootstrap resamples whole tasks (10,000 resamples, fixed seed), so it accounts for runs of the same task being alike; it is the one to read for the overall rates. Per-task rows have only the Wilson interval.

### Matched and unmatched baselines

- **Stagehand: matched.** Local Stagehand runs the browser image's own Chromium (Chrome 156) through [bench/scripts/chromium-docker.sh](../bench/scripts/chromium-docker.sh): headful under Xvfb at 1440x1000, with the flags the OpenBase agent passes (`--no-first-run --no-default-browser-check --disable-sync --disable-background-networking --force-webrtc-ip-handling-policy=disable_non_proxied_udp --enable-unsafe-swiftshader --lang=en-US`). Stagehand's local launcher adds its own `--remote-debugging-port`, `--user-data-dir`, `--window-size` and, because the container runs as root, `--no-sandbox`. Its helper extension also needs `--remote-allow-origins=*` and `--enable-unsafe-extension-debugging`, which OpenBase does not set. Both providers ran the same harness commit, 5 runs per task, 2 at a time.
- **browser-use: not matched.** Its local baseline is Playwright's headless Chrome 159 with `--no-sandbox`, against OpenBase's headful Chrome 156. Read its local column as a reference point, not as a controlled comparison.

### Results

| Task | Provider | Runner | Passed | Success rate | 95% Wilson interval | 95% task bootstrap | Median duration | Failures |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Overall | local | browser-use | 71/80 | 88.8% | 80.0%–94.0% | 78.8%–97.5% | 23444.5 ms | agent_error (2), grader_mismatch (7) |
| Overall | local | oracle | 21/22 | 95.5% | 78.2%–99.2% | 84.2%–100.0% | 1861.5 ms | site_changed (1) |
| Overall | local | stagehand | 44/78 | 56.4% | 45.4%–66.9% | 32.0%–80.0% | 30820 ms | agent_error (1), grader_mismatch (28), timeout (5) |
| Overall | openbase | browser-use | 71/80 | 88.8% | 80.0%–94.0% | 78.8%–97.5% | 24423 ms | agent_error (2), grader_mismatch (6), site_changed (1) |
| Overall | openbase | oracle | 37/39 | 94.9% | 83.1%–98.6% | 83.3%–100.0% | 7426 ms | site_changed (2) |
| Overall | openbase | stagehand | 53/80 | 66.3% | 55.4%–75.7% | 45.0%–85.0% | 33284 ms | grader_mismatch (22), timeout (5) |

- **Stagehand: no overall difference is shown.** OpenBase passed 53/80 (66.3%; task bootstrap 45.0%–85.0%) and local 44/78 (56.4%; 32.0%–80.0%). The difference, 9.8 points, has a 95% paired task-bootstrap interval of −6.3 to +29.6 points, so it could be zero. The gap comes from a few tasks: `form-validation-datepicker` (local 0/5, OpenBase 5/5), `fx-login-otp-context` (0/4 and 5/5) and `infinite-scroll` (0/5 and 2/5). Local did better on `fx-iframe-shadow-checkout` (5/5 and 3/5), `cookie-banner-search` and `login-saved-context` (5/5 and 4/5 each). The cause of these per-task gaps was not established.
- **browser-use: the same total on both providers, not the same tasks.** Both passed 71/80 (88.8%; task bootstrap 78.8%–97.5%); the paired difference is 0 points (−7.5 to +10.0). Per task, local missed more on `infinite-scroll` (2/5 and 5/5) and `download-invoice` (4/5 and 5/5); OpenBase missed more on `form-validation-datepicker` (4/5 local, 3/5 OpenBase), `fx-report-download-verify` (3/5 and 2/5), `cookie-banner-search` (5/5 and 4/5) and `login-saved-context` (5/5 and 4/5, a public-site outage). Both scored 3/5 on `fx-crash-recovery`. This baseline is unmatched (above), so these differences say nothing about the provider on their own.

Per task:

| Task | Provider | Runner | Passed | Success rate | 95% Wilson interval | Median duration | Failures |
| --- | --- | --- | --- | --- | --- | --- | --- |
| checkout-reconnect | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 40310 ms | — |
| checkout-reconnect | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 1486 ms | — |
| checkout-reconnect | local | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 99330 ms | grader_mismatch (1) |
| checkout-reconnect | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 41986 ms | — |
| checkout-reconnect | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 5949 ms | — |
| checkout-reconnect | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 81827 ms | — |
| cookie-banner-search | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 27886 ms | — |
| cookie-banner-search | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 1074 ms | — |
| cookie-banner-search | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 23785 ms | — |
| cookie-banner-search | openbase | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 24425 ms | grader_mismatch (1) |
| cookie-banner-search | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 7005.5 ms | — |
| cookie-banner-search | openbase | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 42179 ms | grader_mismatch (1) |
| download-invoice | local | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 142865 ms | grader_mismatch (1) |
| download-invoice | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 2114 ms | — |
| download-invoice | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 17277 ms | — |
| download-invoice | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 26570 ms | — |
| download-invoice | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 9071 ms | — |
| download-invoice | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 14548 ms | — |
| form-validation-datepicker | local | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 27168 ms | grader_mismatch (1) |
| form-validation-datepicker | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 3424 ms | — |
| form-validation-datepicker | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 109889 ms | agent_error (1), grader_mismatch (4) |
| form-validation-datepicker | openbase | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 33592 ms | grader_mismatch (2) |
| form-validation-datepicker | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 12377 ms | — |
| form-validation-datepicker | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 88365 ms | — |
| fx-blocked-popup-invoice | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 28896 ms | — |
| fx-blocked-popup-invoice | local | oracle | 2/2 | 100.0% | 34.2%–100.0% | 6346 ms | — |
| fx-blocked-popup-invoice | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 27548 ms | — |
| fx-blocked-popup-invoice | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 24531 ms | — |
| fx-blocked-popup-invoice | openbase | oracle | 3/3 | 100.0% | 43.9%–100.0% | 18481 ms | — |
| fx-blocked-popup-invoice | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 24755 ms | — |
| fx-cheapest-multitab | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 10798 ms | — |
| fx-cheapest-multitab | local | oracle | 2/2 | 100.0% | 34.2%–100.0% | 2304 ms | — |
| fx-cheapest-multitab | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 30929 ms | grader_mismatch (5) |
| fx-cheapest-multitab | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13941 ms | — |
| fx-cheapest-multitab | openbase | oracle | 3/3 | 100.0% | 43.9%–100.0% | 7767 ms | — |
| fx-cheapest-multitab | openbase | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 27504 ms | grader_mismatch (5) |
| fx-crash-recovery | local | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 105046 ms | agent_error (2) |
| fx-crash-recovery | local | oracle | 2/2 | 100.0% | 34.2%–100.0% | 1039 ms | — |
| fx-crash-recovery | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 211820 ms | timeout (5) |
| fx-crash-recovery | openbase | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 114354 ms | agent_error (2) |
| fx-crash-recovery | openbase | oracle | 3/3 | 100.0% | 43.9%–100.0% | 7459 ms | — |
| fx-crash-recovery | openbase | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 216406 ms | timeout (5) |
| fx-iframe-shadow-checkout | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 24853 ms | — |
| fx-iframe-shadow-checkout | local | oracle | 2/2 | 100.0% | 34.2%–100.0% | 1438 ms | — |
| fx-iframe-shadow-checkout | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 38054 ms | — |
| fx-iframe-shadow-checkout | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 21406 ms | — |
| fx-iframe-shadow-checkout | openbase | oracle | 3/3 | 100.0% | 43.9%–100.0% | 5560 ms | — |
| fx-iframe-shadow-checkout | openbase | stagehand | 3/5 | 60.0% | 23.1%–88.2% | 28896 ms | grader_mismatch (2) |
| fx-login-otp-context | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 27753 ms | — |
| fx-login-otp-context | local | oracle | 2/2 | 100.0% | 34.2%–100.0% | 2092.5 ms | — |
| fx-login-otp-context | local | stagehand | 0/4 | 0.0% | 0.0%–49.0% | 54063.5 ms | grader_mismatch (4) |
| fx-login-otp-context | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 33043 ms | — |
| fx-login-otp-context | openbase | oracle | 3/3 | 100.0% | 43.9%–100.0% | 10601 ms | — |
| fx-login-otp-context | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 52279 ms | — |
| fx-report-download-verify | local | browser-use | 3/5 | 60.0% | 23.1%–88.2% | 25009 ms | grader_mismatch (2) |
| fx-report-download-verify | local | oracle | 2/2 | 100.0% | 34.2%–100.0% | 2900.5 ms | — |
| fx-report-download-verify | local | stagehand | 0/4 | 0.0% | 0.0%–49.0% | 50576.5 ms | grader_mismatch (4) |
| fx-report-download-verify | openbase | browser-use | 2/5 | 40.0% | 11.8%–76.9% | 28736 ms | grader_mismatch (3) |
| fx-report-download-verify | openbase | oracle | 4/4 | 100.0% | 51.0%–100.0% | 6992 ms | — |
| fx-report-download-verify | openbase | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 43237 ms | grader_mismatch (5) |
| hn-top-story | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 11807 ms | — |
| hn-top-story | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 6051 ms | — |
| hn-top-story | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 22929 ms | — |
| hn-top-story | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 16047 ms | — |
| hn-top-story | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 10577 ms | — |
| hn-top-story | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 31940 ms | — |
| infinite-scroll | local | browser-use | 2/5 | 40.0% | 11.8%–76.9% | 16196 ms | grader_mismatch (3) |
| infinite-scroll | local | oracle | 0/1 | 0.0% | 0.0%–79.3% | 13272 ms | site_changed (1) |
| infinite-scroll | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 23094 ms | grader_mismatch (5) |
| infinite-scroll | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 16933 ms | — |
| infinite-scroll | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 6680 ms | — |
| infinite-scroll | openbase | stagehand | 2/5 | 40.0% | 11.8%–76.9% | 43924 ms | grader_mismatch (3) |
| login-saved-context | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 18390 ms | — |
| login-saved-context | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 2193 ms | — |
| login-saved-context | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 32119 ms | — |
| login-saved-context | openbase | browser-use | 4/5 | 80.0% | 37.6%–96.4% | 27227 ms | site_changed (1) |
| login-saved-context | openbase | oracle | 0/2 | 0.0% | 0.0%–65.8% | 9743 ms | site_changed (2) |
| login-saved-context | openbase | stagehand | 4/5 | 80.0% | 37.6%–96.4% | 34731 ms | grader_mismatch (1) |
| nested-frames | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 10737 ms | — |
| nested-frames | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 929 ms | — |
| nested-frames | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 10215 ms | — |
| nested-frames | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13281 ms | — |
| nested-frames | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 5791 ms | — |
| nested-frames | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 7535 ms | — |
| shadow-dom | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 12434 ms | — |
| shadow-dom | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 969 ms | — |
| shadow-dom | local | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 20927 ms | grader_mismatch (5) |
| shadow-dom | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13573 ms | — |
| shadow-dom | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 4517.5 ms | — |
| shadow-dom | openbase | stagehand | 0/5 | 0.0% | 0.0%–43.4% | 18119 ms | grader_mismatch (5) |
| upload-file | local | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 13538 ms | — |
| upload-file | local | oracle | 1/1 | 100.0% | 20.7%–100.0% | 1557 ms | — |
| upload-file | local | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 17043 ms | — |
| upload-file | openbase | browser-use | 5/5 | 100.0% | 56.6%–100.0% | 16320 ms | — |
| upload-file | openbase | oracle | 2/2 | 100.0% | 34.2%–100.0% | 5371.5 ms | — |
| upload-file | openbase | stagehand | 5/5 | 100.0% | 56.6%–100.0% | 11992 ms | — |

### What the failures mean

- **Stagehand fails four tasks on both providers**: `shadow-dom` (it does not return both shadow-root texts), `fx-report-download-verify` (wrong row count), `fx-cheapest-multitab` (wrong product) and `fx-crash-recovery`. On the crash task its `act` call never returns after the renderer crashes, so the run ends at the runner's 200 s deadline as a timeout; the usage of the steps that finished is kept and marked partial. These are runner limits, not provider differences.
- **browser-use** misses `fx-report-download-verify` when it reads the CSV without making the browser download it, errors out after the renderer crash in `fx-crash-recovery`, and sometimes mis-sets the date picker.
- The oracle's failures were public sites misbehaving (`site_changed`): HTTP 503 from the `login-saved-context` site twice on OpenBase, and the `infinite-scroll` site once locally.

### Excluded and superseded runs

One rule for both providers: **a run is excluded when the browser session could not be created, so the agent never started (`infra_error`)**. That removed 2 local Stagehand runs (`fx-login-otp-context` and `fx-report-download-verify`, where the local Chromium container did not answer within the 60 s launch timeout) and no OpenBase runs. The tables count every other run, failures included.

Kept on the benchmark host under `tasks/.results/`, not in the tables:

- `excluded-infra/`: the 2 runs above.
- `superseded-2026-11-25/`: every earlier Stagehand run on both providers (local 21, OpenBase 89), from before the matched local launch and the runner deadline fix. Two of those batches stopped part-way when a crash-task run outlived the runner deadline without reporting its usage.
- `2026-11-24/` and `excluded-2026-11-24/`: local Stagehand on headless Chrome 159 while the local launch fixes were landing.
- `before-image/`: browser-use before the tab fix (local 47/96, OpenBase 24/48; the runner closed the agent's tab, so every state-graded task failed) and OpenBase Stagehand before the download and WebGL fixes (35/45).
- `excluded-debug/`: five OpenBase browser-use `upload-file` runs (0/5) from before the upload fix, one browser-use batch stopped by hand when the runner changed mid-batch, and debugging runs.

### Spend

Model spend for every agent run in this work, including debugging, superseded and excluded runs (794 runs): **at least $5.53; worst case about $28.74**. The lower figure is the recorded token usage times the prices in `tasks/src/pricing.ts` ($0.10 per million input tokens, $0.50 per million output, 5x for a call whose prompt is over 100K tokens). The worst case charges every run whose summed input passed 100K tokens at 5x, since per-call sizes were not recorded, and charges each run without full usage (timeouts and runs that lost their usage report) as the most expensive run of the same runner, provider and task.

## Before and after

The suite found these, and they were fixed at the root:

| Problem | Where | Fix | Before | After |
| --- | --- | --- | --- | --- |
| Plain-HTTP, repeated and large downloads stalled after the client disconnected | product (`internal/agent/downloads.go`) | The agent keeps a private CDP connection that re-applies `Browser.setDownloadBehavior` once the last client leaves | 3 download cases failed | pass |
| No WebGL context in the GPU-less container | product (browser flags) | `--enable-unsafe-swiftshader` | canvas-webgl failed | pass |
| browser-use started in its own blank tab and closed it before grading | agent runner | Adopt the prepared tab | state-graded tasks 0% | 71/80 |
| browser-use could not upload to a remote browser | agent runner | Give it a local copy of the file | upload-file 0/5 on OpenBase | 5/5 |
| Stagehand could not attach on OpenBase | agent harness | Release the harness connection before the runner attaches (one client at a time) | infra errors | runs complete |
| A hung Stagehand `act` call outlived the runner deadline and lost the run's usage | agent runner | The runner returns at its own deadline with the usage so far, and exits after replying | batches stopped (usage unknown) | timeouts recorded with usage |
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

The `bench` job in `.github/workflows/ci.yml` starts a stack, runs the light subset of the suite (30 cases, one retry each) and a quick perf pass, then runs `gate` against `bench/thresholds.json`. A required case fails the job only if both attempts failed and the case is not listed in `knownFailing`. The gate also fails when a required case was skipped on every attempt, when a gated perf metric is missing, recorded errors or comes from a phase that crashed, and when a p95 rests on fewer than 20 samples (p99: 100); the command's exit code is the verdict. Perf ceilings are p95 values well above the numbers above, to catch large regressions rather than noise on shared runners.
