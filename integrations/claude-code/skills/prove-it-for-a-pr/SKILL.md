---
name: prove-it-for-a-pr
description: Record proof that a change works and put it in a pull request. Use when the user asks for evidence, a demo, a recording, screenshots or a GIF of a feature or fix, wants to "prove it works", or is opening or updating a PR for a UI or behaviour change. Records the flow in an OpenBase session (MP4, GIF and a screenshot per step), checks the pages, and writes a short proof section with the links.
---

# Prove it for a PR

Reviewers trust what they can watch. Record the change working, then link it.

## 1. Decide what to show

One flow that shows the change from the user's side, three to eight steps:
open the page, do the thing, see the result. For a fix, show the case that
used to break. Use a local dev server through a tunnel if the change is not
deployed (`openbase tunnel <port>`, `tunnels_list`, `tunnel_attach`; see
the verify-ui-change skill).

## 2. Record it

1. `session_create`.
2. `record_flow` with the steps and a short caption for each, for example
   navigate to the page, click the new button, wait for the result text. It
   returns links to an MP4, a GIF and a screenshot per step.
3. If a step fails, the recording shows it: fix the code and record again. Do
   not put a failing recording in a PR as proof.
4. For layout changes, add `check_page url=<page>` (mobile, tablet, desktop
   screenshots and problems) or `visual_compare` against a baseline saved
   before the change (`visual_baseline_save`).
5. `session_release`.

For checks that should also run in CI, the `verify_run` tool (or
`openbase verify CHECK_FILE --url URL`) runs a YAML check file and returns a
proof bundle; see docs/verify.md.

## 3. Put it in the PR

Add a section like this to the PR description (with `gh pr edit --body-file`
or in the body you are writing):

```markdown
## Proof

Recorded with OpenBase against <URL> at <commit>.

- Flow: <one line> - [video](<mp4 link>) · ![flow](<gif link>)
- Checked: no console errors, no failed requests; check_page clean at 375, 768 and 1280 px
```

Artifact links work without an API key for 24 hours. For a PR that stays open
longer, download the GIF (`download=1` on the link) and attach it to the PR.
