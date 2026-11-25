# OpenBase benchmark results

Generated 2026-11-25T01:08:32.628Z by bench/src/report.ts from the raw rows in results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): 9c6dfa14200f, 37a684e56e86
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 11.1, node v22.22.2, docker 29.1.3
- local: Chrome/159.0.8154.6 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/159.0.0.0 Safari/537.36)
- openbase: Chrome/156.0.8078.79 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36)
- Runs between 2026-11-24T23:32:15.024Z and 2026-11-25T01:03:55.379Z

## Deterministic suite

local: 24/28 cases passed, 6 skipped (capability not offered); openbase: 34/34 cases passed.

| Case | Area | local | openbase |
|---|---|---|---|
| frames.oopif | frames | pass (2.2 s) | pass (3.4 s) |
| dom.shadow | dom | pass (2.7 s) | pass (4.4 s) |
| spa.routing | spa | pass (4.8 s) | pass (5.6 s) |
| net.websocket | network | pass (1.3 s) | pass (3.2 s) |
| net.sse | network | pass (1.6 s) | pass (3.2 s) |
| net.service-worker | network | pass (0.9 s) | pass (2.9 s) |
| files.upload-large | files | pass (3.2 s) | pass (6.9 s) |
| files.download-large | files | pass (8.6 s) | pass (11.4 s) |
| files.download-http | files | fail | pass (4.9 s) |
| files.download-many | files | fail | pass (7.6 s) |
| tabs.popups | tabs | pass (10.0 s) | pass (10.8 s) |
| dialogs.alert-confirm-prompt | dialogs | pass (1.6 s) | pass (5.0 s) |
| dialogs.beforeunload | dialogs | pass (2.2 s) | pass (3.3 s) |
| perm.geolocation | permissions | pass (2.1 s) | pass (2.7 s) |
| perm.clipboard | permissions | pass (2.1 s) | pass (4.3 s) |
| input.drag-drop | input | pass (1.7 s) | pass (3.6 s) |
| render.canvas-webgl | render | fail | pass (4.2 s) |
| media.video-autoplay | media | pass (3.8 s) | pass (5.7 s) |
| security.csp-strict | security | pass (2.6 s) | pass (3.3 s) |
| security.http-auth | security | pass (1.1 s) | pass (2.2 s) |
| state.context-persist | state | pass (3.2 s) | pass (9.3 s) |
| net.proxy-auth | network | skip | pass (5.2 s) |
| resilience.renderer-crash | resilience | pass (1.3 s) | pass (5.0 s) |
| lifecycle.reconnect-keepalive | lifecycle | skip | pass (13.2 s) |
| lifecycle.disconnect-ends | lifecycle | skip | pass (8.0 s) |
| lifecycle.timeout | lifecycle | skip | pass (60.2 s) |
| isolation.concurrent | isolation | pass (5.3 s) | pass (8.3 s) |
| cdp.network-fetch | cdp | pass (2.7 s) | pass (5.4 s) |
| cdp.emulation | cdp | pass (1.2 s) | pass (3.4 s) |
| cdp.input | cdp | pass (1.4 s) | pass (4.3 s) |
| stealth.fingerprint | stealth | fail | pass (3.5 s) |
| liveview.screencast | liveview | skip | pass (3.6 s) |
| recording.replay | recording | skip | pass (10.9 s) |
| tabs.many | tabs | pass (8.5 s) | pass (13.2 s) |

Failures and errors:

- **files.download-http** on local (2 of 2): timed out after 40000 ms: downloads
- **files.download-many** on local (2 of 2): timed out after 90000 ms: downloads
- **render.canvas-webgl** on local (2 of 2): no WebGL context
- **stealth.fingerprint** on local (2 of 2): navigator.webdriver=true; HeadlessChrome in UA; outer window size 0

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: local "blocked"; openbase "blocked"
- unmutedAutoplayBlocked: local true; openbase true
- webglRenderer: local null; openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- sessionCookiePersisted: local false; openbase true
- endAfterDisconnectMs: openbase 5140
- endedAfterMs: openbase 60164.881591796875
- releaseMs: openbase 1470
- contextReuseWaitMs: local 354; openbase 1925
- iframeTargets: local 2; openbase 2
- softwareRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- stageMs: local 352; openbase 1919
- browserToServerMs: local 1279; openbase 1849
- replayReadyMs: openbase 2015
- allLoadedMs: local 7167; openbase 11123

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure).

| Metric | Unit | local p50 / p95 / p99 (n, CV) | openbase p50 / p95 / p99 (n, CV) |
|---|---|---|---|
| create.cold.total | ms | 587.4 / 746.3 / 758.4 (20, 18%) | 1391.7 / 2408.9 / 2807.5 (20, 27%) |
| create.cold.api | ms | 350.3 / 439.3 / 499.5 (20, 18%) | 1361.7 / 2377.3 / 2769.1 (20, 27%) |
| create.cold.connect | ms | 170.9 / 283.6 / 283.9 (20, 34%) | 10.1 / 27.2 / 36.4 (20, 61%) |
| create.cold.firstCommand | ms | 72 / 137.6 / 154.4 (20, 53%) | 2.7 / 12.6 / 21.4 (20, 99%) |
| create.cold.toFirstPageLoad | ms | 1039.8 / 1289.9 / 1376 (20, 15%) | 1541.9 / 2538.4 / 3228.7 (20, 28%) |
| create.warm.connectToFirstCommand | ms | 7.6 / 23.2 / 192.8 (50, 206%) | 10.5 / 18.1 / 23.4 (50, 30%) |
| cdp.rtt.browser | ms | 0.6 / 2.8 / 5.1 (500, 95%) | 1.3 / 4.4 / 5.5 (500, 65%) |
| cdp.rtt.page | ms | 1.1 / 4.6 / 6.4 (500, 76%) | 2.6 / 7 / 9.4 (500, 67%) |
| cdp.rtt.page1MiB | ms | 55.4 / 111.6 / 119.9 (50, 33%) | 80.5 / 122.5 / 140 (50, 23%) |
| pageload.simple.wall | ms | 47.3 / 110.7 / 176.5 (20, 62%) | 104.6 / 183.2 / 286.5 (20, 43%) |
| pageload.simple.inPage | ms | 30.8 / 63.4 / 144.2 (20, 75%) | 61.1 / 134.2 / 148.5 (20, 44%) |
| pageload.heavy.wall | ms | 409.9 / 1195.9 / 1447.6 (20, 62%) | 1324.7 / 2164.4 / 2582.5 (20, 36%) |
| pageload.heavy.inPage | ms | 395.6 / 1151.3 / 1431.7 (20, 65%) | 1269.7 / 2133.5 / 2538.9 (20, 37%) |
| throughput.cycle | ms | 4531.8 / 7166.9 / 8345.2 (74, 26%) | 8479.6 / 10285.9 / 12362.4 (40, 14%) |
| resources.perSession.memMiB | MiB | 404.8 / 404.8 / 404.8 (1, –) | 255 / 256.6 / 256.6 (10, 1%) |
| resources.perSession.cpuPct | % of one core | 1.8 / 1.8 / 1.8 (1, –) | 0.4 / 9 / 9 (10, 139%) |
| recording.off.heavyLoad | ms | – | 722.6 / 1178.4 / 1178.4 (10, 30%) |
| recording.off.rttWithMutations | ms | – | 9.9 / 53.3 / 114.3 (100, 137%) |
| recording.on.heavyLoad | ms | – | 1309.5 / 2324.5 / 2324.5 (10, 34%) |
| recording.on.rttWithMutations | ms | – | 11 / 89.9 / 174 (100, 160%) |
| liveview.frameLatency | ms | – | 172.3 / 245.6 / 291.1 (40, 20%) |
| api.idle.GET /v1/sessions/{id} | ms | – | 10.5 / 24.7 / 35.1 (6564, –) |
| api.idle.GET /v1/sessions?status=RUNNING | ms | – | 11 / 25.4 / 35.6 (6284, –) |
| api.idle.POST /v1/contexts | ms | – | 13.9 / 29.9 / 41.4 (5087, –) |
| api.idle.GET /v1/contexts/{id} | ms | – | 11.5 / 26.8 / 38.3 (6000, –) |
| api.load10.GET /v1/sessions/{id} | ms | – | 8.7 / 25 / 44.4 (7288, –) |
| api.load10.GET /v1/sessions?status=RUNNING | ms | – | 9.6 / 26.8 / 46.2 (6658, –) |
| api.load10.POST /v1/contexts | ms | – | 11.4 / 30.7 / 52.8 (5651, –) |
| api.load10.GET /v1/contexts/{id} | ms | – | 9.2 / 28.4 / 48.9 (6684, –) |

| Single-value metric | local | openbase |
|---|---|---|
| throughput.sessionsPerMinute | 74 sessions/min | 40 sessions/min |
| concurrency.stoppedByHostGuard | 10 sessions | 20 sessions |
| concurrency.maxStable | 5 sessions {"steps":[1,5,10,15,20,25,30],"criteria":"no errors, CDP p95 < 500 ms, create p95 < 30 s"} | 15 sessions {"steps":[1,5,10,15,20,25,30],"criteria":"no errors, CDP p95 < 500 ms, create p95 < 30 s"} |
| recording.off.memMiB | – | 391 MiB |
| recording.on.memMiB | – | 465 MiB |
| replay.renderMs | – | 22 ms |
| replay.fidelity | – | 1 fraction {"shown":["ff0000","00ff00","0000ff","ffff00"],"seen":["ff0000","00ff00","0000ff","ffff00"],"videoSeconds":8.75,"recordedSeconds":8} |

Concurrency ramp (each step opens N sessions at once, loads /load/heavy in each, then sends 20 CDP probes per session):

| Provider | N | Stable | Errors | Create p95 ms | CDP p95 ms | Mem per session MiB | CPU per session % | Host free GiB |
|---|---|---|---|---|---|---|---|---|
| local | 1 | yes | 0 | 308 | 11.4 | 405 | 1.8 | 6.9 |
| local | 5 | yes | 0 | 1256 | 12.6 | 263 | 0.9 | 5.9 |
| openbase | 1 | yes | 0 | 2262 | 21.7 | 242 | 12.1 | 11.3 |
| openbase | 5 | yes | 0 | 4428 | 18.3 | 251 | 4.5 | 10.3 |
| openbase | 10 | yes | 0 | 6220 | 16.4 | 254 | 3 | 11.7 |
| openbase | 15 | yes | 0 | 9439 | 20.6 | 254 | 2.1 | 10.4 |

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host (no container, no gateway); OpenBase runs its Debian Chromium in a container behind the CDP gateway, so the browser versions differ.
- Agent-eval rates come from few runs per task; read the Wilson interval, not the point estimate.
