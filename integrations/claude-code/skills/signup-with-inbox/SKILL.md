---
name: signup-with-inbox
description: Test a sign-up, email verification, magic-link login, invite or password-reset flow with a real throwaway email inbox. Use when a flow sends an email the test must read - "test sign-up end to end", "check the verification email arrives", "try the forgot-password flow", "does the invite link work". Creates an OpenBase test inbox, signs up with it in a browser session, waits for the mail and follows its link.
---

# Sign up with a test inbox

OpenBase test inboxes receive mail on the server's SMTP listener. They work
when the app under test sends its mail there: point the app's SMTP settings at
OpenBase (with `openbase up` that is `127.0.0.1:2525`), or use a server whose
inbox domain receives mail from the internet. If `inbox_create` is not in your
tool list, the server has no inbox configured: say so and stop.

## Steps

1. `inbox_create`: returns a fresh address. Note it.
2. `session_create` (tunnel for a local dev server: `openbase tunnel <port>`,
   `tunnels_list`, `tunnel_attach`), then `navigate url=<sign-up page>`.
3. `snapshot compact=true`, then `fill fields=[...]` with the inbox address
   and test data, and submit by ref.
4. `inbox_messages inbox=<address> waitSeconds=30`: returns each message's
   sender, subject, text and links, newest first. No mail after the wait is a
   finding: check the app's mail settings and logs before trying again.
5. `navigate url=<verification or reset link from the mail>`.
6. `snapshot compact=true` (or `extract`): confirm the account is verified,
   signed in, or the reset form is shown, as the flow promises.
7. `session_release`.

## Report

Pass or fail per step, the subject and sender of the mail, how long it took to
arrive, and a screenshot of the final page. Never paste one-time codes or
reset tokens into your answer beyond what the user needs.
