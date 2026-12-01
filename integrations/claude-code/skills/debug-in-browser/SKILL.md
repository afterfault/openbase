---
name: debug-in-browser
description: Find out why a web page is broken, blank, slow or behaving wrongly by looking at it in a real browser. Use when the user reports a front-end bug, a blank or white screen, an infinite spinner, a button that does nothing, a form that will not submit, a page that loads slowly, a hydration or JavaScript error, or asks to "see what the browser says". Reproduces it in an OpenBase session and reads the console, the network requests and the page before proposing a fix.
---

# Debug in the browser

Reproduce first, then read the evidence, then fix. Do not guess from the code
alone when the browser can tell you.

## 1. Reproduce

1. `session_create` (tunnel for a local dev server: `openbase tunnel <port>`,
   `tunnels_list`, `tunnel_attach`).
2. `navigate url=<page>` and repeat the user's steps by ref (`snapshot
   compact=true`, then `click`, `fill`, ...).
3. `screenshot` the broken state.

If it does not reproduce, say so and ask what is different (account, data,
browser size) before changing code.

## 2. Read the evidence

- `console_logs`: errors and uncaught exceptions, with their source lines.
  Most blank screens and dead buttons are here.
- `network_requests` (`failedOnly=true` to narrow it): look for 4xx and 5xx
  responses, requests that never finish, CORS failures, and the API call behind an empty list. Note the
  method, URL and status.
- `snapshot`: is the element there but hidden, disabled, covered or without
  an accessible name? An element tool's error also names what covers a control.
- Slow pages: `explain_slow` (where the time went, by network phase and host,
  main thread and browser) or `perf_trace url=<page>` (TTFB, FCP, LCP, CLS,
  long tasks, and a HAR file).

## 3. Fix and confirm

1. Trace the evidence to the code (the stack frame, the failing endpoint's
   handler) and fix the cause.
2. Reload (`navigate url=reload`), repeat the steps, and
   read `console_logs` and `network_requests` again: the error must be gone.
3. `session_release`.

## Report

The cause in one sentence, the evidence (quoted console line or the failing
request with its status), the fix, and what you saw after it.
