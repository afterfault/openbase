# Benchmarks

OpenBase runs five kinds of benchmark, all in this repository:

| What | Where | Measures |
| --- | --- | --- |
| Deterministic hard suite | `bench/` (`src/cases.ts`) | 34 pass/fail cases on browser features agents rely on |
| Performance | `bench/` (`src/perf.ts`) | Session start, CDP latency and gateway overhead, page load with and without resource blocking, throughput, concurrency, memory and CPU (idle and busy), compact page view tokens, recording, live view, recording render, API latency |
| Agent eval | `tasks/` ([tasks.md](tasks.md)) | Success rate, cost and duration of Stagehand and browser-use agents on 16 tasks |
| Modal runtime | `cmd/openbase/bench_integration_test.go` ([below](#modal)) | Create and first-CDP latency against local Docker, a burst of 90, checkpoint, restore and fork 20, cost per session-hour |
| Kubernetes scale and chaos | `scripts/k8s-scale.sh` ([below](#kubernetes)) | Cold and warm create latency, load ramps, replica, partition and node failures on a kind cluster |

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
| Observability | live-view screencast, recording and its rendered video |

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
| Recording render / colours seen | - | 1014 ms / 3 of 4 (the first, red, frame was missed) |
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

## Speed

Work to make OpenBase faster for agents (branch `feat/speed`). Every number in this section comes from raw rows committed in [bench/speed/runs](../bench/speed/runs), each row carrying its commit: `main` is main at 0c68d3a6ab39, `branch` is this branch at aa7d881d6a91 (the commits after it add only these rows and docs). Same shared VPS as above (8 cores, 62.8 GiB, other tenants' load), single-node Docker compose, `bench perf`. Runs of main and branch were interleaved (main, branch, main, branch, then main pool, branch pool) so host load fell on both. Cells are p50 / p95 in ms, n = 50 unless noted. Tables: [bench/speed/COMPARISON.md](../bench/speed/COMPARISON.md) (every run, side by side), [bench/speed/RESULTS.md](../bench/speed/RESULTS.md) (branch), [bench/speed/HEADLESS-SHELL.md](../bench/speed/HEADLESS-SHELL.md).

### Against main

| Metric | main, run 1 | branch, run 1 | main, run 2 | branch, run 2 |
| --- | --- | --- | --- | --- |
| cold create, API | 1063 / 1154 | 917 / 1136 | 1115 / 1335 | 1041 / 1177 |
| cold create to first command | 1082 / 1165 | 935 / 1171 | 1138 / 1367 | 1047 / 1189 |
| cold create to first page load | 1201 / 1284 | 1089 / 1312 | 1263 / 1557 | 1224 / 1373 |
| warm, connect to first command | 4.8 / 7.8 | 4.9 / 10.5 | 5.0 / 9.3 | 7.8 / 17.2 |
| gateway added, `Runtime.evaluate` (n 1000) | 0.38 / 1.14 | 0.31 / 1.16 | 0.45 / 1.43 | 0.50 / 1.36 |
| gateway added, `DOM.getDocument` (n 1000) | 0.31 / 1.38 | 0.26 / 0.73 | 0.38 / 0.73 | 0.36 / 1.06 |
| CDP round trip, page (n 500) | 0.9 / 2.7 | 1.1 / 4.0 | 1.0 / 2.8 | 1.3 / 4.1 |
| CDP round trip, 1 MiB reply | 35.8 / 48.2 | 39.8 / 69.8 | 43.8 / 59.4 | 44.0 / 57.0 |
| warm-pool claim to first CDP reply | 46.8 / 69.1 | 46.4 / 79.8 | | |

- **Cold create is faster:** 91-147 ms at p50 (about 8-14%) in both pairs. At p95 the first pair was level (1171 against 1165 ms) and the second was 178 ms faster; with 50 samples per run on a shared host, read p95 as unresolved. The changes: the control plane long-polls the agent's health endpoint (`?wait=1`), which answers the moment Chromium is ready and is asked again at once after a held wait, instead of polling every 150 ms; the agent starts Xvfb before preparing the profile, extensions and certificates instead of after; and the agent's own readiness probes back off from 5 ms instead of ticking every 75 ms.
- Most of what is left is Chromium's own start in a fresh container. Launch-flag experiments moved it inside the noise, so none were kept.
- **Gateway overhead, round trips and warm connect did not measurably change.** The added cost of the gateway and agent hops is 0.3-0.5 ms at p50 on both builds, under the 1 ms target, and the two builds overlap run to run. The relay now sends a CDP message up to 32 KiB as one WebSocket frame with one flush; that does not show at this resolution, so no gain is claimed for it. Every client message still goes through main's decoded-value CDP filter unchanged.
- **Warm-pool claim to CDP ready is 69-80 ms at p95 on both** (46-47 ms at p50) (`OPENBASE_WARM_POOL_SIZE=2`, a create every 3 s so the pool refills; 50 of 50 samples were claims), under the 100 ms target on main already, so no warm-pool code was changed. Sessions that ask for `blockResources` start cold (`cold:block_resources`): the blocker is an extension loaded at launch, which a pooled browser does not have. The CI gate has no threshold for it, since the CI stack runs without a pool.

### Time to first useful page, with resource blocking

`browserSettings.blockResources` (opt-in, see [browser-image.md](browser-image.md#resource-blocking)) blocks images, fonts, media and stylesheets inside Chromium, in the default context and in contexts made with `Target.createBrowserContext`. Two sessions on the branch, default and all four types blocked, load the same page in turn, with `about:blank` between runs (HTTP cache warm in both). Navigate to DOMContentLoaded (DCL) and to load, p50:

| Page | default DCL / load | blocked DCL / load | n |
| --- | --- | --- | --- |
| fixture page (4 stylesheets with web fonts, 30 images, a video) | 280 / 395 | 50 / 85 | 40 |
| en.wikipedia.org article | 314 / 713 | 285 / 486 | 10 |
| developer.mozilla.org HTML docs | 241 / 343 | 323 / 323 | 10 |
| bbc.com/news | 651 / 3282 | 602 / 3142 | 10 |

- Pages that render-block on stylesheets and fonts gain the most: about 5x on the fixture page, about 30% to load on Wikipedia.
- On MDN and BBC the difference is inside the noise of 10 runs on public sites; BBC's load time is dominated by scripts, which blocking does not touch.
- Blocking changes what the page looks like, so it is for reading and extraction, not screenshots.
- The conformance case `blockResources blocks images in every browser context` fails if blocking becomes a no-op, in the default page or in a Playwright `browser.newContext()`.

### Memory and CPU per session

Four sessions at once, measured as in [Memory and scale](#memory-and-scale): idle on `about:blank`, then busy on the heavy fixture page with a script that rewrites rows and scrolls every animation frame. p50 of the four:

| Image | idle MiB | busy MiB | idle CPU | busy CPU (% of one core) |
| --- | --- | --- | --- | --- |
| default (headful Chromium on Xvfb) | 240 | 342 | 0.4% | 129% |
| headless-shell (experimental) | 101 | 216 | 0.2% | 122% |

### The headless-shell image

`images/browser/Dockerfile.headless-shell` uses Debian's `chromium-headless-shell` package, pinned to the same Chromium build and snapshot as the default image (the freshness check fails if they drift), with no Xvfb. Cold create to first command is 554 / 629 ms, about 40-47% less than the default image's 935-1047 ms p50 above, and it uses less than half the memory at idle. **It is not the default and is not shipped:** it passes 31 of 34 suite cases (the default image passes 34/34 on the same commit), and the 3 it fails are all required by the gate:

- `frames.oopif`: no out-of-process frames;
- `render.canvas-webgl`: no WebGL context;
- `stealth.fingerprint`: `navigator.webdriver` is true, the user agent says HeadlessChrome, no plugins, no `window.chrome`.

It loads no extensions and reads no managed policy. So the agent refuses `blockResources` there with exit 64 and a clear error rather than ignore it, and refuses to start at all unless the CDP filter's `file:` guard is present, since the policy that blocks `file:` in the default image does not apply to it.

### Compact page view for agents

The MCP `snapshot` tool takes `compact: true` (experimental, off unless asked for; see [mcp.md](mcp.md)). Token counts of the same loaded page on the branch, counted locally with the o200k_base encoding (`gpt-tokenizer`; no model API), with `maxChars` large enough that nothing is cut:

| Page | raw a11y tree (`Accessibility.getFullAXTree` JSON) | `snapshot` | `snapshot` compact | compact / snapshot |
| --- | --- | --- | --- | --- |
| fixture page | 22,509 | 1,589 | 504 | 0.32 |
| en.wikipedia.org article | 483,505 | 17,763 | 8,375 | 0.47 |
| developer.mozilla.org HTML docs | 105,873 | 6,145 | 2,388 | 0.39 |
| bbc.com/news | 162,483 | 7,614 | 1,704 | 0.22 |

The compact view keeps every interactive element with its ref and all of the page's text, one quoted line per block (paragraph, list item, cell), so page text cannot pass for an element, heading or landmark line. It drops decorative images and wrapper nodes, and link lists past their first 8 (with a count and the ref that expands them). Nothing else is cut: only `maxChars` ends the output early, and then the cut is marked and names the ref to snapshot for the rest. How much the shorter form helps or hurts an agent has not been measured with an agent eval.

### Window size 0 at parse time

CI run 45612396302 failed `stealth.fingerprint` with "outer window size 0". It is a known upstream Chromium race, not readiness. The fixture's inline script reads `outerWidth`/`outerHeight` while the page is parsed, and a page that commits to a fresh renderer process can run that script before Chromium has sent the new renderer its window rectangle (a separate, later IPC). Plain Chromium with no OpenBase in front shows the same. `bench perf --only parsezero` records the rate as `fingerprint.outerZeroAtParse.rate` (30 fresh sessions per run):

| Build | run 1 | run 2 |
| --- | --- | --- |
| main | 15 of 30 | 11 of 30 |
| branch | 12 of 30 | 6 of 30 |

The rate varies a lot run to run and does not separate the two builds. The case now notes a parse-time zero and fails only if the window still has no size after the page has loaded: on the branch it passed 30 of 30 repeats.

### A blank tab made ahead in pooled browsers

Would a blank target created while a sandbox waits in the warm pool make a new tab's first navigation faster? `bench perf --only newtab` (needs a pool: `BENCH_WARM_POOL_SIZE=2`) claims a fresh sandbox from a full pool for every sample (3 s apart, so the pool refills) and rotates three arms claim by claim:

- **now** calls `Target.createTarget` after the claim, as clients do today;
- **pre** creates the target, then idles 2 s before the clock starts, standing in for one made during pool time;
- **initial** uses the page Chromium starts with, which every pooled browser already has.

Every arm idles 2 s before its clock, then attaches, enables `Page` and navigates the fixture page to load. Three runs on main at d6b539a (Chromium 156.0.8078.108), raw rows in [bench/speed/runs/newtab](../bench/speed/runs/newtab). 268 of 270 claims were measured: one claim found the pool empty, and one lost its CDP connection during a host-load burst. Times in ms:

| Arm | n | p25 | p50 | p75 |
| --- | --- | --- | --- | --- |
| now (create the target after the claim) | 89 | 261 | 287 | 352 |
| pre (target made 2 s earlier) | 90 | 224 | 255 | 319 |
| initial (Chromium's first page) | 89 | 224 | 255 | 290 |

p95 is not compared. During run 1 another tenant's load (load average 17) put samples of 2-7 s into every arm, in the same stretch of claims; runs 2 and 3 had none.

- **A target that already exists saves about 32 ms at p50.** pre minus now is -31.8 ms (bootstrap 95% CI -52.8 to -10.1). Paired within each block of three consecutive claims, it is -36.7 ms (CI -49.8 to -22.2). `Target.createTarget` alone takes 23 ms at p50 after a claim.
- **The initial page already gives the same saving.** pre minus initial is 0.0 ms (CI -23.1 to 23.6). Chromium starts every pooled browser on `about:blank`, so a client that attaches to the existing page already uses a target made during pool time. That includes Puppeteer's `browser.pages()`, Playwright's `browser.contexts()[0].pages()[0]` and the bench's own `attachPage`.
- **So no spare target is made.** A second blank target would only help a client that looks for a second existing page. Puppeteer's `newPage()` and Playwright's `newPage()` call `Target.createTarget` themselves (Playwright's `browser.newPage()` makes a new context too), so a spare target would go unused. Handing out a spare in answer to `Target.createTarget` would change CDP behaviour for about 30 ms, so it was not pursued.

## Observability extras

Measured by `TestObserveBench` (`cmd/openbase/observe_bench_integration_test.go`) at commit `b2315d0` on 2026-11-25, on the shared 8-vCPU Xeon Platinum 8280 host that runs CI (other projects' containers running), with `openbase/browser:observe` (Chromium 156) and the test stack's 384 MiB session memory limit. The page is a fixed local mix: one HTML document with 200 paragraphs, 20 stylesheets and 20 scripts, served from the Docker network's gateway. Raw numbers are in the test's JSON output; rerun with:

```sh
OPENBASE_TEST_BROWSER_IMAGE=openbase/browser:dev OPENBASE_OBSERVE_BENCH=/tmp/observe-bench.json \
  go test -count=1 -tags integration -run 'TestObserveBench$' ./cmd/openbase/
```

### Wire-timing overhead

Eight sessions, alternating `wireTiming` off and on so host drift hits both alike. Each loads the page 15 times (navigation to the load event) and sends 100 `Runtime.evaluate` round trips through the gateway; memory is the session container's use afterwards.

| `wireTiming` | load p50 | load p95 | CDP round trip p50 | CDP p95 | container MiB p50 |
| --- | --- | --- | --- | --- | --- |
| off | 171 ms | 276 ms | 0.71 ms | 4.7 ms | 312 |
| on | 181 ms | 890 ms | 0.87 ms | 6.5 ms | 312 |

- Turning it on costs about 10 ms (5%) on a 41-request page load at p50 and 0.16 ms per CDP command, the timer on the relay plus Chromium's resource timing. Memory does not change measurably.
- The load p95 with it on comes from a few slow loads among its 60 on the busy host, and was not separated from host noise in this run. Treat that cell as an upper bound, not a typical cost.
- Off means no timing work: no stream, per-command timer or sampler. Crash reports keep `Inspector.enable` and a 50-name method ring on in every session. `wireTiming` and `statsTimeline` each start the sampler, one `Performance.getMetrics` call per page each second.

### Sessions per GiB

Six sessions open at once on the same page, then each container's memory as `docker stats` reports it (cgroup usage without page cache), with the extras off, then with `wireTiming` and `statsTimeline` on.

| Extras | MiB per session, mean | p50 | max | Sessions per GiB |
| --- | --- | --- | --- | --- |
| off | 224.7 | 226.1 | 227.0 | 4.56 |
| on | 224.6 | 225.5 | 226.6 | 4.56 |

These are whole containers (Chromium, the virtual display and the agent) on a small page, so they read higher than the PSS figures in [Memory and scale](#memory-and-scale), which split shared pages between sessions. Heavier pages need more; the session memory limit (`OPENBASE_SESSION_MEMORY`) caps each one.

## Web Bot Auth

Measured by `TestBotAuthBench` (`cmd/openbase/botauth_bench_integration_test.go`) at commit `7731f70` on 2026-11-26, on the same shared 8-vCPU host (other projects' containers running), with `openbase/browser:botauth` (Chromium 156). Two local sites stand in for the signed host (in the allowlist) and another host (not in it). Each serves a no-store page with 40 no-store subresources, and a no-store page whose 40 subresources are `Cache-Control: max-age=3600`. The sites are plain `http` on IP literals, which the test lets sessions sign with `OPENBASE_BOTAUTH_INSECURE_HTTP`; the pause and signing path is the same as for `https`. Rerun with:

```sh
OPENBASE_TEST_BROWSER_IMAGE=openbase/browser:dev OPENBASE_BOTAUTH_BENCH=/tmp/botauth-bench.json OPENBASE_BOTAUTH_BENCH_ROUNDS=8 \
  go test -count=1 -tags integration -run 'TestBotAuthBench$' ./cmd/openbase/
```

Eight rounds, each opening one session per mode in turn so host drift hits all modes alike. Each session loads each host's page 15 times (navigation to the load event), so every cell is 120 loads. Cache hits count the cacheable subresources that a second load of the cached page did not fetch from the site again, out of 40.

| `botAuth` | signed host p50 | p95 | other host p50 | p95 | cache hits, signed host | cache hits, other host |
| --- | --- | --- | --- | --- | --- | --- |
| off | 176 ms | 271 ms | 174 ms | 214 ms | 40 / 40 | 40 / 40 |
| allowlist (default) | 220 ms | 303 ms | 208 ms | 280 ms | 40 / 40 | 40 / 40 |
| `scope: "all"` | 219 ms | 353 ms | 216 ms | 264 ms | 40 / 40 | 40 / 40 |

- **The HTTP cache is unaffected.** Every mode, host and round had 40 of 40 cache hits. Signed requests carry their signature as request headers only, and the Fetch patterns never pause the cached responses.
- **Signing a page costs about 44 ms on a 41-request load at p50, about 1 ms per request.** Compare the signed host with an allowlist (220 ms) against off (176 ms).
- **Unsigned hosts are not free either: about 34 ms (19%) on a 41-request load.** An allowlist never pauses or signs their requests, yet their loads still slowed from 174 ms to 208 ms. Our reading: once `Fetch.enable` is on, Chromium routes every request through the DevTools interceptor and only then matches the patterns. That is the cost the in-sandbox egress proxy is meant to remove. The test measures it but does not isolate it.
- **`scope: "all"` adds little more on these pages.** Most of the cost is the interception itself, not pausing more hosts. Pages with many third-party requests pay about 1 ms more per request.
- A 3-round run on the same commit gave the same picture: off 179/171 ms, allowlist 252/214 ms, all 229/228 ms (signed/other p50), and 40/40 cache hits everywhere.

## Safe-action overhead

What `safeActions` costs on traffic it does not hold. Each mode runs 2 sessions,
and each session loads a page 15 times (navigation to the load event) and sends
100 GET `fetch()` calls to a `no-store` endpoint from the page. The page links
60 subresources (20 stylesheets, 20 scripts, 20 images), all cacheable
(`max-age=3600`), and the site counts the subresource requests that reach it
after the first load. `hold+urlRule` adds a navigation policy URL rule, so the
navigation policy and the hold share the interceptor. Run on the 8-CPU VPS with
`openbase/browser:safe` at 1ea8bb3 (`OPENBASE_SAFE_BENCH=FILE go test -tags integration -run
TestSafeActionsBench ./cmd/openbase`).

| Mode | load p50 | load p95 | GET fetch p50 | fetch p95 | subresource requests per reload | HTTP cache hit rate |
| --- | --- | --- | --- | --- | --- | --- |
| off | 108 ms | 149 ms | 5.1 ms | 10.8 ms | 0 | 100% |
| hold | 111 ms | 143 ms | 8.3 ms | 16.2 ms | 0 | 100% |
| hold + URL rule | 110 ms | 173 ms | 7.3 ms | 16.4 ms | 0 | 100% |

- Page loads barely move (about 3 ms at p50): only the document request pauses.
  Subresources are not in the Fetch patterns, so they are never paused and the
  HTTP cache serves every one of them on reloads, with the mode on or off.
- A GET `fetch()` pauses and is let through by the agent: about 2-3 ms more at
  p50, one CDP round trip over loopback. No request in the run was held.
- The p95 cells come from a few slow loads on a shared host; read them as upper
  bounds, not typical costs.
- Off attaches nothing: no extra Fetch patterns, no watcher script and no records.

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

## Bandwidth diet

What `browserSettings.diet: "agent"` saves on real pages (core track,
Sprint 1). One cold load per URL per mode, each in a fresh session (2 GiB,
1280x800), diet `off` and `agent` loaded side by side. Each load waits for
the load event (at most 30 s), then 5 s more. Counted: every byte the
session's egress proxy sent to or received from the network, TLS included, as
reported by the agent at the end of the session
(`GET /v1/x/sessions/{id}/bandwidth`). The list is 50 well-known public pages
(`bench/diet/urls.txt`), fetched once per mode per run with no logins, only
where robots.txt allows it. Summary per run:
`bun bench/diet/analyze.ts <rows>`. Reproduce:
`OPENBASE_DIET_BENCH=rows.jsonl OPENBASE_TEST_BROWSER_IMAGE=openbase/browser:dev go test -tags integration -run '^TestDietBench$' -timeout 70m ./cmd/openbase`.

Three runs back to back on host `vps-do-blr1` (8 vCPU, shared), commit
b1f1d80 (first-party hosts connected directly, third-party ad and tracker
hosts refused at CONNECT, other hosts intercepted with an origin connection
that copies Chromium's handshake), image `sha256:75981758141f`. Raw rows
(each has host, commit and image digest):
[run 1](../bench/diet/runs/2026-11-28-vps-do-blr1-g3-run1.jsonl),
[run 2](../bench/diet/runs/2026-11-28-vps-do-blr1-g3-run2.jsonl),
[run 3](../bench/diet/runs/2026-11-28-vps-do-blr1-g3-run3.jsonl).

| | Run 1 | Run 2 | Run 3 |
| --- | --- | --- | --- |
| Loaded in both modes (of those that load without a diet) | 44 of 44 | 42 of 43 | 43 of 43 |
| Aggregate reduction, all pairs | 20.3% | 21.1% | 22.8% |
| Per-URL reduction p25 / median / p75 | 2.0 / 14.5 / 32.2% | 1.6 / 11.9 / 34.0% | 1.7 / 15.4 / 34.5% |
| DOM checks passed | 44/44 | 42/42 | 42/43 |
| Broken by the diet | 0 | 1: microsoft.com (403 on the page itself) | 1: microsoft.com (still loading after 30 s, 20 characters of text) |

- **Breakage is down to 0 or 1 page per run; the saving is lower.** The
  page's own site is no longer intercepted, so nothing on it is cut: its
  fonts, video and large images now load whole. What the diet still saves
  comes from third-party hosts (ads and trackers refused, other sites'
  fonts, media and large images cut). Pages heavy with ads and embedded
  video save 35 to 70%; text pages and pages whose weight is their own
  images save little. The per-URL median is 12 to 15%, against 36% when
  every host was intercepted. G3 stays **partial** on bytes.
- **microsoft.com is the one page that broke, in two runs of three.** Both
  times the page's own document went over a direct connection with
  Chromium's own TLS (nothing on microsoft.com was intercepted). In a
  separate check of three pages one at a time, in both orders, microsoft.com
  answered 403 to sessions without a diet as well, in two of four loads; it
  is the site refusing this host, not something the diet changed.
- Pages that fail in both modes are left out: stackoverflow.com and
  allrecipes.com (Cloudflare challenge), arstechnica.com (403), and pages
  whose session without a diet ended early (apnews, cnn, target).
- Saved bytes (`diet.abortedBytes`) are upstream bytes the diet kept from
  being fetched (a lower bound), not the declared sizes of cut responses.
- Through a real upstream proxy (5 URLs x 2 modes), the session's
  `proxyBytes` equals `egressBytes` and is 0.999 to 1.002 of what the proxy
  itself carried.
- The HTTP cache stays on with the diet: `TestDiet` loads a page twice and
  checks the origin saw no second request for cacheable files.
- Earlier runs intercepted every host but challenge pages. At 17bde88
  ([run 1](../bench/diet/runs/2026-11-28-vps-do-blr1-run1.jsonl),
  [run 2](../bench/diet/runs/2026-11-28-vps-do-blr1-run2.jsonl),
  [run 3](../bench/diet/runs/2026-11-28-vps-do-blr1-run3.jsonl)) they saved
  46.3 to 48.4% in aggregate, median 36.0 to 36.5%, with 2 to 4 pages broken
  per run (microsoft.com, economist.com and ikea.com challenged, nytimes.com
  short of text). At 226b5b6
  ([rows](../bench/diet/runs/2026-11-27-vps-do-blr1.jsonl)): 47.1%, median
  34.9%, 5 of 46 broken.

## Warm claim at core Sprint 2

Sprint 2's gate is a warm claim under 200 ms. Measured on 2026-11-28 on commit 57b9149 (clean tree, recorded
in each row), the shared VPS described above, image `openbase/browser:core-s2`, single-node Docker, a warm
pool of 2, 384 MiB per session. 50 sequential sessions, 3 s apart so the pool is full at every create
(`OPENBASE_BENCH_GAP_MS=3000`); raw rows in [bench/core/runs/warm-claim.jsonl](../bench/core/runs/warm-claim.jsonl).

| ms | p50 | p95 | max |
| --- | --- | --- | --- |
| create (`POST /v1/sessions` returns RUNNING) | 57.4 | 84.9 | 106.4 |
| first CDP (create, dial through the gateway, one `Browser.getVersion`) | 65.5 | 97.8 | 124.3 |

The under-200 ms figure assumes the pool is not empty when the create arrives. Back to back, with no gap, the
same 50 creates on commit 2731376 drain the pool, and with no pool (the default: `OPENBASE_WARM_POOL_SIZE`
unset) every create starts a container. Rows: [burst, pool of 2](../bench/core/runs/warm-claim-burst-pool2.jsonl),
[burst, no pool](../bench/core/runs/warm-claim-burst-nopool.jsonl).

| ms, p50 / p95 / max | create | first CDP | creates over 500 ms |
| --- | --- | --- | --- |
| Pool of 2, 3 s apart (above) | 57 / 85 / 106 | 66 / 98 / 124 | 0 of 50 |
| Pool of 2, back to back | 37 / 1342 / 1363 | 44 / 1363 / 1396 | 16 of 50 |
| No pool (default), back to back | 915 / 996 / 1080 | 935 / 1030 / 1088 | 50 of 50 |

So a warm claim is under 200 ms only while the pool holds a sandbox: a client creating faster than the pool
refills (about one every 1 to 1.4 s per slot here) gets a cold start, about 0.9 to 1.4 s, for the excess.

```sh
make image BROWSER_IMAGE=openbase/browser:core-s2
OPENBASE_TEST_BROWSER_IMAGE=openbase/browser:core-s2 OPENBASE_BENCH=docker-warm OPENBASE_BENCH_N=50   OPENBASE_BENCH_GAP_MS=3000 OPENBASE_BENCH_OUT=bench/core/runs/warm-claim.jsonl   go test -tags integration -run '^TestBenchmark$' -v ./cmd/openbase
```

## Stealth

Measured by `bench/stealth/run.ts` on 4 December 2026 on the same shared 8-vCPU host (load average 30 to 300 during the runs), comparing two stacks side by side: **before** runs the browser image built from main at `fe30804`, **after** the image built from the change that made a stealth session one coherent Chrome on Windows. The two arms take turns (each round, and each site, alternates which goes first), so both see the same network and host load. Sessions left directly from the host's data-centre address in India (no upstream proxy), and the bench set no locale or time zone, so the after arm took them from its [exit lookup](stealth.md#exit-lookup). Rerun with:

```sh
cd bench && bun install
scripts/stack.sh up                       # once per image, each under its own BENCH_TAG
BENCH_ARMS="before=.state/<before tag>/env,after=.state/<after tag>/env" node stealth/run.ts all
BENCH_SITES=stealth/openbase-only.txt BENCH_ROUNDS=2 BENCH_ARMS=... node stealth/run.ts sites
```

With one stack, set `STATE_ENV=.state/$BENCH_TAG/env` instead of `BENCH_ARMS`. `BENCH_MODES` picks the stealth modes (default `off,on`), `BENCH_ROUNDS` repeats each part, `BENCH_LOCALE` and `BENCH_TIMEZONE` give every session a profile locale and time zone, and `BENCH_PROXY` or `BENCH_EXIT` leave through a proxy or a [home exit](home-exit.md). The script needs Node 22.18 or later; Playwright's CDP connection does not work under Bun. Each detector page's text is saved next to the rows in `bench/stealth/runs/<time>/`.

### Fingerprint

One session per arm and mode reads the signals on example.com (the page, a dedicated worker and a same-origin iframe), then loads bot.sannysoft.com and CreepJS.

| Signal | before off | before on | after off | after on |
|---|---|---|---|---|
| navigator.webdriver is false | pass | pass | pass | pass |
| user agent has no HeadlessChrome | pass | pass | pass | pass |
| Client Hints brand is Google Chrome | fail | pass | fail | pass |
| navigator.platform matches the user agent's OS | pass | pass | pass | pass |
| plugins and mimeTypes present | pass | pass | pass | pass |
| window.chrome present | pass | pass | pass | pass |
| Notification matches permissions.query | pass | pass | pass | pass |
| WebGL renderer is not SwiftShader | fail | fail | fail | pass |
| worker matches the page (platform, UA, cores, GPU) | pass | fail | pass | pass |
| iframe matches the page (platform, UA, cores, GPU) | pass | pass | pass | pass |
| cores and memory plausible for a desktop | pass | pass | pass | pass |
| screen is a desktop screen holding the window | fail | pass | fail | pass |
| window inside the screen | fail | pass | fail | pass |
| languages match the locale | pass | pass | pass | pass |
| time zone is not UTC | fail | fail | fail | pass |
| Windows core fonts present (Arial, Times New Roman, Courier New) | pass | pass | pass | pass |
| no Linux-only fonts by name | fail | fail | fail | pass |
| speech voices present | fail | fail | fail | pass |
| no CDP console serialisation (Runtime.enable) | fail | fail | fail | pass |
| bot.sannysoft.com rows failed or warned | 1 | 1 | 1 | 0 |
| CreepJS "like headless" | 50% | 44% | 50% | 31% |
| CreepJS worker GPU | ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver) | ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver) | ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver) | ANGLE (Intel, Intel(R) UHD Graphics 620 (0x00003EA0) Direct3D11 vs_5_0 ps_5_0, D3D11) |
| CreepJS worker user agent | X11; Linux x86_64 | X11; Linux x86_64 | X11; Linux x86_64 | Windows NT 10.0; Win64; x64 |

- **Without stealth nothing changed:** the two off columns agree on every row.
- The worker's and iframe's platform, user agent, cores and GPU now match the page. Before, a worker reported Linux and the SwiftShader GPU.
- The time zone and locale came from the exit lookup (the address is in India). Before, a stealth session with no time zone given ran in UTC.
- `deviceMemory` is the host's own value, capped by Chrome at 32; it is not changed.
- The sannysoft row before fails is the WebGL renderer.

### Detectors

Public bot-detection and consistency pages, stealth on, two rounds per arm. Each cell lists both rounds.

| Detector | before on | after on |
|---|---|---|
| rebrowser-bot-detector | runtimeEnableLeak, platformMismatch, headless, workerConsistency; runtimeEnableLeak, platformMismatch, headless, workerConsistency | platformMismatch; platformMismatch |
| deviceandbrowserinfo.com are_you_a_bot | bot: isAutomatedWithCDP, isAutomatedWithCDPInWebWorker, hasInconsistentWorkerValues, hasSuspiciousWeakSignals; bot: isAutomatedWithCDP, isAutomatedWithCDPInWebWorker, hasInconsistentWorkerValues, hasSuspiciousWeakSignals | pass; pass |
| BrowserScan bot detection | pass; pass | pass; pass |
| Pixelscan fingerprint check | fingerprint: Collecting Data…; bot: No automated behavior detected; fingerprint: Collecting Data…; bot: No automated behavior detected | fingerprint: Collecting Data…; bot: No automated behavior detected; fingerprint: Collecting Data…; bot: No automated behavior detected |
| Fingerprint bot demo | Browser Tampering, Developer Tools, Virtual Machine; no verdict in 60 s | Browser Tampering, Virtual Machine; Browser Tampering, Virtual Machine |

- **rebrowser** still reports `platformMismatch`. It comes from the CSS system colour `ActiveText`, which Chromium on Linux renders in a different colour from Windows. The stealth identity does not change rendered pixels or CSS colours ([stealth](stealth.md)).
- **Fingerprint's demo** still reports Browser Tampering and Virtual Machine. Its Developer Tools signal is gone (it gave no verdict within 60 s in one before round). The demo does not say what either signal rests on.
- **deviceandbrowserinfo** passes after. In the earlier run (the after image without its page `navigator.platform` fix) it still found `hasInconsistentWorkerValues`: a new tab's `navigator.platform` had reverted to Linux after a cross-site navigation, which the identity script now covers.
- **Pixelscan** finished its fingerprint check in neither arm within the bench's 60 s here. In the earlier interleaved run, it reported "Masking detected" and an "inconsistent" fingerprint for the after arm in both rounds, and no verdict for the before arm; it does not say what it found masked. It also reports the data-centre address as a proxy.

### Pages that refused only OpenBase

Pages reported as refusing OpenBase sessions and not a desktop Chrome (`bench/stealth/openbase-only.txt`), two rounds per arm and mode.

| Site | before off | before on | after off | after on |
|---|---|---|---|---|
| classes.berkeley.edu | blocked (403), blocked (403) | ok (200), ok (200) | blocked (403), blocked (403) | ok (200), ok (200) |
| www.bestbuy.com/site/store-locator | error (500), error (500) | error (500), error (500) | error (500), error (500) | error (500), error (500) |
| www.akc.org | blocked (403), blocked (403) | blocked (403), blocked (403) | blocked (403), blocked (403) | blocked (403), blocked (403) |

- **classes.berkeley.edu** answers 403 to Chrome on Linux and the page to Chrome on Windows. Both stealth arms load it.
- **Best Buy's store locator** comes back as Best Buy's own error page with status 500 in every arm and mode, and the page logs itself as `pagetype=error,500`. The HTTP/2 error in its network log is the edge resetting the page's `POST /gateway/graphql` with `RST_STREAM INTERNAL_ERROR`. From the same host, `curl` gets that reset on every Best Buy page, the home page included, while the browser loads the home page (see Real sites). The browser's identity does not change the outcome; it was not measured from another address.
- **akc.org** answers 403 to every arm and mode, and to `curl` from the same host.

### Parity with an ordinary Chromium

Measured on 1 January 2027 with Chrome for Testing 159, on commit `69228e2`
(before) and with the change that added the test (after).
`TestStealthParityWithOrdinaryChromium` loads one page twice: in the browser
started by hand, with no DevTools, and in a stealth session with a CDP client
that has the Runtime domain on, as Playwright and Puppeteer do. The page logs
seven kinds of value in six ways through seven console methods and records
which of its own functions run, compares the time of `console.table` with
`console.log`, and installs a service worker that reports its identity.

| | before | after |
|---|---|---|
| Answers that differ from the ordinary browser, of 296 | 44 | 0 |
| A service worker installs | never | yes, with the page's identity |
| `console.table` ten times slower than `console.log` | yes | no |

- **Service workers** never finished installing in a stealth session, so
  sites that wait for one could hang.
- **One difference is allowed for** in the test: when a `%s` conversion throws
  out of a console call, the page's `Error.prepareStackTrace` runs early
  ([stealth](stealth.md#what-a-site-sees)).
- The detector and site results on this page are from December and were not
  measured again with this change.

```sh
OPENBASE_TEST_CHROMIUM=/path/to/chrome go test -run Parity -v ./internal/agent
```

### Real sites

Thirty public retail, airline, hotel and bank sign-in pages (`bench/stealth/sites.txt`), one load per arm in a fresh stealth session. Nothing is submitted. After each load the script asks `GET /v1/x/sessions/{id}/challenges`, which checks any session's pages on demand. A load is a **challenge** when that finds an interstitial or a puzzle, **blocked** when the status is 403 or 429 or the title reads like a block page, **ok+widget** when the page loaded with a CAPTCHA widget on it, and **ok** otherwise.

| Outcome | before on | after on |
|---|---|---|
| ok | 18 | 21 |
| ok+widget | 2 | 1 |
| challenge | 3 | 3 |
| blocked | 7 | 5 |
| error | 0 | 0 |

| Site | before on | after on |
|---|---|---|
| www.amazon.com | ok (202) | ok (202) |
| www.walmart.com | ok+widget (200) | ok (200) |
| www.target.com | ok+widget (200) | ok+widget (200) |
| www.bestbuy.com | ok (200) | ok (200) |
| www.homedepot.com | ok (200) | ok (200) |
| www.lowes.com | ok (200) | ok (200) |
| www.costco.com | ok (200) | ok (200) |
| www.macys.com | blocked (200) | blocked (200) |
| www.kohls.com | blocked (200) | ok (200) |
| www.nike.com | blocked (403) | blocked (403) |
| www.ebay.com | ok (200) | ok (200) |
| www.etsy.com | challenge (403) | challenge (403) |
| www.united.com | ok (200) | ok (200) |
| www.delta.com | ok (200) | ok (200) |
| www.aa.com | blocked (200) | ok (200) |
| www.southwest.com | ok (200) | ok (200) |
| www.ryanair.com | ok (200) | ok (200) |
| www.lufthansa.com | blocked (403) | blocked (403) |
| www.booking.com | ok (202) | ok (202) |
| www.expedia.com | challenge (429) | challenge (429) |
| www.marriott.com | blocked (403) | blocked (403) |
| www.hilton.com | blocked (403) | blocked (403) |
| www.airbnb.com | ok (200) | ok (200) |
| www.hotels.com | challenge (429) | challenge (429) |
| secure.chase.com/web/auth/dashboard | ok (200) | ok (200) |
| www.bankofamerica.com | ok (200) | ok (200) |
| connect.secure.wellsfargo.com/auth/login/present | ok (200) | ok (200) |
| verified.capitalone.com/auth/signin | ok (200) | ok (200) |
| online.citi.com/US/login.do | ok (200) | ok (200) |
| www.americanexpress.com/en-us/account/login | ok (200) | ok (200) |

- **Single loads vary between runs.** In an earlier full run of both arms (the after image without its page `navigator.platform` fix), the totals were 21 ok and 6 blocked before, 20 ok, 1 ok+widget and 6 blocked after; there eBay loaded before and was blocked after, aa.com the reverse, and Kohl's loaded in both. A repeat of eBay, Walmart and aa.com, three rounds per arm, gave eBay blocked once and loaded twice in both arms and Walmart the same in both. aa.com loaded in four of five after loads and one of five before loads across these runs: the one difference that held up, on few loads.
- **The address still decides most outcomes.** Macy's, Nike, Lufthansa, Marriott and Hilton refuse both arms from this data-centre address and loaded through a home exit (below); Etsy, Expedia and Hotels.com answer with challenges and rate limits in both arms.

### Real sites from a home exit (2 December 2026)

Measured at commit `534a7e5` with a context locale `en-US` and time zone `Asia/Kolkata`: the same sessions, leaving from the server's data-centre address and from a [home exit](home-exit.md) on a home connection (`BENCH_EXIT=home`). Stealth on and off gave the same outcome on every site in both runs; the table shows stealth on.

| Outcome | Data-centre address | Home exit |
|---|---|---|
| ok | 18 | **26** |
| ok+widget | 2 | 1 |
| challenge | 3 | 1 |
| blocked | 7 | **2** |

| Site | Data-centre address | Home exit |
|---|---|---|
| www.amazon.com | ok (202) | ok (202) |
| www.walmart.com | ok+widget (200) | ok (200) |
| www.target.com | ok+widget (200) | ok+widget (200) |
| www.bestbuy.com | ok (200) | ok (200) |
| www.homedepot.com | ok (200) | ok (200) |
| www.lowes.com | ok (200) | ok (200) |
| www.costco.com | ok (200) | ok (200) |
| www.macys.com | blocked (200) | **ok (200)** |
| www.kohls.com | blocked (200) | **ok (200)** |
| www.nike.com | blocked (403) | **ok (200)** |
| www.ebay.com | ok (200) | ok (200) |
| www.etsy.com | challenge (403) | challenge (403) |
| www.united.com | ok (200) | ok (200) |
| www.delta.com | ok (200) | ok (200) |
| www.aa.com | blocked (200) | **ok (200)** |
| www.southwest.com | ok (200) | ok (200) |
| www.ryanair.com | ok (200) | ok (200) |
| www.lufthansa.com | blocked (403) | **ok (200)** |
| www.booking.com | ok (202) | ok (202) |
| www.expedia.com | challenge (429) | blocked (429) |
| www.marriott.com | blocked (200) | **ok (200)** |
| www.hilton.com | blocked (403) | **ok (200)** |
| www.airbnb.com | ok (200) | ok (200) |
| www.hotels.com | challenge (429) | blocked (429) |
| secure.chase.com | ok (200) | ok (200) |
| www.bankofamerica.com | ok (200) | ok (200) |
| connect.secure.wellsfargo.com | ok (200) | ok (200) |
| verified.capitalone.com | ok (200) | ok (200) |
| online.citi.com | ok (200) | ok (200) |
| www.americanexpress.com | ok (200) | ok (200) |

- **The address decides most outcomes, and a home exit fixes it.** Every site that blocked the data-centre address loaded through the home exit. The two still refused are Expedia and Hotels.com, one company, answering with 429 rate limits.
- **The browser's identity decides the rest.** Some sites refuse Chrome on Linux from a server and let the same browser in as Windows (classes.berkeley.edu answers 403 for the Linux user agent and the page for Windows, with the same TLS and headers). Stealth sessions present as Chrome on Windows for that reason ([stealth](stealth.md)).

## Reproduce

```sh
cd bench && bun install
scripts/stack.sh up                      # OpenBase plus the fixture server, under BENCH_TAG
set -a; . .state/$BENCH_TAG/env; set +a
bunx tsx src/cli.ts suite --provider openbase --out .results/run/suite-openbase.jsonl
bunx tsx src/cli.ts perf  --provider openbase --out .results/run/perf-openbase.jsonl
bunx tsx src/cli.ts report --results .results/run --out RESULTS.md
scripts/stack.sh down
```

Use `--provider local` for the baseline. Agent runs: see [tasks.md](tasks.md); always pass `--budget-usd`.

## CI gate

The `bench` job in `.github/workflows/ci.yml` starts a stack, runs the light subset of the suite (30 cases, one retry each) and a quick perf pass, then runs `gate` against `bench/thresholds.json`. A required case fails the job only if both attempts failed and the case is not listed in `knownFailing`. The gate also fails when a required case was skipped on every attempt, when a gated perf metric is missing, recorded errors or comes from a phase that crashed, and when a p95 rests on fewer than 20 samples (p99: 100); the command's exit code is the verdict. Perf ceilings are p95 values well above the numbers above, to catch large regressions rather than noise on shared runners.

## Modal

OpenBase sessions on the Modal runtime ([runtimes/modal.md](runtimes/modal.md)), against the local Docker
runtime on the same control plane. The harness is `cmd/openbase/bench_integration_test.go` (`TestBenchmark`).
Each run appends JSON lines in the format of `bench/speed/runs`: an env row with the commit (and whether the
tree was dirty), the image, the resolver's nameservers and the CPU and memory per session, then one row per
metric with every sample. The rows behind this section are committed in
[`bench/modal/runs`](../bench/modal/runs), and `bun bench/modal/tables.ts` prints the tables below from them
(it refuses rows measured from uncommitted code).

```sh
# Modal: needs a Modal token and an image from `openbase modal image`
OPENBASE_BENCH=modal OPENBASE_TEST_MODAL_IMAGE=openbase-browser:v... OPENBASE_TEST_MODAL_INBOUND=<this host>/32 \
  OPENBASE_TEST_MODAL_CONCURRENCY=100 OPENBASE_BENCH_N=30 OPENBASE_BENCH_CASES=seq,restore,fork,burst \
  OPENBASE_BENCH_OUT=bench/modal/runs/modal-host-dns.jsonl \
  go test -tags integration -run '^TestBenchmark$' -v -timeout 40m ./cmd/openbase
# Docker, without and with a warm pool of 2, at Modal's 2 GiB per session
OPENBASE_BENCH=docker OPENBASE_TEST_SESSION_MEMORY=2g OPENBASE_BENCH_N=30 OPENBASE_BENCH_OUT=bench/modal/runs/docker.jsonl \
  go test -tags integration -run '^TestBenchmark$' -v ./cmd/openbase
OPENBASE_BENCH=docker-warm OPENBASE_TEST_SESSION_MEMORY=2g OPENBASE_BENCH_N=30 OPENBASE_BENCH_OUT=bench/modal/runs/docker-warm.jsonl \
  go test -tags integration -run '^TestBenchmark$' -v ./cmd/openbase
bun bench/modal/tables.ts
```

Setup:

- Control plane and client: the same shared VPS as above (Xeon Platinum 8280, 8 cores, 62 GiB, load
  average 7 to 15 during the runs), Go 1.27, measured on 2026-11-26 on branch `feat/modal`, Modal rows from
  commit `03641c1273d4` and Docker rows from `f778673e83b6`, which only adds the session-memory override
  the Docker runs use (clean tree; each row records it). Both commits predate this branch's rebase onto
  main at `91f802b` (the observe track, which also changes the agent), and the rows were not re-measured
  after it; the pre-rebase commits stay in pull request #20's history.
- Modal: workspace environment `main`, Modal picks the region (no region pinning), image
  `openbase-browser:ve8ff19cd5a78a34db137` (Chromium plus the agent), 2 CPUs and 2 GiB per session (the
  OpenBase defaults). Every session is a new sandbox; Modal has no warm pool in OpenBase.
- Docker: `openbase/browser:modal` built by `make image`, 2 CPUs and 2 GiB per session like Modal
  (`OPENBASE_TEST_SESSION_MEMORY=2g`; the integration tests otherwise use 384 MiB), no warm pool for
  "docker" and `OPENBASE_WARM_POOL_SIZE=2` for "docker-warm".
- **create** is `POST /v1/sessions` until it returns (the session is RUNNING). **first CDP** is create plus
  a WebSocket dial through the gateway and one `Browser.getVersion` answer, timed from the same start.
- Name lookups: each Modal sandbox has a new tunnel hostname, so every first CDP needs a DNS lookup nobody has
  cached. The VPS's systemd-resolved (127.0.0.53) answers lookups for new names one at a time: 30 parallel
  lookups took 6.6 s through it and 0.33 s straight to 1.1.1.1. The rows marked "direct DNS (best case: fast
  parallel resolver)" ran with `/etc/resolv.conf` pointed at 1.1.1.1 and 8.8.8.8 for the test process only (a
  private mount namespace); the "host resolver" rows are the same workload through the host's resolver. Each
  table shows both.

### Create and first CDP, sequential (seconds)

| runtime | samples | create p50 | p95 | p99 | first CDP p50 | p95 | p99 | errors |
|---|---|---|---|---|---|---|---|---|
| Modal, direct DNS (best case: fast parallel resolver) | 30 | 2.15 | 2.94 | 3.13 | 3.31 | 4.11 | 4.19 | 0 |
| Modal, host resolver | 30 | 4.73 | 5.73 | 6.80 | 6.38 | 7.66 | 7.76 | 0 |
| Docker, no pool | 30 | 0.85 | 0.97 | 1.09 | 0.88 | 0.97 | 1.10 | 0 |
| Docker, warm pool of 2 | 30 | 0.04 | 1.24 | 1.28 | 0.04 | 1.25 | 1.29 | 0 |

- **Cold vs warm on Modal.** OpenBase keeps no running sandboxes, so every Modal session is a cold sandbox
  start; what can be warm is the image on Modal's workers. These runs used an image Modal had already
  cached. An earlier, uncommitted run with a freshly built image (no worker had it) took 3.0 s for its first
  create and then matched the cached image; that run is not in the committed rows.
- **Modal against Docker, both at 2 CPUs and 2 GiB per session.** Create p50 is 2.15 s on Modal with direct
  DNS (best case: fast parallel resolver) and 4.73 s through the host resolver, against 0.85 s for a local
  Docker container without a pool. First CDP p50 is 3.31 s (best case: fast parallel resolver) and 6.38 s (host
  resolver) against 0.88 s: Modal adds about 1.2 s after create (TLS through Modal's tunnel, against a local
  socket). Docker's warm pool claims in 40 ms, but a pool of 2 refills more slowly than back-to-back creates
  arrive: 10 of the 30 warm samples found it empty and took a cold start.
- The host-resolver row is the same workload with the slow resolver; about 2.5 s of its create time is the
  control plane's own lookups for the new sandbox's tunnel.

### Burst of 90

90 creates released at once, each followed by a first CDP (Modal, `OPENBASE_DEFAULT_CONCURRENCY=100`).

| run | ok | create p50 | p95 | first CDP p50 | p95 | p99 | wall |
|---|---|---|---|---|---|---|---|
| Modal, direct DNS (best case: fast parallel resolver) | 90/90 | 2.81 | 3.77 | 3.89 | 4.82 | 5.43 | 6.5 s |
| Modal, host resolver | 90/90 | 11.97 | 12.24 | 22.14 | 22.79 | 24.00 | 35.5 s |

Before the fix below, a first burst run through the host resolver (not in the committed rows) lost 88 of 90
first CDPs with `502 Session agent unavailable`: the gateway gave the
agent handshake 5 s, and the queued name lookups alone took longer. The gateway now allows 20 s for an agent
reached over TLS (a remote runtime's tunnel) and keeps 5 s for local agents, and logs why a dial failed. With
that, the same burst through the slow host resolver completes 90/90 in 35.5 s, and with direct DNS (best case:
fast parallel resolver) all 90 sessions answer CDP within 6.5 s of the first request.

### Checkpoint, restore and fork (experimental)

The checkpoint is a Modal memory snapshot of a running session ([runtimes/modal.md](runtimes/modal.md#experimental-checkpoint-and-fork)).

| what | samples | direct DNS (best case: fast parallel resolver) | host resolver |
|---|---|---|---|
| checkpoint a running session | 1 | 5.51 s | 7.85 s |
| restore one fork (fork with count 1), create | 10 | p50 2.22 s, p95 2.26 s | p50 6.21 s, p95 6.63 s |
| restore one fork, first CDP | 10 | p50 3.31 s, p95 3.38 s | p50 7.57 s, p95 8.28 s |
| fresh session for comparison (seq above), create / first CDP | 30 | p50 2.15 s / 3.31 s | p50 4.73 s / 6.38 s |
| fork 20 from one checkpoint | 20 | 20/20 RUNNING, response 2.53 s, all 20 answering CDP by 3.67 s (p50 3.62 s) | 20/20 RUNNING, response 12.12 s, all 20 answering CDP by 16.27 s (p50 15.78 s) |

A memory restore starts a session in about the same time as a fresh one (p50 2.22 s against 2.15 s with direct
DNS, best case: fast parallel resolver; 6.21 s against 4.73 s through the host resolver), but the restored
browser already has the source's pages, cookies and page state; a fresh session would have to rebuild those.

### Cost

At Modal's list prices for sandboxes (\$0.0000131 per CPU-second, \$0.00000222 per GiB-second), the default
2 CPUs and 2 GiB cost **\$0.110 per session-hour** (\$0.094 CPU, \$0.016 memory), billed per second while the
sandbox runs. Modal bills the requested CPU as a floor and higher use on top, so a busy page can cost more.
The runs behind the first measurement of this page, about 430 sandboxes of a few seconds to a minute each,
came to \$0.65 on Modal's billing report for the `openbase-bench` app. The committed re-run, with one
discarded run (measured while the tree was being edited) and one interrupted start, came to \$0.57.

## Kubernetes

Measured on the kind reference cluster (`scripts/k8s-reference-cluster.sh`,
see [kubernetes.md](kubernetes.md#reference-cluster)): one control-plane and one
worker node in Docker on a shared 8-core, 62 GB VPS that was also running other
tenants' containers, so absolute numbers are noisy; compare rows, not machines.
Chart installed from `deploy/helm/openbase` with `kind-values.yaml`, two
control-plane replicas, Postgres in the cluster, kind v0.33.0, Kubernetes 1.37.

```sh
scripts/k8s-scale.sh latency   # cold vs warm, runc and gVisor
scripts/k8s-scale.sh load      # concurrency ramp
scripts/k8s-scale.sh chaos     # failure injection
```

Results land as Markdown tables in `$OPENBASE_SCALE_OUT`.

### Create latency, cold vs warm

`POST /v1/sessions` until the session is RUNNING, 20 sequential creates per
row, warm pool of 2. "cold" bypasses the pool; "warm" claims from it. Before
each warm sample the script waits until the pool is full again, so the warm
rows are the latency of a claim from a full pool with no concurrency; the
load tables below show what happens when clients outrun the pool.

| runtime | path | samples | p50 ms | p95 ms | p99 ms | max ms | errors |
|---|---|---|---|---|---|---|---|
| runc | cold (cold=20) | 20 | 1594 | 1882 | 2058 | 2058 | 0 |
| runc | warm (warm=20) | 20 | 58 | 493 | 586 | 586 | 0 |
| gvisor | cold (cold=20) | 20 | 3075 | 5696 | 6933 | 6933 | 0 |
| gvisor | warm (cold:claim_failed=1, warm=19) | 20 | 74 | 126 | 9712 | 9712 | 0 |

- A warm claim is a relabel of an already-running Pod, so its cost does not
  depend on the runtime: p50 58 ms (runc) and 74 ms (gVisor).
- gVisor roughly doubles a cold start (p50 3.1 s against 1.6 s), which is why
  the chart pairs it with a warm pool and defaults to gVisor: warm p95 is
  126 ms, well under the 1.5 s target.
- The one gVisor `cold:claim_failed` (and the 9.7 s p99) was a runc Pod left in
  the pool by the previous install; the admission policy rightly refused to
  relabel it. Pooled browsers now carry a settings fingerprint and are retired,
  never claimed, after such a change.

### Load

A ramp of concurrent clients, each looping create, hold 5 s, delete, for 60 s
per step, with a warm pool of 2 and two replicas. The ramp stops at the first
step whose error rate exceeds 1% (`LOAD_MAX_ERROR_PCT`), or when the run has
used 70% of the host's available memory or MemAvailable falls under 4 GB. A
p95 create time over 5 s (`LOAD_MAX_P95_MS`) is recorded as the saturation
point. "host CPU busy" is the whole host's CPU over the step, from
`/proc/stat`; the reference host is a shared 8-vCPU, 64 GB machine that also
runs other projects' containers, so absolute numbers are noisy.

**runc**

| concurrency | creates | creates/s | p50 ms | p95 ms | p99 ms | errors | error rate | warm share | min MemAvailable MB | host CPU busy | max Pending Pods |
|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 12 | 0.20 | 72 | 135 | 135 | 0 | 0.0% | 100% | 14160 | 36% | 1 |
| 2 | 22 | 0.37 | 91 | 1227 | 1230 | 0 | 0.0% | 100% | 13996 | 62% | 2 |
| 4 | 33 | 0.55 | 1593 | 6648 | 6797 | 0 | 0.0% | 64% | 13787 | 61% | 3 |
| 8 | 57 | 0.95 | 2646 | 7426 | 8617 | 0 | 0.0% | 33% | 13123 | 73% | 4 |
| 16 | 65 | 1.08 | 10700 | 15950 | 17294 | 0 | 0.0% | 14% | 11378 | 96% | 7 |
| 24 | 78 | 1.27 | 13944 | 18014 | 20497 | 2 | 2.6% | 13% | 7725 | 99% | 6 |

Saturation: p95 create latency passed 5000 ms at concurrency 4

**gVisor** (ramp to 16)

| concurrency | creates | creates/s | p50 ms | p95 ms | p99 ms | errors | error rate | warm share | min MemAvailable MB | host CPU busy | max Pending Pods |
|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | 0 | 0.00 | - | - | - | 0 | - | - | 9449 | 38% | 2 |
| 2 | 21 | 0.35 | 105 | 4967 | 9430 | 0 | 0.0% | 90% | 13418 | 73% | 2 |
| 4 | 14 | 0.23 | 15577 | 29093 | 29093 | 0 | 0.0% | 43% | 12382 | 94% | 4 |
| 8 | 15 | 0.25 | 31418 | 34869 | 34869 | 0 | 0.0% | 13% | 10648 | 95% | 5 |
| 16 | 17 | 0.03 | 309 | 3336 | 3336 | 15 | 88.2% | 100% | 7961 | 96% | 9 |

Where it saturates, and why:

- **runc: CPU.** p95 passes 5 s at 4 clients, as soon as the pool of 2 is
  outrun (warm share 64%) and cold Chromium starts queue. Throughput levels
  off at about 1.1-1.3 creates/s while host CPU climbs from 61% to 96-99%.
  At 24 clients 2 of 78 creates (2.6%) failed at the connection level
  (no HTTP status after about 1 s) with the host at 99% CPU, ending the
  ramp. Memory was not the limit: MemAvailable was still 7.7 GB at 24
  clients, against the 4 GB stop line.
- **gVisor: CPU, earlier.** gVisor starts cost about twice runc's CPU, so the
  host was at 94% CPU with 4 clients; p95 passed 5 s at 2-4 clients, and at
  16 clients 15 of 17 creates hit the 60 s start timeout (503) while only the
  two warm claims succeeded. Pending Pods stayed in single digits, so the
  scheduler was not the bottleneck: Pods were placed but could not start in
  time. The first step's single client saw no create finish within the
  step: its first start ran while the fresh install was still filling the
  pool on a host already 38% busy from other workloads.
- The warm pool decides the low end: while the pool keeps up, creates take
  about 100 ms on either runtime. Size `sessions.warmPool` (or use `ratio`)
  for the expected burst, and size session nodes by CPU, not memory: with 16
  concurrent runc sessions MemAvailable fell by only about 2.8 GB, while each
  cold start keeps a core busy for seconds (longer under gVisor).
- No run left Pods, Secrets or pool rows behind.

### Chaos

Two replicas (lease 5 s), runc, warm pool of 2: `scripts/k8s-scale.sh chaos`.
"measured" rows are times; "ok" rows are checks that passed.

| case | result | detail |
|---|---|---|
| replica killed: session adopted after | measured | 5045 ms (lease 5s) |
| replica killed: adopted only once the lease lapsed | ok | yes |
| replica killed: session still RUNNING | ok | RUNNING |
| replica killed: CDP debug answers | ok | yes |
| replica killed: released -> COMPLETED | ok | COMPLETED |
| session Pod deleted: ended after | measured | 180 ms |
| session Pod deleted -> ERROR session_lost | ok | ERROR session_lost |
| pool drained: every create succeeded | ok | 0 |
| pool drained: 1..pool warm claims | ok | yes |
| pool drained: the rest started cold:pool_empty | ok | 3 |
| pool drained: refilled after | measured | 627 ms |
| partition: API refuses creates | ok | yes |
| partition healed: API answers after | measured | 2885 ms |
| partition healed: session owned again after | measured | 3150 ms |
| partition healed: creates work | ok | 201 |
| partition: keepAlive session survived | ok | RUNNING |
| partition: CDP debug answers | ok | yes |
| node restarted: API ready after | measured | 140999 ms |
| node restarted: lost session ended after | measured | 141046 ms |
| node restarted: session -> ERROR session_lost | ok | ERROR session_lost |
| node restarted: pool refilled after | measured | 186 ms |
| node restarted: creates work | ok | 201 |
| no leaked Pods, Secrets or pool rows | ok | ok |

- **Replica kill:** the replica that owns a live session is killed with
  SIGKILL inside its node, so it cannot hand its sessions over. The survivor
  adopts them once the dead replica's lease lapses (5.0 s with a 5 s lease),
  keeps them RUNNING and serving CDP, and finishes them normally. The
  current script does not measure a graceful stop. The earlier version of
  the script, which deleted the replica's Pod instead (`kubectl delete
  --force`), measured a handover in 0.9-1.4 s.
- **Partition:** a replica cut off from Postgres refuses creates; once healed
  it answers within a few seconds (1.0-3.6 s over five runs) and keepAlive
  sessions survive.
- **Node restart:** sessions on the restarted node end as `ERROR
  session_lost` once the API is back (the kubelet reports their containers
  as `Unknown`), and the pool refills. The 141 s is a test-cluster
  artefact: the control plane was Ready about 20 s after the kill (its Pod
  status and its "control plane ready" log), but kind's NodePort, mapped on
  the control-plane node, kept failing to reach the restarted worker's new
  Pod IPs for about two minutes. One earlier run measured 27 s end to end.
- The chaos run does not check how many replicas lead. That two replicas
  never lead at once, including when one stops reaching Postgres, is checked
  by `TestLeaderStepsDownWhenRenewalsStall` in `internal/session`.
