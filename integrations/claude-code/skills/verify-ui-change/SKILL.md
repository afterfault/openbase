---
name: verify-ui-change
description: Check a frontend change in a real browser before calling it done. Use right after editing UI code (components, pages, CSS, layout, styles, templates) or when the user asks to check that a page looks right, still works, renders, or "didn't break anything" - for example "I changed the navbar, check it looks right" or "make sure the settings page still loads". Opens the page in an OpenBase session, looks for console errors, failed requests and layout problems, and takes a screenshot as evidence.
---

# Verify a UI change

Show that the change works in a browser; do not infer it from the diff.

## 1. Find the page

- Work out which URL shows the change: the route of the component you edited,
  or the page the user named. Read the router or the framework's pages folder
  if you are not sure.
- Is a dev server running? Look for the port in `package.json` scripts,
  `vite.config.*`, `next.config.*` or the terminal output. If none is
  running, start it in the background (`bun run dev`, `npm run dev`, ...)
  and wait until it prints its URL.

## 2. Reach a local dev server

Sessions run on the OpenBase server, so `localhost` inside a session is the
session, not this machine. For a dev server on this machine:

1. Run `openbase tunnel <port>` here, in the background.
2. `session_create`, then `tunnels_list` and `tunnel_attach` (pass
   `tunnelId` when more than one tunnel is open).
3. Open `http://localhost:<port>/...` in the session.

A public or staging URL needs no tunnel.

## 3. Look at the page

1. `session_create` (skip if a session is already current).
2. `navigate url=<page>`.
3. `snapshot compact=true`: is the element you changed there, with the
   right text and role? Note its ref.
4. `screenshot` of the viewport, or `screenshot ref=<ref>` for just the
   changed element. Look at it: spacing, alignment, overlap, cut-off text,
   wrong colours, missing icons.
5. `console_logs`: any error or uncaught exception is a finding.
6. `network_requests failedOnly=true`: a failed request (status 400 and up,
   or one that never completed) behind the change is a finding.
7. If the change has behaviour (a menu opens, a form submits), do it once by
   ref with `click` / `fill` and `snapshot` again to see the result.
8. For layout changes, `check_page url=<page>` reports mobile, tablet and
   desktop problems in one call (horizontal overflow, contrast, accessibility).

## 4. Fix or report

- If you find a problem you caused, fix it and run steps 3.2 to 3.6 again.
- Release the session with `session_release` when you are done.
- Report: the URL, what you checked, what you saw (quote the console error or
  the failing request), and the screenshot link or the `check_page` result.
  Say plainly if something could not be checked and why.
