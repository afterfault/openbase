# OpenBase benchmark results

Generated 2026-11-25T07:23:20.359Z by bench/src/report.ts from the raw rows in results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.

## Setup

- Commit(s): fac2e8c5c591
- Machine: os linux 6.8.0-138-generic, cpu Intel(R) Xeon(R) Platinum 8280 CPU @ 2.70GHz, cores 8, memGiB 62.8, freeGiBAtStart 14.1, node v22.22.2, docker 29.1.3
- local: Chrome/159.0.8154.6 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/159.0.0.0 Safari/537.36)
- openbase: Chrome/156.0.8078.79 (Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36)
- Runs between 2026-11-25T06:54:53.511Z and 2026-11-25T07:15:10.284Z

## Deterministic suite

local: 24/28 cases passed, 6 skipped (capability not offered); openbase: 34/34 cases passed.

| Case | Area | local | openbase |
|---|---|---|---|
| frames.oopif | frames | pass (1.1 s) | pass (3.8 s) |
| dom.shadow | dom | pass (1.3 s) | pass (5.2 s) |
| spa.routing | spa | pass (3.0 s) | pass (4.6 s) |
| net.websocket | network | pass (0.5 s) | pass (1.5 s) |
| net.sse | network | pass (1.1 s) | pass (2.3 s) |
| net.service-worker | network | pass (0.7 s) | pass (2.4 s) |
| files.upload-large | files | pass (1.6 s) | pass (4.2 s) |
| files.download-large | files | pass (3.5 s) | pass (10.7 s) |
| files.download-http | files | fail | pass (3.2 s) |
| files.download-many | files | fail | pass (7.5 s) |
| tabs.popups | tabs | pass (7.8 s) | pass (9.8 s) |
| dialogs.alert-confirm-prompt | dialogs | pass (0.6 s) | pass (3.8 s) |
| dialogs.beforeunload | dialogs | pass (1.0 s) | pass (4.7 s) |
| perm.geolocation | permissions | pass (0.6 s) | pass (2.4 s) |
| perm.clipboard | permissions | pass (0.6 s) | pass (2.3 s) |
| input.drag-drop | input | pass (0.6 s) | pass (2.5 s) |
| render.canvas-webgl | render | fail | pass (2.4 s) |
| media.video-autoplay | media | pass (3.0 s) | pass (4.8 s) |
| security.csp-strict | security | pass (1.7 s) | pass (3.4 s) |
| security.http-auth | security | pass (0.4 s) | pass (2.3 s) |
| state.context-persist | state | pass (1.3 s) | pass (5.4 s) |
| net.proxy-auth | network | skip | pass (1.7 s) |
| resilience.renderer-crash | resilience | pass (0.6 s) | pass (2.5 s) |
| lifecycle.reconnect-keepalive | lifecycle | skip | pass (11.0 s) |
| lifecycle.disconnect-ends | lifecycle | skip | pass (6.9 s) |
| lifecycle.timeout | lifecycle | skip | pass (60.2 s) |
| isolation.concurrent | isolation | pass (2.4 s) | pass (3.3 s) |
| cdp.network-fetch | cdp | pass (1.2 s) | pass (2.5 s) |
| cdp.emulation | cdp | pass (0.5 s) | pass (1.4 s) |
| cdp.input | cdp | pass (0.8 s) | pass (1.8 s) |
| stealth.fingerprint | stealth | fail | pass (1.4 s) |
| liveview.screencast | liveview | skip | pass (1.4 s) |
| recording.replay | recording | skip | pass (6.3 s) |
| tabs.many | tabs | pass (5.1 s) | pass (12.5 s) |

Failures and errors:

- **files.download-http** on local (2 of 2): timed out after 40000 ms: downloads
- **files.download-many** on local (2 of 2): timed out after 90000 ms: downloads
- **render.canvas-webgl** on local (2 of 2): no WebGL context
- **stealth.fingerprint** on local (2 of 2): navigator.webdriver=true; HeadlessChrome in UA

Observations recorded by the cases (not pass/fail):

- popupWithoutGesture: local "blocked"; openbase "blocked"
- unmutedAutoplayBlocked: local true; openbase true
- webglRenderer: local null; openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- sessionCookiePersisted: local false; openbase true
- endAfterDisconnectMs: openbase 5083
- endedAfterMs: openbase 60141.287353515625
- releaseMs: openbase 1014
- contextReuseWaitMs: local 109; openbase 1267
- iframeTargets: local 2; openbase 2
- softwareRenderer: openbase "ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)"
- stageMs: local 151; openbase 1366
- browserToServerMs: local 483; openbase 543
- replayReadyMs: openbase 3
- allLoadedMs: local 4369; openbase 10912

## Performance

p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.

| Metric | Unit | local p50 / p95 / p99 (n, CV) | openbase p50 / p95 / p99 (n, CV) |
|---|---|---|---|
| create.cold.total | ms | 291.1 / 404 / – (50, 20%) | 1272.4 / 1934.3 / – (50, 17%) |
| create.cold.api | ms | 164.1 / 254.4 / – (50, 21%) | 1261.2 / 1904.7 / – (50, 17%) |
| create.cold.connect | ms | 88 / 169.1 / – (50, 35%) | 8.2 / 46.5 / – (50, 97%) |
| create.cold.firstCommand | ms | 37.5 / 70.5 / – (50, 34%) | 2.9 / 16.9 / – (50, 108%) |
| create.cold.toFirstPageLoad | ms | 422.8 / 662.4 / – (50, 20%) | 1446.6 / 2065.2 / – (50, 15%) |
| create.warm.connectToFirstCommand | ms | 2.7 / 6.3 / – (50, 168%) | 6.4 / 15.8 / – (50, 54%) |
| cdp.rtt.browser | ms | 0.3 / 0.8 / 2.7 (500, 111%) | 0.8 / 3.2 / 5.6 (500, 145%) |
| cdp.rtt.page | ms | 0.5 / 1.6 / 3.2 (500, 89%) | 1.2 / 4.6 / 7.6 (500, 78%) |
| cdp.rtt.page1MiB | ms | 28.5 / 37 / – (50, 13%) | 55.8 / 76.2 / – (50, 20%) |
| pageload.simple.wall | ms | 17.6 / 28.8 / – (40, 29%) | 99.3 / 134.9 / – (40, 25%) |
| pageload.simple.inPage | ms | 10.6 / 17.4 / – (40, 25%) | 66.7 / 103.1 / – (40, 28%) |
| pageload.heavy.wall | ms | 440.7 / 794.3 / – (40, 47%) | 1477.3 / 3123.5 / – (40, 49%) |
| pageload.heavy.inPage | ms | 412.4 / 787.4 / – (40, 48%) | 1457.4 / 3099.8 / – (40, 49%) |
| throughput.cycle | ms | 2407.2 / 3614.5 / 3948.7 (137, 25%) | 5005.6 / 5930.4 / – (72, 10%) |
| recording.off.heavyLoad | ms | – | 529.5 / 951 / – (20, 36%) |
| recording.off.rttWithMutations | ms | – | 3.4 / 48.2 / 97.6 (200, 242%) |
| recording.on.heavyLoad | ms | – | 713.3 / 1090.5 / – (20, 30%) |
| recording.on.rttWithMutations | ms | – | 3.6 / 40 / 103.6 (200, 211%) |
| liveview.frameLatency | ms | – | 65.9 / 82 / – (40, 16%) |
| api.idle.GET /v1/sessions/{id} | ms | – | 5.2 / 10.4 / 14.4 (13810, –) |
| api.idle.GET /v1/sessions?status=RUNNING | ms | – | 5.3 / 10.6 / 14.4 (13418, –) |
| api.idle.POST /v1/contexts | ms | – | 6.6 / 12.6 / 17 (10779, –) |
| api.idle.GET /v1/contexts/{id} | ms | – | 5.2 / 10.3 / 14.2 (13923, –) |
| api.load10.GET /v1/sessions/{id} | ms | – | 5.6 / 12.5 / 18.8 (12298, –) |
| api.load10.GET /v1/sessions?status=RUNNING | ms | – | 5.9 / 13.1 / 19.6 (11556, –) |
| api.load10.POST /v1/contexts | ms | – | 7.1 / 15.1 / 23.3 (9537, –) |
| api.load10.GET /v1/contexts/{id} | ms | – | 5.5 / 12.2 / 18.6 (12426, –) |

| Single-value metric | local | openbase |
|---|---|---|
| throughput.sessionsPerMinute | 137 sessions/min | 72 sessions/min |
| concurrency.stoppedByHostGuard | 20 sessions | 20 sessions |
| concurrency.maxStable | 15 sessions {"steps":[1,5,10,15,20,25,30],"criteria":"no errors, CDP p95 < 500 ms, create p95 < 30 s"} | 15 sessions {"steps":[1,5,10,15,20,25,30],"criteria":"no errors, CDP p95 < 500 ms, create p95 < 30 s"} |
| recording.off.memMiB | – | 644 MiB {"method":"PSS of the session's process tree"} |
| recording.on.memMiB | – | 672 MiB {"method":"PSS of the session's process tree"} |
| replay.renderMs | – | 1014 ms |
| replay.fidelity | – | 0 fraction {"shown":["ff0000","00ff00","0000ff","ffff00"],"seen":["00ff00","0000ff","ffff00"],"videoSeconds":9,"recordedSeconds":8} |

Concurrency ramp (each step opens N sessions at once, loads /load/heavy in each, then sends 20 CDP probes per session):

| Provider | N | Stable | Errors | Create p95 ms | CDP p95 ms | Mem per session MiB (tree PSS) | Chromium only MiB | CPU per session % | Host free GiB |
|---|---|---|---|---|---|---|---|---|---|
| local | 1 | yes | 0 | 165 | 4.9 | 420 | 420 | 1.4 | 13.5 |
| local | 5 | yes | 0 | 374 | 4.4 | 265 | 265 | 0.5 | 12.1 |
| local | 10 | yes | 0 | 1941 | 11.1 | 241 | 239 | 1.8 | 11.2 |
| local | 15 | yes | 0 | 5351 | 18.2 | 224 | 224 | 2.6 | 9.3 |
| openbase | 1 | yes | 0 | 2084 | 11.4 | 443 | 415 | 1.8 | 12.9 |
| openbase | 5 | yes | 0 | 3540 | 9.3 | 280 | 262 | 1.5 | 11.7 |
| openbase | 10 | yes | 0 | 6404 | 39 | 253 | 235 | 0.9 | 10.3 |
| openbase | 15 | yes | 0 | 8975 | 30.7 | 244 | 226 | 0.9 | 10 |

## Agent eval

Success rate with two 95% intervals. Wilson treats every run as independent. The task bootstrap resamples whole tasks (10,000 resamples, fixed seed), so it also counts how much the rate depends on which tasks are in the set; it is the honest one for comparing providers. Cost is the mean estimated USD per run from token counts (a lower bound when a run's usage is partial or unknown); duration is the mean wall time.

| Runner | Model | Provider | Pass | Rate (95% Wilson) | 95% task bootstrap | Mean cost $ | Mean duration s |
|---|---|---|---|---|---|---|---|
| browser-use | anthropic/claude-haiku-5-5 | local | 71/80 | 89% (80%–94%) | 79%–98% | 0.0016 | 34.0 |
| browser-use | anthropic/claude-haiku-5-5 | openbase | 71/80 | 89% (80%–94%) | 79%–98% | 0.0014 | 29.6 |
| oracle | null | local | 21/22 | 95% (78%–99%) | 84%–100% | 0.0000 | 3.0 |
| oracle | null | openbase | 37/39 | 95% (83%–99%) | 83%–100% | 0.0000 | 8.5 |
| stagehand | anthropic/claude-haiku-5-5 | local | 44/78 | 56% (45%–67%) | 32%–80% | 0.0140 | 52.0 |
| stagehand | anthropic/claude-haiku-5-5 | openbase | 53/80 | 66% (55%–76%) | 45%–85% | 0.0148 | 48.7 |

Per task (passes / runs):

| Task | browser-use/local | browser-use/openbase | oracle/local | oracle/openbase | stagehand/local | stagehand/openbase |
|---|---|---|---|---|---|---|
| checkout-reconnect | 5/5 | 5/5 | 1/1 | 2/2 | 4/5 | 5/5 |
| cookie-banner-search | 5/5 | 4/5 | 1/1 | 2/2 | 5/5 | 4/5 |
| download-invoice | 4/5 | 5/5 | 1/1 | 2/2 | 5/5 | 5/5 |
| form-validation-datepicker | 4/5 | 3/5 | 1/1 | 2/2 | 0/5 | 5/5 |
| fx-blocked-popup-invoice | 5/5 | 5/5 | 2/2 | 3/3 | 5/5 | 5/5 |
| fx-cheapest-multitab | 5/5 | 5/5 | 2/2 | 3/3 | 0/5 | 0/5 |
| fx-crash-recovery | 3/5 | 3/5 | 2/2 | 3/3 | 0/5 | 0/5 |
| fx-iframe-shadow-checkout | 5/5 | 5/5 | 2/2 | 3/3 | 5/5 | 3/5 |
| fx-login-otp-context | 5/5 | 5/5 | 2/2 | 3/3 | 0/4 | 5/5 |
| fx-report-download-verify | 3/5 | 2/5 | 2/2 | 4/4 | 0/4 | 0/5 |
| hn-top-story | 5/5 | 5/5 | 1/1 | 2/2 | 5/5 | 5/5 |
| infinite-scroll | 2/5 | 5/5 | 0/1 | 2/2 | 0/5 | 2/5 |
| login-saved-context | 5/5 | 4/5 | 1/1 | 0/2 | 5/5 | 4/5 |
| nested-frames | 5/5 | 5/5 | 1/1 | 2/2 | 5/5 | 5/5 |
| shadow-dom | 5/5 | 5/5 | 1/1 | 2/2 | 0/5 | 0/5 |
| upload-file | 5/5 | 5/5 | 1/1 | 2/2 | 5/5 | 5/5 |

Failure categories: grader_mismatch 63, agent_error 5, site_changed 4, timeout 10.

Total estimated model spend in these rows: $2.52.

## Known variance and limits

- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.
- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.
- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.
- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.
