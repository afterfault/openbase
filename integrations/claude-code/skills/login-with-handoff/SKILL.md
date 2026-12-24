---
name: login-with-handoff
description: Get a browser session signed in to a site without handling the password yourself. Use when a task needs a logged-in page (a dashboard, an account, an admin panel) and the site needs SSO, two-factor, a CAPTCHA or credentials you do not have, or when the user says "log in for me", "I'll sign in" or "use my account". Reuses a saved login when one exists, otherwise hands the live browser to the person with a link and waits until they press Done.
---

# Sign in with a person's help

Never ask for, type or store a password, one-time code or cookie value
yourself. A person signs in; you use the session afterwards.

## 1. Reuse a saved login first

- `accounts_list` (connected accounts, by domain) or `contexts_list` (saved
  browser contexts). If one covers the site, `session_create contextId=<id>`
  and `navigate` to the page. `snapshot compact=true`: if you are signed in,
  you are done.

## 2. Hand off to the person

1. `session_create` (with `contextId=<name> persistContext=true` if the
   login should be kept for next time and the user agreed).
2. `navigate url=<the site's sign-in page>`.
3. `handoff message="Sign in to <site>, then press Done"`. It returns a link
   that expires (15 minutes by default).
4. Put the link in your reply, on a line of its own, with one sentence on
   what to do. Tool results are often folded away, so a link only in the tool
   result is easy to miss. On a machine with a screen the OpenBase MCP server
   has also opened it in the default browser. In Claude Code the
   `/openbase view` pane shows the same browser live, and its Take control
   button lets them type into it from here.
5. `wait_for_human handoffId=<id>`: blocks until they press Done or the
   timeout, and returns their note.
6. `snapshot compact=true`: the page changed under you. Check you are signed in
   (an account menu, the user's name, no sign-in form).

If the wait times out, say so and offer a new link; do not retry silently.

## 3. Keep the login (only if asked)

With `persistContext=true` the profile is saved when the session ends
(`session_release`). `account_connect` and `account_wait` do the same as a
dedicated sign-in flow that saves a connected account.

## Never

- Solve or bypass CAPTCHAs or bot checks.
- Print cookies, tokens or passwords in your answer.
- Approve purchases, sends or deletes the user did not ask for.
