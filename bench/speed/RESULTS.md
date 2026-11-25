# OpenBase benchmark results

Generated 2026-11-25T15:15:19.713Z by bench/src/report.ts from the raw rows in results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): eb8d97a3352e
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 13.4, node v22.22.2, docker 29.1.3
- openbase: Chrome/156.0.8078.79 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36)
- Runs between 2026-11-25T14:52:47.813Z and 2026-11-25T15:01:37.962Z

## Deterministic suite

openbase: 34/34 cases passed.

| Case | Area | openbase |
|---|---|---|
| frames.oopif | frames | pass (2.1 s) |
| dom.shadow | dom | pass (3.4 s) |
| spa.routing | spa | pass (4.2 s) |
| net.websocket | network | pass (1.5 s) |
| net.sse | network | pass (2.1 s) |
| net.service-worker | network | pass (1.6 s) |
| files.upload-large | files | pass (3.5 s) |
| files.download-large | files | pass (7.6 s) |
| files.download-http | files | pass (2.4 s) |
| files.download-many | files | pass (5.8 s) |
| tabs.popups | tabs | pass (8.6 s) |
| dialogs.alert-confirm-prompt | dialogs | pass (1.7 s) |
| dialogs.beforeunload | dialogs | pass (1.9 s) |
| perm.geolocation | permissions | pass (1.3 s) |
| perm.clipboard | permissions | pass (1.5 s) |
| input.drag-drop | input | pass (1.4 s) |
| render.canvas-webgl | render | pass (1.2 s) |
| media.video-autoplay | media | pass (3.6 s) |
| security.csp-strict | security | pass (2.4 s) |
| security.http-auth | security | pass (1.1 s) |
| state.context-persist | state | pass (4.0 s) |
| net.proxy-auth | network | pass (1.5 s) |
| resilience.renderer-crash | resilience | pass (1.7 s) |
| lifecycle.reconnect-keepalive | lifecycle | pass (9.7 s) |
| lifecycle.disconnect-ends | lifecycle | pass (6.2 s) |
| lifecycle.timeout | lifecycle | pass (60.4 s) |
| isolation.concurrent | isolation | pass (3.0 s) |
| cdp.network-fetch | cdp | pass (2.7 s) |
| cdp.emulation | cdp | pass (1.6 s) |
| cdp.input | cdp | pass (1.8 s) |
| stealth.fingerprint | stealth | pass (1.5 s) |
| liveview.screencast | liveview | pass (1.2 s) |
| recording.replay | recording | pass (8.4 s) |
| tabs.many | tabs | pass (13.0 s) |

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: openbase "blocked"
- unmutedAutoplayBlocked: openbase true
- webglRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- sessionCookiePersisted: openbase true
- endAfterDisconnectMs: openbase 5065
- endedAfterMs: openbase 60421.10107421875
- releaseMs: openbase 488
- contextReuseWaitMs: openbase 951
- iframeTargets: openbase 2
- softwareRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- stageMs: openbase 1236
- browserToServerMs: openbase 515
- replayReadyMs: openbase 2010
- allLoadedMs: openbase 11626

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.

| Metric | Unit | openbase p50 / p95 / p99 (n, CV) |
|---|---|---|
| create.cold.total | ms | 937.5 / 1395.2 / – (50, 16%) |
| create.cold.api | ms | 924.9 / 1383.5 / – (50, 15%) |
| create.cold.connect | ms | 6.3 / 61.8 / – (50, 130%) |
| create.cold.firstCommand | ms | 1.9 / 17.6 / – (50, 209%) |
| create.cold.toFirstPageLoad | ms | 1114.3 / 1569.1 / – (50, 15%) |
| create.warm.connectToFirstCommand | ms | 5 / 9.7 / – (50, 33%) |
| cdp.rtt.browser | ms | 0.9 / 3.7 / 4.8 (500, 81%) |
| cdp.rtt.page | ms | 1.4 / 5 / 7.4 (500, 72%) |
| cdp.rtt.page1MiB | ms | 44 / 58.7 / – (50, 18%) |
| gateway.evaluate.direct | ms | 1.2 / 3.9 / 6.6 (1000, 72%) |
| gateway.evaluate.viaGateway | ms | 1.5 / 4.9 / 7.7 (1000, 69%) |
| gateway.getDocument.direct | ms | 1 / 3.1 / 5.1 (1000, 66%) |
| gateway.getDocument.viaGateway | ms | 1.3 / 4.7 / 7.9 (1000, 74%) |
| gateway.mouseMove.direct | ms | 14.2 / 16.6 / 18.6 (1000, 18%) |
| gateway.mouseMove.viaGateway | ms | 13.5 / 15.7 / 18 (1000, 23%) |
| firstpage.local.default.dcl | ms | 324.9 / 434.8 / – (40, 28%) |
| firstpage.local.default.load | ms | 459.4 / 602.9 / – (40, 22%) |
| firstpage.local.blocked.dcl | ms | 59.2 / 81.2 / – (40, 24%) |
| firstpage.local.blocked.load | ms | 89.7 / 130.4 / – (40, 22%) |
| firstpage.wikipedia.default.dcl | ms | 344.5 / – / – (10, 12%) |
| firstpage.wikipedia.default.load | ms | 806.8 / – / – (10, 19%) |
| firstpage.wikipedia.blocked.dcl | ms | 285.9 / – / – (10, 30%) |
| firstpage.wikipedia.blocked.load | ms | 497.2 / – / – (10, 38%) |
| firstpage.mdn.default.dcl | ms | 248.8 / – / – (10, 21%) |
| firstpage.mdn.default.load | ms | 351.5 / – / – (10, 11%) |
| firstpage.mdn.blocked.dcl | ms | 311.3 / – / – (10, 30%) |
| firstpage.mdn.blocked.load | ms | 311.3 / – / – (10, 11%) |
| firstpage.bbc.default.dcl | ms | 552.5 / – / – (10, 14%) |
| firstpage.bbc.default.load | ms | 3242.5 / – / – (10, 7%) |
| firstpage.bbc.blocked.dcl | ms | 539.6 / – / – (10, 11%) |
| firstpage.bbc.blocked.load | ms | 3033.7 / – / – (10, 21%) |
| resources.idle.memMiB | MiB | 239.6 / – / – (4, 1%) |
| resources.idle.chromiumMemMiB | MiB | 224.4 / – / – (4, 1%) |
| resources.idle.cpuPct | % of one core | 0.2 / – / – (4, 67%) |
| resources.busy.memMiB | MiB | 351.3 / – / – (4, 1%) |
| resources.busy.chromiumMemMiB | MiB | 330 / – / – (4, 1%) |
| resources.busy.cpuPct | % of one core | 110.6 / – / – (4, 3%) |

| Single-value metric | openbase |
|---|---|
| gateway.evaluate.addedP50 | 0.363 ms {"addedP95":0.986} |
| gateway.getDocument.addedP50 | 0.279 ms {"addedP95":1.61} |
| gateway.mouseMove.addedP50 | -0.682 ms {"addedP95":-0.869} |
| pageview.local.raw.tokens | 22507 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.snapshot.tokens | 1589 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.compact.tokens | 71 tokens {"url":"/load/rich","tokenizer":"o200k_base","axNodes":253} |
| pageview.local.compactVsSnapshot | 0.045 ratio |
| pageview.local.compactVsRaw | 0.0032 ratio |
| pageview.wikipedia.raw.tokens | 483780 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.snapshot.tokens | 17765 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.compact.tokens | 8006 tokens {"url":"https://en.wikipedia.org/wiki/Web_browser","tokenizer":"o200k_base","axNodes":4986} |
| pageview.wikipedia.compactVsSnapshot | 0.451 ratio |
| pageview.wikipedia.compactVsRaw | 0.0165 ratio |
| pageview.mdn.raw.tokens | 105981 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061} |
| pageview.mdn.snapshot.tokens | 6166 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061} |
| pageview.mdn.compact.tokens | 2196 tokens {"url":"https://developer.mozilla.org/en-US/docs/Web/HTML","tokenizer":"o200k_base","axNodes":1061} |
| pageview.mdn.compactVsSnapshot | 0.356 ratio |
| pageview.mdn.compactVsRaw | 0.0207 ratio |
| pageview.bbc.raw.tokens | 163665 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1692} |
| pageview.bbc.snapshot.tokens | 7716 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1692} |
| pageview.bbc.compact.tokens | 1767 tokens {"url":"https://www.bbc.com/news","tokenizer":"o200k_base","axNodes":1692} |
| pageview.bbc.compactVsSnapshot | 0.229 ratio |
| pageview.bbc.compactVsRaw | 0.0108 ratio |

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.
- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.
- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.
