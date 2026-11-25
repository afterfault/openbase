# OpenBase benchmark results

Generated 2026-11-25T16:13:09.063Z by bench/src/report.ts from the raw rows in results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): 9975a258cef0
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 13.8, node v22.22.2, docker 29.1.3
- openbase: Chrome/156.0.8078.108 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36)
- Runs between 2026-11-25T15:53:02.469Z and 2026-11-25T16:05:35.099Z

## Deterministic suite

openbase: 34/34 cases passed.

| Case                          | Area        | openbase      |
| ----------------------------- | ----------- | ------------- |
| frames.oopif                  | frames      | pass (2.1 s)  |
| dom.shadow                    | dom         | pass (2.8 s)  |
| spa.routing                   | spa         | pass (4.1 s)  |
| net.websocket                 | network     | pass (1.9 s)  |
| net.sse                       | network     | pass (2.4 s)  |
| net.service-worker            | network     | pass (1.9 s)  |
| files.upload-large            | files       | pass (4.2 s)  |
| files.download-large          | files       | pass (8.2 s)  |
| files.download-http           | files       | pass (2.4 s)  |
| files.download-many           | files       | pass (6.1 s)  |
| tabs.popups                   | tabs        | pass (8.8 s)  |
| dialogs.alert-confirm-prompt  | dialogs     | pass (1.9 s)  |
| dialogs.beforeunload          | dialogs     | pass (2.0 s)  |
| perm.geolocation              | permissions | pass (1.6 s)  |
| perm.clipboard                | permissions | pass (1.6 s)  |
| input.drag-drop               | input       | pass (1.6 s)  |
| render.canvas-webgl           | render      | pass (2.1 s)  |
| media.video-autoplay          | media       | pass (4.9 s)  |
| security.csp-strict           | security    | pass (2.7 s)  |
| security.http-auth            | security    | pass (1.7 s)  |
| state.context-persist         | state       | pass (5.0 s)  |
| net.proxy-auth                | network     | pass (1.6 s)  |
| resilience.renderer-crash     | resilience  | pass (1.6 s)  |
| lifecycle.reconnect-keepalive | lifecycle   | pass (9.9 s)  |
| lifecycle.disconnect-ends     | lifecycle   | pass (6.5 s)  |
| lifecycle.timeout             | lifecycle   | pass (60.2 s) |
| isolation.concurrent          | isolation   | pass (3.4 s)  |
| cdp.network-fetch             | cdp         | pass (2.5 s)  |
| cdp.emulation                 | cdp         | pass (1.2 s)  |
| cdp.input                     | cdp         | pass (2.1 s)  |
| stealth.fingerprint           | stealth     | pass (2.8 s)  |
| liveview.screencast           | liveview    | pass (3.6 s)  |
| recording.replay              | recording   | pass (11.0 s) |
| tabs.many                     | tabs        | pass (15.6 s) |

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: openbase "blocked"
- unmutedAutoplayBlocked: openbase true
- webglRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- sessionCookiePersisted: openbase true
- endAfterDisconnectMs: openbase 5099
- endedAfterMs: openbase 60140.50048828125
- releaseMs: openbase 532
- contextReuseWaitMs: openbase 1175
- iframeTargets: openbase 2
- softwareRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- stageMs: openbase 1447
- browserToServerMs: openbase 679
- replayReadyMs: openbase 2016
- allLoadedMs: openbase 12409

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.

| Metric                            | Unit          | openbase p50 / p95 / p99 (n, CV) |
| --------------------------------- | ------------- | -------------------------------- |
| create.cold.total                 | ms            | 1040 / 1264.7 / – (50, 10%)      |
| create.cold.api                   | ms            | 1029.4 / 1246.8 / – (50, 10%)    |
| create.cold.connect               | ms            | 8.1 / 31.9 / – (50, 94%)         |
| create.cold.firstCommand          | ms            | 3 / 42.3 / – (50, 169%)          |
| create.cold.toFirstPageLoad       | ms            | 1209.3 / 1469.1 / – (50, 10%)    |
| create.warm.connectToFirstCommand | ms            | 4.7 / 8 / – (50, 134%)           |
| cdp.rtt.browser                   | ms            | 0.6 / 1.6 / 3.4 (500, 71%)       |
| cdp.rtt.page                      | ms            | 0.9 / 2.5 / 4.7 (500, 188%)      |
| cdp.rtt.page1MiB                  | ms            | 38.1 / 51.4 / – (50, 18%)        |
| gateway.evaluate.direct           | ms            | 1 / 3.4 / 5.9 (1000, 83%)        |
| gateway.evaluate.viaGateway       | ms            | 1.4 / 4.5 / 8.5 (1000, 76%)      |
| gateway.getDocument.direct        | ms            | 0.9 / 2.6 / 4.5 (1000, 68%)      |
| gateway.getDocument.viaGateway    | ms            | 1.1 / 4.1 / 6 (1000, 75%)        |
| gateway.mouseMove.direct          | ms            | 14.8 / 16.5 / 18.7 (1000, 16%)   |
| gateway.mouseMove.viaGateway      | ms            | 14 / 16.4 / 19.6 (1000, 22%)     |
| firstpage.local.default.dcl       | ms            | 476.3 / 695.4 / – (40, 44%)      |
| firstpage.local.default.load      | ms            | 702.4 / 1179.9 / – (40, 43%)     |
| firstpage.local.blocked.dcl       | ms            | 68.2 / 102.1 / – (40, 28%)       |
| firstpage.local.blocked.load      | ms            | 100.7 / 146.7 / – (40, 23%)      |
| firstpage.wikipedia.default.dcl   | ms            | 399.5 / – / – (10, 19%)          |
| firstpage.wikipedia.default.load  | ms            | 768.8 / – / – (10, 21%)          |
| firstpage.wikipedia.blocked.dcl   | ms            | 324 / – / – (10, 24%)            |
| firstpage.wikipedia.blocked.load  | ms            | 515.8 / – / – (10, 26%)          |
| firstpage.mdn.default.dcl         | ms            | 253.2 / – / – (10, 25%)          |
| firstpage.mdn.default.load        | ms            | 374.1 / – / – (10, 11%)          |
| firstpage.mdn.blocked.dcl         | ms            | 333.8 / – / – (10, 21%)          |
| firstpage.mdn.blocked.load        | ms            | 333.8 / – / – (10, 11%)          |
| firstpage.bbc.default.dcl         | ms            | 541.9 / – / – (10, 23%)          |
| firstpage.bbc.default.load        | ms            | 3123.2 / – / – (10, 13%)         |
| firstpage.bbc.blocked.dcl         | ms            | 503.6 / – / – (10, 26%)          |
| firstpage.bbc.blocked.load        | ms            | 2830.6 / – / – (10, 26%)         |
| resources.idle.memMiB             | MiB           | 240.9 / – / – (4, 0%)            |
| resources.idle.chromiumMemMiB     | MiB           | 225.5 / – / – (4, 0%)            |
| resources.idle.cpuPct             | % of one core | 0.2 / – / – (4, 67%)             |
| resources.busy.memMiB             | MiB           | 354.9 / – / – (4, 1%)            |
| resources.busy.chromiumMemMiB     | MiB           | 335.3 / – / – (4, 1%)            |
| resources.busy.cpuPct             | % of one core | 112.6 / – / – (4, 4%)            |
| create.pool.api                   | ms            | 36.4 / 54.9 / – (50, 17%)        |
| create.pool.total                 | ms            | 43.7 / 64.6 / – (50, 18%)        |

| Single-value metric                  | openbase                                                                                                          |
| ------------------------------------ | ----------------------------------------------------------------------------------------------------------------- |
| gateway.evaluate.addedP50            | 0.364 ms {"addedP95":1.124}                                                                                       |
| gateway.getDocument.addedP50         | 0.252 ms {"addedP95":1.496}                                                                                       |
| gateway.mouseMove.addedP50           | -0.789 ms {"addedP95":-0.17}                                                                                      |
| pageview.local.raw.tokens            | 22503 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253}                                          |
| pageview.local.snapshot.tokens       | 1589 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253}                                           |
| pageview.local.compact.tokens        | 71 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253}                                             |
| pageview.local.compactVsSnapshot     | 0.045 ratio                                                                                                       |
| pageview.local.compactVsRaw          | 0.0032 ratio                                                                                                      |
| pageview.wikipedia.raw.tokens        | 483491 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986}         |
| pageview.wikipedia.snapshot.tokens   | 17760 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986}          |
| pageview.wikipedia.compact.tokens    | 8002 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986}           |
| pageview.wikipedia.compactVsSnapshot | 0.451 ratio                                                                                                       |
| pageview.wikipedia.compactVsRaw      | 0.0166 ratio                                                                                                      |
| pageview.mdn.raw.tokens              | 106024 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061} |
| pageview.mdn.snapshot.tokens         | 6171 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061}   |
| pageview.mdn.compact.tokens          | 2201 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061}   |
| pageview.mdn.compactVsSnapshot       | 0.357 ratio                                                                                                       |
| pageview.mdn.compactVsRaw            | 0.0208 ratio                                                                                                      |
| pageview.bbc.raw.tokens              | 163390 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1690}                          |
| pageview.bbc.snapshot.tokens         | 7696 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1690}                            |
| pageview.bbc.compact.tokens          | 1755 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1690}                            |
| pageview.bbc.compactVsSnapshot       | 0.228 ratio                                                                                                       |
| pageview.bbc.compactVsRaw            | 0.0107 ratio                                                                                                      |

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.
- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.
- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.
