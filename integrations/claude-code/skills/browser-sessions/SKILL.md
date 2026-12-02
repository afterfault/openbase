---
name: browser-sessions
description: General rules for OpenBase browser sessions in Claude Code - opening and closing sessions, saved logins (contexts), forks, safe-action holds, handoff, and reading console and network. Use for browser work that none of the more specific openbase skills covers (verify-ui-change, test-user-flow, login-with-handoff, prove-it-for-a-pr, check-page-responsive, debug-in-browser, signup-with-inbox), such as reading or extracting data from a web page, filling a one-off form, or working inside a saved login.
---

# Using OpenBase

OpenBase gives you real Chromium sessions through the `openbase` MCP server
(tools such as `session_create`, `navigate`, `snapshot`, `click`,
`screenshot`, `session_release`). Each session is a separate browser on the
OpenBase server, not on this machine. Full tool reference:
[docs/mcp.md](https://github.com/afterfault/openbase/blob/main/docs/mcp.md).

If the tools are missing or every call fails with "cannot reach OpenBase",
the server is not running or not connected: `openbase up`, then
`openbase connect --check claude-code` (see
[docs/agents/SETUP.md](https://github.com/afterfault/openbase/blob/main/docs/agents/SETUP.md)).

## The loop

1. **Open one session** with `session_create`. It becomes the *current*
   session, so later tools need no `sessionId`. Note the id it returns.
2. **Go somewhere** with `navigate url=...`.
3. **Read before you act.** `snapshot` returns the accessibility tree with refs
   like `[ref=e42]`; `snapshot compact=true` is about a third of the size and
   enough for most pages. Use `extract` (Markdown or text) when you need the
   page's words, not its controls. Take a `screenshot` when layout or images
   matter; it costs more context than a snapshot.
4. **Act by ref**: `click ref=e42`, `type`, `fill` (several fields in one
   call), `select_option`, `press`, `scroll`, `hover`, `drag` (onto a
   `targetRef`, or by `dx`/`dy` for sliders). Refs stay valid while
   the element exists, across snapshots. Use a CSS `selector` only when there is
   no ref.
5. **Wait on purpose**: after an action that loads something, `wait_for` a
   text or selector instead of taking snapshots in a loop.
6. **Check the result** (next section), then **close**: `session_release`.

Rules that save time:

- Re-snapshot after anything that changes the page; old refs to removed
  elements fail.
- Several tabs: `tabs` (list, open, switch, close). Page tools take `tab`;
  the default is the active tab.
- Pop-ups and `alert`/`confirm` dialogs: `handle_dialog`.
- Files: `upload_file` into a file input; `downloads` lists what the page
  downloaded.
- `evaluate` (run JavaScript in the page) is off unless the operator turned
  it on for the project. Do not plan around it.

## Reading console and network

- `console_logs`: messages and uncaught exceptions from the page. Read it
  whenever something looks broken; the cause is often there.
- `network_requests`: what the page fetched, with status codes. Use it to
  find a failing API call (4xx/5xx) behind an empty list or a spinner.
- `explain_slow`: where a slow load spent its time (network by phase and
  host, main thread, browser). Create the session with `wireTiming: true` for
  per-phase network timing.
- `perf_trace`: TTFB, FCP, LCP, CLS and long tasks for one page load, with a
  HAR file.

## Saved logins (contexts)

A context holds a browser profile (cookies and site storage), so a session can
start already signed in.

- A person saves one with `openbase login https://site.example/login`; it
  opens a live view, they sign in and press Done. `openbase contexts list`
  shows the saved contexts and their ids. Do not run `openbase login`
  yourself unless a person is there to sign in.
- Start a session in it: `session_create contextId=<id>`. This reads the
  profile; nothing you do is written back.
- `persistContext: true` saves the profile back when the session ends. Use it
  only when the task is to change the saved state (for example, to refresh an
  expired login). Only one persisting session can hold a context at a time.
- Never print, copy or paste cookie values or passwords into your answer.

## Forks

A fork is a new session that starts with a running session's cookies, open
tabs and each tab's localStorage and sessionStorage, while the source keeps
running. Use forks to try several paths from the same signed-in state at once.
There is no MCP tool for it; it is a REST call:

```sh
curl -fsS -X POST "$OPENBASE_URL/v1/sessions/$SESSION_ID/fork" \
  -H "Authorization: Bearer $OPENBASE_API_KEY" -H "Content-Type: application/json" \
  -d '{"count": 3}'
```

It answers with the new session ids; switch between them with `session_use`
and release each one when done. Forks run on the Docker runtime, never record
and never save a context. IndexedDB, service workers and iframe storage are not
copied, so a site that keeps its login there is signed out in the fork. Only
fork when `OPENBASE_URL` and `OPENBASE_API_KEY` are set in your environment;
never read key files to get them.

## Verifying a change

When you changed a web UI, show that it works rather than saying so:

- `check_page url=...`: loads the page at mobile, tablet and desktop sizes and
  reports console errors, exceptions, failed requests, horizontal overflow,
  low contrast and accessibility problems, with a screenshot per size. Run it
  on every page you touched.
- `visual_baseline_save` before the change and `visual_compare` after it, for
  pixel diffs with a red-marked diff image.
- `record_flow`: runs a list of steps while recording an MP4, a GIF and a
  screenshot per step. Put the links in your report or PR.
- `openbase verify CHECK_FILE --url URL` (CLI): a YAML list of claims and
  steps, for checks that should also run in CI. See
  [docs/verify.md](https://github.com/afterfault/openbase/blob/main/docs/verify.md).
- `run_start task=...` and `run_end status=passed|failed` group your calls
  into one run on the dashboard, next to the session's recording.

Testing a dev server on this machine: `localhost` inside a session is the
session itself. Call `tunnel_open port=3000`: it opens a tunnel from this
machine and attaches it to the current session. Then open
`http://localhost:3000` in the session.

## Safe-action holds

For work inside a real account (orders, email, settings), create the session
with safe actions on:

```json
{"safeActions": {"mode": "hold"}}
```

Every state-changing request (form posts, purchases, sends, deletes) is then
stopped in the browser before it leaves. The page waits; nothing has happened
yet. The click (or other action) that caused it returns at once with
`request held: <action id> ...`; the next call to the session says if it timed
out or someone else decided it.

- `list_pending_actions` shows what each held request would do, with a
  screenshot of the page when it was held.
- `decide_action decision=reject` (or `reject_action`) refuses one: it is
  never sent, and a held page load shows a "Request blocked" page.
- `decide_action decision=approve` (or `approve_action`) releases one exactly as the page made it. It works only
  when the session was created with `mcpApprove: true`, and even then ask the
  user first and quote what the action does. Never approve something the user
  did not ask for.
- `mode: "block"` refuses every state-changing request outright; use it for
  read-only tasks in a real account.

See [docs/safe-actions.md](https://github.com/afterfault/openbase/blob/main/docs/safe-actions.md).

## Handing off to the person

Some steps need a human: a login with SSO or two-factor, a CAPTCHA, a payment
confirmation, a judgement call.

1. `handoff message="Sign in with your work account, then press Done"`
   returns a link that expires (default 15 minutes). Give it to the user with
   one sentence on what to do.
2. `wait_for_human handoffId=...` blocks until they press Done (or the timeout)
   and returns their note.
3. `snapshot` again: the page has changed under you.

Do not try to solve CAPTCHAs or bot challenges yourself, and do not guess
passwords. Hand off, or stop and report what blocked you. `live_view` gives a
plain watch-and-control link when no Done step is needed.

## Test mail

`inbox_create` returns a real address for signup and password-reset flows;
`inbox_messages inbox=<address> waitSeconds=30` returns the mail and the links
in it. Inboxes expire after a day by default.

## Closing sessions

- `session_release` as soon as you are done. Sessions also end at their
  timeout, but an idle one still holds a browser until then.
- Before you finish, `sessions_list status=RUNNING` and release the sessions
  you opened. Leave other people's sessions alone.
- `recording` returns the session's recording once the session has ended; link it
  when someone needs to see what happened.

## Stealth and personal mode

If the server's `session_create` offers a stealth or personal browsing mode,
use it only when the user asks for it or the task is to act as the user on
sites they already use, and never to get around a site's terms or a block the
site put up on purpose. Without it, report a site that blocks automated
browsers as blocked; do not retry with tricks.

## Reporting

End with what you checked and how: the session id, the pages, what you saw
(quote the error lines from `console_logs` or the failed request from
`network_requests`), and links to screenshots, or recordings.
Artifact links work without an API key for 24 hours.
