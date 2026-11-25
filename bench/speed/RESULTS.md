# OpenBase benchmark results

Generated 2026-11-25T18:33:00.058Z by bench/src/report.ts from the raw rows in results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): f72b04472ec4
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 13.5, node v22.22.2, docker 29.1.3
- openbase: Chrome/156.0.8078.108 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36)
- Runs between 2026-11-25T17:57:54.412Z and 2026-11-25T18:26:24.455Z

## Deterministic suite

openbase: 34/34 cases passed.

| Case | Area | openbase |
|---|---|---|
| stealth.fingerprint | stealth | pass (1.4 s) |
| frames.oopif | frames | pass (2.5 s) |
| dom.shadow | dom | pass (3.4 s) |
| spa.routing | spa | pass (4.3 s) |
| net.websocket | network | pass (1.9 s) |
| net.sse | network | pass (2.0 s) |
| net.service-worker | network | pass (1.7 s) |
| files.upload-large | files | pass (3.7 s) |
| files.download-large | files | pass (7.6 s) |
| files.download-http | files | pass (2.3 s) |
| files.download-many | files | pass (6.0 s) |
| tabs.popups | tabs | pass (8.5 s) |
| dialogs.alert-confirm-prompt | dialogs | pass (1.5 s) |
| dialogs.beforeunload | dialogs | pass (2.0 s) |
| perm.geolocation | permissions | pass (1.6 s) |
| perm.clipboard | permissions | pass (1.8 s) |
| input.drag-drop | input | pass (1.6 s) |
| render.canvas-webgl | render | pass (1.3 s) |
| media.video-autoplay | media | pass (3.6 s) |
| security.csp-strict | security | pass (2.5 s) |
| security.http-auth | security | pass (1.6 s) |
| state.context-persist | state | pass (4.3 s) |
| net.proxy-auth | network | pass (1.4 s) |
| resilience.renderer-crash | resilience | pass (1.7 s) |
| lifecycle.reconnect-keepalive | lifecycle | pass (10.0 s) |
| lifecycle.disconnect-ends | lifecycle | pass (6.0 s) |
| lifecycle.timeout | lifecycle | pass (60.3 s) |
| isolation.concurrent | isolation | pass (3.0 s) |
| cdp.network-fetch | cdp | pass (2.2 s) |
| cdp.emulation | cdp | pass (1.2 s) |
| cdp.input | cdp | pass (1.8 s) |
| liveview.screencast | liveview | pass (1.4 s) |
| recording.replay | recording | pass (7.2 s) |
| tabs.many | tabs | pass (12.3 s) |

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: openbase "blocked"
- unmutedAutoplayBlocked: openbase true
- webglRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- sessionCookiePersisted: openbase true
- endAfterDisconnectMs: openbase 5065
- endedAfterMs: openbase 60292.882568359375
- releaseMs: openbase 784
- contextReuseWaitMs: openbase 1059
- iframeTargets: openbase 2
- softwareRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- stageMs: openbase 1253
- browserToServerMs: openbase 533
- replayReadyMs: openbase 4
- allLoadedMs: openbase 10868

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.

| Metric | Unit | openbase p50 / p95 / p99 (n, CV) |
|---|---|---|
| create.cold.total | ms | 923.9 / 1046.2 / – (50, 6%) |
| create.cold.api | ms | 894.1 / 1030.1 / – (50, 7%) |
| create.cold.connect | ms | 7.2 / 63.6 / – (50, 113%) |
| create.cold.firstCommand | ms | 2.6 / 5.3 / – (50, 197%) |
| create.cold.toFirstPageLoad | ms | 1073.6 / 1194.3 / – (50, 6%) |
| create.warm.connectToFirstCommand | ms | 4.7 / 11.9 / – (50, 42%) |
| cdp.rtt.browser | ms | 0.6 / 1.4 / 3.5 (500, 68%) |
| cdp.rtt.page | ms | 0.9 / 2.5 / 5.9 (500, 111%) |
| cdp.rtt.page1MiB | ms | 39 / 53.1 / – (50, 16%) |
| gateway.evaluate.direct | ms | 1.3 / 3.7 / 5.7 (1000, 64%) |
| gateway.evaluate.viaGateway | ms | 1.7 / 5.2 / 7.7 (1000, 63%) |
| gateway.getDocument.direct | ms | 1.1 / 3.4 / 5.8 (1000, 67%) |
| gateway.getDocument.viaGateway | ms | 1.5 / 4.4 / 6.6 (1000, 64%) |
| gateway.mouseMove.direct | ms | 13.9 / 16.4 / 18.6 (1000, 18%) |
| gateway.mouseMove.viaGateway | ms | 13.2 / 15.9 / 18.1 (1000, 22%) |
| firstpage.local.default.dcl | ms | 273.4 / 422.8 / – (40, 31%) |
| firstpage.local.default.load | ms | 358.5 / 619.9 / – (40, 28%) |
| firstpage.local.blocked.dcl | ms | 49.8 / 80.1 / – (40, 30%) |
| firstpage.local.blocked.load | ms | 78.1 / 111.6 / – (40, 23%) |
| firstpage.wikipedia.default.dcl | ms | 401.7 / – / – (10, 32%) |
| firstpage.wikipedia.default.load | ms | 846.5 / – / – (10, 17%) |
| firstpage.wikipedia.blocked.dcl | ms | 378.4 / – / – (10, 24%) |
| firstpage.wikipedia.blocked.load | ms | 676.5 / – / – (10, 23%) |
| firstpage.mdn.default.dcl | ms | 301.6 / – / – (10, 21%) |
| firstpage.mdn.default.load | ms | 419.6 / – / – (10, 10%) |
| firstpage.mdn.blocked.dcl | ms | 356.9 / – / – (10, 25%) |
| firstpage.mdn.blocked.load | ms | 356.9 / – / – (10, 14%) |
| firstpage.bbc.default.dcl | ms | 830 / – / – (10, 21%) |
| firstpage.bbc.default.load | ms | 4015.4 / – / – (10, 27%) |
| firstpage.bbc.blocked.dcl | ms | 803.1 / – / – (10, 31%) |
| firstpage.bbc.blocked.load | ms | 3908.9 / – / – (10, 26%) |
| resources.idle.memMiB | MiB | 212.5 / – / – (4, 1%) |
| resources.idle.chromiumMemMiB | MiB | 197.5 / – / – (4, 1%) |
| resources.idle.cpuPct | % of one core | 0.2 / – / – (4, 100%) |
| resources.busy.memMiB | MiB | 317.6 / – / – (4, 1%) |
| resources.busy.chromiumMemMiB | MiB | 298.8 / – / – (4, 2%) |
| resources.busy.cpuPct | % of one core | 108.2 / – / – (4, 2%) |
| create.pool.api | ms | 41 / 53.2 / – (50, 15%) |
| create.pool.total | ms | 47.4 / 62.6 / – (50, 16%) |

| Single-value metric | openbase |
|---|---|
| gateway.evaluate.addedP50 | 0.389 ms {"addedP95":1.491} |
| gateway.getDocument.addedP50 | 0.375 ms {"addedP95":0.935} |
| gateway.mouseMove.addedP50 | -0.734 ms {"addedP95":-0.582} |
| fingerprint.outerZeroAtParse.rate | 0.4 ratio {"sessions":30,"zero":12} |
| pageview.local.raw.tokens | 22504 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.snapshot.tokens | 1589 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.compact.tokens | 504 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.compactVsSnapshot | 0.317 ratio |
| pageview.local.compactVsRaw | 0.0224 ratio |
| pageview.wikipedia.raw.tokens | 483505 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.snapshot.tokens | 17764 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.compact.tokens | 8375 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.compactVsSnapshot | 0.471 ratio |
| pageview.wikipedia.compactVsRaw | 0.0173 ratio |
| pageview.mdn.raw.tokens | 106013 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061} |
| pageview.mdn.snapshot.tokens | 6172 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061} |
| pageview.mdn.compact.tokens | 2398 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061} |
| pageview.mdn.compactVsSnapshot | 0.389 ratio |
| pageview.mdn.compactVsRaw | 0.0226 ratio |
| pageview.bbc.raw.tokens | 162726 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1683} |
| pageview.bbc.snapshot.tokens | 7637 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1683} |
| pageview.bbc.compact.tokens | 1720 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1683} |
| pageview.bbc.compactVsSnapshot | 0.225 ratio |
| pageview.bbc.compactVsRaw | 0.0106 ratio |

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.
- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.
- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.
