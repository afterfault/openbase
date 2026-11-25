# OpenBase benchmark results

Generated 2026-11-25T19:56:21.588Z by bench/src/report.ts from the raw rows in results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): aa7d881d6a91
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 13.8, node v22.22.2, docker 29.1.3
- openbase: Chrome/156.0.8078.108 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36)
- Runs between 2026-11-25T19:23:53.041Z and 2026-11-25T19:50:07.185Z

## Deterministic suite

openbase: 34/34 cases passed.

| Case | Area | openbase |
|---|---|---|
| stealth.fingerprint | stealth | pass (1.4 s) |
| frames.oopif | frames | pass (2.5 s) |
| dom.shadow | dom | pass (3.5 s) |
| spa.routing | spa | pass (4.3 s) |
| net.websocket | network | pass (1.7 s) |
| net.sse | network | pass (2.1 s) |
| net.service-worker | network | pass (1.9 s) |
| files.upload-large | files | pass (3.9 s) |
| files.download-large | files | pass (7.8 s) |
| files.download-http | files | pass (2.5 s) |
| files.download-many | files | pass (6.0 s) |
| tabs.popups | tabs | pass (8.5 s) |
| dialogs.alert-confirm-prompt | dialogs | pass (2.0 s) |
| dialogs.beforeunload | dialogs | pass (1.8 s) |
| perm.geolocation | permissions | pass (1.5 s) |
| perm.clipboard | permissions | pass (1.7 s) |
| input.drag-drop | input | pass (1.5 s) |
| render.canvas-webgl | render | pass (1.2 s) |
| media.video-autoplay | media | pass (3.6 s) |
| security.csp-strict | security | pass (2.4 s) |
| security.http-auth | security | pass (1.3 s) |
| state.context-persist | state | pass (4.0 s) |
| net.proxy-auth | network | pass (1.3 s) |
| resilience.renderer-crash | resilience | pass (1.3 s) |
| lifecycle.reconnect-keepalive | lifecycle | pass (9.5 s) |
| lifecycle.disconnect-ends | lifecycle | pass (6.0 s) |
| lifecycle.timeout | lifecycle | pass (60.2 s) |
| isolation.concurrent | isolation | pass (3.9 s) |
| cdp.network-fetch | cdp | pass (2.6 s) |
| cdp.emulation | cdp | pass (1.3 s) |
| cdp.input | cdp | pass (1.4 s) |
| liveview.screencast | liveview | pass (1.4 s) |
| recording.replay | recording | pass (8.1 s) |
| tabs.many | tabs | pass (12.6 s) |

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: openbase "blocked"
- unmutedAutoplayBlocked: openbase true
- webglRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- sessionCookiePersisted: openbase true
- endAfterDisconnectMs: openbase 5050
- endedAfterMs: openbase 60185.05517578125
- releaseMs: openbase 422
- contextReuseWaitMs: openbase 899
- iframeTargets: openbase 2
- softwareRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- stageMs: openbase 1258
- browserToServerMs: openbase 640
- replayReadyMs: openbase 2006
- allLoadedMs: openbase 11299

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.

| Metric | Unit | openbase p50 / p95 / p99 (n, CV) |
|---|---|---|
| create.cold.total | ms | 1047.1 / 1188.7 / – (50, 10%) |
| create.cold.api | ms | 1040.7 / 1177.2 / – (50, 10%) |
| create.cold.connect | ms | 6.7 / 56.6 / – (50, 126%) |
| create.cold.firstCommand | ms | 2.5 / 17.8 / – (50, 167%) |
| create.cold.toFirstPageLoad | ms | 1224 / 1373.2 / – (50, 9%) |
| create.warm.connectToFirstCommand | ms | 7.8 / 17.2 / – (50, 37%) |
| cdp.rtt.browser | ms | 0.8 / 2.7 / 5.2 (500, 78%) |
| cdp.rtt.page | ms | 1.3 / 4.1 / 6.4 (500, 87%) |
| cdp.rtt.page1MiB | ms | 44 / 57 / – (50, 15%) |
| gateway.evaluate.direct | ms | 1 / 3.5 / 5.3 (1000, 77%) |
| gateway.evaluate.viaGateway | ms | 1.5 / 4.9 / 7.4 (1000, 69%) |
| gateway.getDocument.direct | ms | 0.9 / 3.3 / 4.8 (1000, 75%) |
| gateway.getDocument.viaGateway | ms | 1.2 / 4.4 / 6.4 (1000, 71%) |
| gateway.mouseMove.direct | ms | 14.6 / 16.8 / 18.9 (1000, 16%) |
| gateway.mouseMove.viaGateway | ms | 13.6 / 16.1 / 18.4 (1000, 23%) |
| firstpage.local.default.dcl | ms | 280.1 / 360.6 / – (40, 28%) |
| firstpage.local.default.load | ms | 394.6 / 551.2 / – (40, 22%) |
| firstpage.local.blocked.dcl | ms | 50 / 90.1 / – (40, 34%) |
| firstpage.local.blocked.load | ms | 85.3 / 121.4 / – (40, 27%) |
| firstpage.wikipedia.default.dcl | ms | 314.5 / – / – (10, 18%) |
| firstpage.wikipedia.default.load | ms | 712.6 / – / – (10, 22%) |
| firstpage.wikipedia.blocked.dcl | ms | 285.4 / – / – (10, 24%) |
| firstpage.wikipedia.blocked.load | ms | 486.3 / – / – (10, 22%) |
| firstpage.mdn.default.dcl | ms | 240.8 / – / – (10, 16%) |
| firstpage.mdn.default.load | ms | 343.5 / – / – (10, 13%) |
| firstpage.mdn.blocked.dcl | ms | 322.7 / – / – (10, 14%) |
| firstpage.mdn.blocked.load | ms | 323.1 / – / – (10, 6%) |
| firstpage.bbc.default.dcl | ms | 651 / – / – (10, 17%) |
| firstpage.bbc.default.load | ms | 3282.3 / – / – (10, 22%) |
| firstpage.bbc.blocked.dcl | ms | 601.6 / – / – (10, 14%) |
| firstpage.bbc.blocked.load | ms | 3142 / – / – (10, 17%) |
| resources.idle.memMiB | MiB | 240.2 / – / – (4, 1%) |
| resources.idle.chromiumMemMiB | MiB | 224.9 / – / – (4, 1%) |
| resources.idle.cpuPct | % of one core | 0.4 / – / – (4, 55%) |
| resources.busy.memMiB | MiB | 342.2 / – / – (4, 1%) |
| resources.busy.chromiumMemMiB | MiB | 320.8 / – / – (4, 1%) |
| resources.busy.cpuPct | % of one core | 128.6 / – / – (4, 2%) |
| create.pool.api | ms | 39.4 / 61.8 / – (50, 28%) |
| create.pool.total | ms | 46.4 / 79.7 / – (50, 29%) |

| Single-value metric | openbase |
|---|---|
| gateway.evaluate.addedP50 | 0.496 ms {"addedP95":1.359} |
| gateway.getDocument.addedP50 | 0.363 ms {"addedP95":1.063} |
| gateway.mouseMove.addedP50 | -0.972 ms {"addedP95":-0.786} |
| fingerprint.outerZeroAtParse.rate | 0.2 ratio {"sessions":30,"zero":6} |
| pageview.local.raw.tokens | 22509 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.snapshot.tokens | 1589 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.compact.tokens | 504 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.compactVsSnapshot | 0.317 ratio |
| pageview.local.compactVsRaw | 0.0224 ratio |
| pageview.wikipedia.raw.tokens | 483505 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.snapshot.tokens | 17763 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.compact.tokens | 8375 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.compactVsSnapshot | 0.471 ratio |
| pageview.wikipedia.compactVsRaw | 0.0173 ratio |
| pageview.mdn.raw.tokens | 105873 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1060} |
| pageview.mdn.snapshot.tokens | 6145 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1060} |
| pageview.mdn.compact.tokens | 2388 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1060} |
| pageview.mdn.compactVsSnapshot | 0.389 ratio |
| pageview.mdn.compactVsRaw | 0.0226 ratio |
| pageview.bbc.raw.tokens | 162483 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1681} |
| pageview.bbc.snapshot.tokens | 7614 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1681} |
| pageview.bbc.compact.tokens | 1704 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1681} |
| pageview.bbc.compactVsSnapshot | 0.224 ratio |
| pageview.bbc.compactVsRaw | 0.0105 ratio |

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.
- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.
- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.
