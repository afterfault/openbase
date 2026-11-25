# OpenBase benchmark results

Generated 2026-11-25T19:56:22.557Z by bench/src/report.ts from the raw rows in headless-shell-results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): aa7d881d6a91
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 14.4, node v22.22.2, docker 29.1.3
- openbase: HeadlessChrome/156.0.8078.108 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/156.0.8078.108 Safari/537.36)
- Runs between 2026-11-25T19:50:31.026Z and 2026-11-25T19:55:08.193Z

## Deterministic suite

openbase: 31/34 cases passed.

| Case | Area | openbase |
|---|---|---|
| frames.oopif | frames | fail |
| dom.shadow | dom | pass (1.6 s) |
| spa.routing | spa | pass (3.3 s) |
| net.websocket | network | pass (0.9 s) |
| net.sse | network | pass (1.4 s) |
| net.service-worker | network | pass (1.0 s) |
| files.upload-large | files | pass (3.1 s) |
| files.download-large | files | pass (7.1 s) |
| files.download-http | files | pass (1.7 s) |
| files.download-many | files | pass (4.0 s) |
| tabs.popups | tabs | pass (7.5 s) |
| dialogs.alert-confirm-prompt | dialogs | pass (1.0 s) |
| dialogs.beforeunload | dialogs | pass (1.2 s) |
| perm.geolocation | permissions | pass (1.0 s) |
| perm.clipboard | permissions | pass (0.8 s) |
| input.drag-drop | input | pass (0.7 s) |
| render.canvas-webgl | render | fail |
| media.video-autoplay | media | pass (3.3 s) |
| security.csp-strict | security | pass (1.9 s) |
| security.http-auth | security | pass (0.6 s) |
| state.context-persist | state | pass (2.2 s) |
| net.proxy-auth | network | pass (0.6 s) |
| resilience.renderer-crash | resilience | pass (0.8 s) |
| lifecycle.reconnect-keepalive | lifecycle | pass (9.0 s) |
| lifecycle.disconnect-ends | lifecycle | pass (5.6 s) |
| lifecycle.timeout | lifecycle | pass (60.3 s) |
| isolation.concurrent | isolation | pass (1.4 s) |
| cdp.network-fetch | cdp | pass (1.5 s) |
| cdp.emulation | cdp | pass (0.6 s) |
| cdp.input | cdp | pass (0.9 s) |
| stealth.fingerprint | stealth | fail |
| liveview.screencast | liveview | pass (0.6 s) |
| recording.replay | recording | pass (7.6 s) |
| tabs.many | tabs | pass (10.7 s) |

Failures and errors:

- **frames.oopif** on openbase (1 of 1): expected 2 out-of-process frames, found 0
- **render.canvas-webgl** on openbase (1 of 1): no WebGL context
- **stealth.fingerprint** on openbase (1 of 1): navigator.webdriver=true; HeadlessChrome in UA; no plugins; window.chrome missing; Notification.permission denied but query says prompt

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: openbase "opened"
- unmutedAutoplayBlocked: openbase true
- webglRenderer: openbase null
- sessionCookiePersisted: openbase true
- endAfterDisconnectMs: openbase 5055
- endedAfterMs: openbase 60254.70556640625
- releaseMs: openbase 372
- contextReuseWaitMs: openbase 462
- iframeTargets: openbase 0
- stageMs: openbase 1241
- browserToServerMs: openbase 501
- replayReadyMs: openbase 2007
- allLoadedMs: openbase 9942

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.

| Metric | Unit | openbase p50 / p95 / p99 (n, CV) |
|---|---|---|
| create.cold.total | ms | 553.9 / 629.1 / – (50, 10%) |
| create.cold.api | ms | 547.3 / 624.2 / – (50, 10%) |
| create.cold.connect | ms | 5.4 / 12.7 / – (50, 52%) |
| create.cold.firstCommand | ms | 1.6 / 4.3 / – (50, 144%) |
| create.cold.toFirstPageLoad | ms | 600.4 / 685.8 / – (50, 11%) |
| create.warm.connectToFirstCommand | ms | 5.6 / 7.8 / – (50, 21%) |
| cdp.rtt.browser | ms | 0.7 / 2.5 / 4.1 (500, 74%) |
| cdp.rtt.page | ms | 1.2 / 3.6 / 4.8 (500, 60%) |
| cdp.rtt.page1MiB | ms | 40.4 / 58 / – (50, 18%) |
| resources.idle.memMiB | MiB | 100.8 / – / – (4, 1%) |
| resources.idle.chromiumMemMiB | MiB | 96.4 / – / – (4, 1%) |
| resources.idle.cpuPct | % of one core | 0.2 / – / – (4, 82%) |
| resources.busy.memMiB | MiB | 216.2 / – / – (4, 2%) |
| resources.busy.chromiumMemMiB | MiB | 209.6 / – / – (4, 1%) |
| resources.busy.cpuPct | % of one core | 121.6 / – / – (4, 4%) |

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.
- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.
- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.
