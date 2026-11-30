---
name: test-user-flow
description: Test a user flow end to end in a real browser and report pass or fail per step. Use when the user asks to test, try, click through or QA a flow such as sign-up, login, checkout, search, onboarding, a form or a multi-page wizard, on a local dev server or a deployed site, or asks "does the checkout still work?". Drives an OpenBase session step by step, checks each result, and records a run with screenshots.
---

# Test a user flow

## Plan the flow

Write the steps down first, each with what should be true after it:

1. Open `/signup` - the form shows Email, Password and a Sign up button.
2. Fill the form and submit - the page goes to `/welcome` and greets the user.

Use test data, never a real person's account, unless the user gave you one.
For a local dev server, attach a tunnel first (see the verify-ui-change skill:
`openbase tunnel <port>`, `tunnels_list`, `tunnel_attach`).

## Run it

1. `run_start task="<flow name>"`: every call after it is recorded as a step
   with a screenshot, next to the session recording in the dashboard.
2. `session_create`, then `navigate url=<start page>`.
3. For each step:
   - `snapshot compact=true` and find the control by its role and name.
   - Act by ref: `click ref=...`, `fill fields=[...]` (several fields in one
     call), `type`, `select_option`, `press key=Enter`.
   - Wait on purpose: `wait_for text="..."` or `wait_for url=...` after an
     action that loads something, instead of taking snapshots in a loop.
   - Check the expected result with `snapshot` or `extract`. If it does not
     hold, take a `screenshot`, read `console_logs` and
     `network_requests`, and stop the flow there: that step failed.
4. `run_end status=passed` or `run_end status=failed outcome="<step and reason>"`.
5. `session_release`.

## Rules

- Re-snapshot after anything that changes the page; refs of removed elements
  fail.
- Dialogs (`alert`, `confirm`): `handle_dialog`. Pop-up windows: `tabs`.
- A CAPTCHA, SSO or two-factor step needs a person: use the login-with-handoff
  skill. Do not try to get around it.

## Report

A table of steps with pass or fail, the failing step's evidence (quoted
console error, failed request with its status, screenshot link), and the run
and recording links from `run_end` and `recording`.
