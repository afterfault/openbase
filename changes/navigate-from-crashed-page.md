### Crash recovery

- A tab whose page crashes each time it loads (for example one that runs out of memory) can be sent to another page. `navigate` to a URL, `back` and `forward`, and the other tools that open a page in the tab (`perf_trace`, `visual_baseline_save` and `visual_compare` with a `url`, `check_page` with `inTab`, `record_flow` starting with `navigate`) no longer reload the crashed page before they run, which crashed the tab again during the call and failed it. Their result says the page crashed and was not reloaded. `openbase b goto`, `back` and `forward` do the same.
- A page that crashes again within 30 seconds of being reloaded after a crash is not reloaded on the next call: the tab is left on `about:blank`, and the result says so and to navigate to another page.
