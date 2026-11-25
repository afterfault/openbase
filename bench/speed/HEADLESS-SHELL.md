# OpenBase benchmark results

Generated 2026-11-25T18:33:00.886Z by bench/src/report.ts from the raw rows in headless-shell-results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): f72b04472ec4
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 14.1, node v22.22.2, docker 29.1.3
- openbase: HeadlessChrome/156.0.8078.108 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/156.0.8078.108 Safari/537.36)
- Runs between 2026-11-25T18:26:48.498Z and 2026-11-25T18:31:39.320Z

## Deterministic suite

openbase: 31/34 cases passed.

| Case | Area | openbase |
|---|---|---|
| frames.oopif | frames | fail |
| dom.shadow | dom | pass (1.5 s) |
| spa.routing | spa | pass (3.1 s) |
| net.websocket | network | pass (0.9 s) |
| net.sse | network | pass (1.3 s) |
| net.service-worker | network | pass (1.1 s) |
| files.upload-large | files | pass (3.3 s) |
| files.download-large | files | pass (7.7 s) |
| files.download-http | files | pass (2.2 s) |
| files.download-many | files | pass (5.7 s) |
| tabs.popups | tabs | pass (8.1 s) |
| dialogs.alert-confirm-prompt | dialogs | pass (1.6 s) |
| dialogs.beforeunload | dialogs | pass (1.6 s) |
| perm.geolocation | permissions | pass (1.3 s) |
| perm.clipboard | permissions | pass (1.2 s) |
| input.drag-drop | input | pass (1.3 s) |
| render.canvas-webgl | render | fail |
| media.video-autoplay | media | pass (3.6 s) |
| security.csp-strict | security | pass (2.2 s) |
| security.http-auth | security | pass (1.0 s) |
| state.context-persist | state | pass (3.5 s) |
| net.proxy-auth | network | pass (1.3 s) |
| resilience.renderer-crash | resilience | pass (1.0 s) |
| lifecycle.reconnect-keepalive | lifecycle | pass (10.0 s) |
| lifecycle.disconnect-ends | lifecycle | pass (5.9 s) |
| lifecycle.timeout | lifecycle | pass (60.4 s) |
| isolation.concurrent | isolation | pass (1.5 s) |
| cdp.network-fetch | cdp | pass (1.5 s) |
| cdp.emulation | cdp | pass (0.7 s) |
| cdp.input | cdp | pass (1.0 s) |
| stealth.fingerprint | stealth | fail |
| liveview.screencast | liveview | pass (0.7 s) |
| recording.replay | recording | pass (5.7 s) |
| tabs.many | tabs | pass (10.5 s) |

Failures and errors:

- **frames.oopif** on openbase (1 of 1): expected 2 out-of-process frames, found 0
- **render.canvas-webgl** on openbase (1 of 1): no WebGL context
- **stealth.fingerprint** on openbase (1 of 1): navigator.webdriver=true; HeadlessChrome in UA; no plugins; window.chrome missing; Notification.permission denied but query says prompt

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: openbase "opened"
- unmutedAutoplayBlocked: openbase true
- webglRenderer: openbase null
- sessionCookiePersisted: openbase true
- endAfterDisconnectMs: openbase 5064
- endedAfterMs: openbase 60439.9453125
- releaseMs: openbase 970
- contextReuseWaitMs: openbase 779
- iframeTargets: openbase 0
- stageMs: openbase 1395
- browserToServerMs: openbase 597
- replayReadyMs: openbase 6
- allLoadedMs: openbase 9635

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.

| Metric | Unit | openbase p50 / p95 / p99 (n, CV) |
|---|---|---|
| create.cold.total | ms | 545.9 / 612 / – (50, 10%) |
| create.cold.api | ms | 538.6 / 604.1 / – (50, 11%) |
| create.cold.connect | ms | 5.1 / 9.8 / – (50, 38%) |
| create.cold.firstCommand | ms | 1.5 / 7.7 / – (50, 102%) |
| create.cold.toFirstPageLoad | ms | 596.3 / 718 / – (50, 11%) |
| create.warm.connectToFirstCommand | ms | 4.5 / 6.2 / – (50, 18%) |
| cdp.rtt.browser | ms | 0.6 / 1.4 / 3.2 (500, 118%) |
| cdp.rtt.page | ms | 0.9 / 2.5 / 4.1 (500, 80%) |
| cdp.rtt.page1MiB | ms | 49.2 / 63.9 / – (50, 17%) |
| resources.idle.memMiB | MiB | 101.3 / – / – (4, 1%) |
| resources.idle.chromiumMemMiB | MiB | 96.9 / – / – (4, 1%) |
| resources.idle.cpuPct | % of one core | 0 / – / – (4, 200%) |
| resources.busy.memMiB | MiB | 219.3 / – / – (4, 1%) |
| resources.busy.chromiumMemMiB | MiB | 207.1 / – / – (4, 3%) |
| resources.busy.cpuPct | % of one core | 117.2 / – / – (4, 8%) |

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.
- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.
- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.
