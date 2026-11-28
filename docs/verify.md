<!--
SPDX-FileCopyrightText: 2026 Afterfault
SPDX-License-Identifier: AGPL-3.0-only
-->

# Verify: proof that a change works, before anyone reads the code

When an agent changes something that acts inside your users' logged-in
accounts (a checkout, a settings page, an integration that posts on their
behalf), a reviewer reading the diff has to imagine what the browser will do.
`openbase verify` runs the flow in a real OpenBase browser session and writes
down what happened: a screenshot at each step you name, how long each step
took, what the page logged as an error, which requests failed, and a link to
the session's recording. Reviewers check that proof first and read the code
second.

The same check runs from a laptop, from an agent's tool call, or in CI, where
the [GitHub Action](#github-action) posts the result on the pull request.

## A check file

A check is a short YAML (or JSON) list of steps. Each `claim:` starts a claim,
a sentence the run proves true or false; the steps after it, up to the next
claim, are its evidence.

```yaml
name: Saved card at checkout
url: https://preview.example.com/   # or pass --url
viewport: {width: 1280, height: 800}
failOn: {consoleErrors: true, failedRequests: true}
notShown: [Safari, mobile layout]
steps:
  - claim: Signing in works
    goto: /login
  - fill: {selector: "#email", value: qa@example.com}
  - fill: {selector: "#password", env: QA_PASSWORD}
  - click: "button[type=submit]"
  - expect: {text: Your orders}
  - claim: Checkout shows the saved card
    goto: /checkout
  - expect: {selector: ".card-last4", text: "4242"}
  - screenshot: checkout
  - claim: An expired card asks for an update
    click: "#use-expired"
    timeout: 5s
  - expect: {text: Update your card}
  - expect: {selector: ".spinner", absent: true}
  - screenshot: expired
```

| Step | What it does |
| --- | --- |
| `goto: PATH_OR_URL` | Opens a page, relative to the target URL, and waits for it to load. A response of 400 or more fails the step. |
| `click: SELECTOR` | Waits for the element to be visible, scrolls to it and clicks it. |
| `fill: {selector, value}` or `{selector, env}` | Types into a field. `env` reads the value from an environment variable named with `--env`. |
| `expect: {selector, text, absent}` | Waits until the selector matches a visible element (containing `text`, when given), or until the text is on the page; with `absent: true`, until it is gone. |
| `screenshot: NAME` | Saves `NAME.png`. Names are lower case, digits and dashes. |
| `wait: DURATION` | Waits, up to `1m`. |
| `script: {run: [PROGRAM, ARGS...]}` | Runs a program against the same browser: see [Scripts](#scripts-playwright-or-puppeteer). |

Every step also takes `name:` (its label in the proof) and `timeout:` (default
`15s`, at most `5m`; scripts default to `2m`, at most `15m`). Steps that wait
poll the page, so they ride out a navigation in progress.

The file is parsed strictly: an unknown field, a key given twice, a second YAML
document, a step with two actions or none, and durations written as bare
numbers are refused with the line at fault, so a typo can't turn a check into
one that passes without checking anything. Field names are case-sensitive:
`Text:` or `URL:` is refused, not read as `text:` or `url:`.

## Running it

```sh
export OPENBASE_URL=https://openbase.internal.example.com OPENBASE_API_KEY=...
openbase verify checkout.yml --url https://pr-142.preview.example.com/ --env QA_PASSWORD
```

It prints a line per step and per claim, and writes `./proof` (`--out` to
change it). `--json` prints the result as JSON instead. `--sha` names the
commit the proof is for; it defaults to `git rev-parse HEAD`.

| Exit | Meaning |
| --- | --- |
| 0 | Every claim passed. |
| 1 | A claim failed. The proof is written, with `failure.png` showing the page when it failed; the steps after the failure are marked skipped. |
| 2 | The check file or the flags are wrong. Nothing ran. |
| 3 | The check could not run: the server, the session or the proof folder. |
| 4 | The proof was refused because a file in it looked like it held a secret. Nothing is written. |

### What it refuses to do without being told

- **Leave the target's origin.** `goto` opens pages on the target URL's origin
  only (scheme, host and port). Add another with `--allow-origin
  https://login.example.com` (repeatable); wildcards are refused. A redirect,
  a link or the page's own script can still take the browser elsewhere, so a
  `fill` step that types an `env` value checks the page's origin again just
  before typing, and fails the step instead of typing it on any other origin.
- **Type environment variables.** A `fill` step's `env` must be named with
  `--env NAME`, and set.
- **Run programs.** `script` steps need `--allow-scripts`.
- **Write into an existing folder.** `--out` must not exist. The proof is held
  in memory while the check runs and written out only at the end, from the
  same bytes the secret scan checked (to a temporary folder beside `--out`,
  then moved into place), so a run that fails part way leaves nothing behind.

All of these are checked before a session starts.

## The proof folder

| File | What it holds |
| --- | --- |
| `manifest.json` | The commit, when and where it ran, the command to run it again, each claim with `pass` or `fail` and the files that show it, what the run does not cover (`notShown`), the session ID and the recording link. |
| `NAME.png` | Each `screenshot` step, and `failure.png` when a step failed. |
| `steps.json` | Every step: its kind, result, time and error. |
| `timings.json` | Milliseconds for session start, connection, each step and the total. |
| `console-errors.json` | `console.error` and `console.assert` calls, uncaught exceptions, and errors the browser logged. |
| `network-failures.json` | Requests that failed or got a status of 400 or more, with their method, URL, status and an allowlist of request headers. |
| `recording.json` | With `--export-recording`: the session's recorded page events. |
| `scripts/` | Script steps' output (`step-NN.log`), and the files they wrote to `$OPENBASE_PROOF_DIR` (`step-NN/`). |

`manifest.json` follows the pr-proof convention (`sha`, `ran`, `environment`,
`commands`, `claims` with `claim`, `result` and `evidence`, `timings`,
`notShown`), so tools that read that format read this one.

`failOn.consoleErrors` and `failOn.failedRequests` add a claim that fails when
the run saw any. Without them the counts are still recorded, which suits a flow
that expects some, such as a wrong password returning 401.

The recording link opens the session in the OpenBase dashboard, where the
recording, console and network logs of the whole run are kept with the
session.

### Keys, cookies and tokens stay out

The proof is meant to be attached to pull requests, so nothing secret goes in
it:

- The API key, the session's signing key and the value of every `--env`
  variable are masked wherever they appear, in plain, URL-encoded,
  JSON-escaped and base64 forms (standard and URL-safe, on their own or inside
  a longer encoded value such as a Basic auth header). Text is masked before
  it is cut to length, so a cut never keeps the start of a secret.
- Query values, user names and passwords in URLs are masked, and so are
  fragments that carry values (`#access_token=...`).
- Request headers are kept only when they are on an allowlist (such as
  `Accept`, `Content-Type`, `User-Agent`); `Authorization`, `Cookie` and every
  other header show as `[redacted]`.
- Text that looks like a key or token (private key blocks, AWS, GitHub, Slack,
  Stripe and Google keys, `sk-...` keys, JWTs, bearer tokens, password fields)
  is masked in everything verify writes itself.
- Before anything is written, every file is scanned. Each of these makes the
  run exit 4 with the file named, never the value: a file holding a known
  secret or a secret-shaped string (text, images and videos alike); a symbolic
  link or special file; a PNG with compressed text chunks or data after its end; an image
  or video with a zip archive inside; and a file that is neither text nor an
  image or video (checked by its first bytes, not its name).
- An archive or trace a script saved can be accepted with
  `--confirm-unscanned` after you have checked it. Zip, gzip and tar files are
  then opened (up to three levels deep, 512 MB and 10,000 files in all) and
  each file in them is scanned; one holding a known secret is refused. Other
  compression (bzip2, xz, zstd, 7z, RAR, LZ4), encrypted zip entries and
  archives that can't be read are refused even then, as verify can't look
  inside them. Other encodings of a secret in such a file are yours to check.

Screenshots show what was on screen. Password fields render as dots, but if a
page displays a secret, the screenshot will too: don't screenshot such pages.

## Scripts: Playwright or Puppeteer

When a flow needs more than the built-in steps, a `script` step runs a program
against the same browser:

```yaml
  - claim: The export downloads a CSV
    script: {run: [node, checks/export.mjs]}
```

```js
// checks/export.mjs
import { chromium } from "playwright";
const browser = await chromium.connectOverCDP(process.env.OPENBASE_CDP_URL);
const page = browser.contexts()[0].pages()[0];
// ... drive the page; exit non-zero to fail the claim
```

The program runs directly, with no shell, from the check file's folder. It
gets `OPENBASE_CDP_URL`, `OPENBASE_TARGET_URL` and `OPENBASE_PROOF_DIR` plus a
minimal environment (`PATH`, `HOME` and the like); the API key and `--env`
values are not passed to it. `OPENBASE_PROOF_DIR` is a temporary folder of the
step's own, never the proof folder. When the program exits, everything left in
its process group is killed (on Linux and macOS), and its output (masked, up
to 1 MB, to `scripts/step-NN.log`) and the files in that folder (to
`scripts/step-NN/`) are read into the proof once; then the folder is deleted.
A process the script leaves behind can't change the proof after that. Script
steps run only with `--allow-scripts`.

## GitHub Action

`.github/actions/verify` runs a check, uploads the proof folder as an artifact,
uploads each screenshot (up to six) on its own so the comment can link it, and
writes one comment on the pull request with the claims table, the timings and
the screenshot links. A later run updates that comment instead of adding
another, including a run that wrote no proof (exit 2, 3 or 4): the comment
then says so, so an earlier "passed" never stands for a newer commit. The same
text goes to the job summary.

```yaml
# .github/workflows/verify.yml in your repository
name: Verify
on:
  pull_request:
permissions: {}
jobs:
  verify:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      pull-requests: write # the proof comment
    steps:
      - uses: actions/checkout@v4
        with:
          persist-credentials: false
      # ... wait for your preview deploy and put its URL in PREVIEW_URL
      - uses: afterfault/openbase/.github/actions/verify@<commit SHA> # vX.Y.Z
        env:
          QA_PASSWORD: ${{ secrets.QA_PASSWORD }}
        with:
          server-url: ${{ vars.OPENBASE_URL }}
          api-key: ${{ secrets.OPENBASE_API_KEY }}
          check: checks/checkout.yml
          target-url: ${{ env.PREVIEW_URL }}
          env: QA_PASSWORD
          version: vX.Y.Z # the openbase release that commit is
```

Inputs:

| Input | Default | |
| --- | --- | --- |
| `server-url`, `api-key` | required | Your OpenBase server and an API key for it, from secrets. |
| `check` | required | The check file. |
| `target-url` | the check's `url` | The URL to check. |
| `sha` | the pull request head | The commit the proof is for. |
| `env` | none | Names of variables `fill` steps may type, one per line. Set their values in the step's `env:`. |
| `allow-origins` | none | Other origins `goto` may open, one per line. |
| `allow-scripts`, `export-recording` | `false` | As the flags. |
| `artifact-name` | `openbase-proof` | The proof artifact's name; screenshot artifacts are named after it. |
| `comment`, `comment-id` | `true`, the artifact name | Whether to comment, and which comment to update when one workflow runs several checks. |
| `version`, `openbase-bin` | the action's tag, none | The openbase release to install (a tag; `latest` follows new releases), or a binary to use instead. With the action pinned to a commit SHA, set `version`: without a tag to go by, the action stops and asks for one. |
| `fail-on-failure` | `true` | Fail the job when a claim fails or the check could not run. |

Outputs: `exit-code` (the exit status, or `skipped` for a pull request from a
fork), `proof-dir` and `artifact-url`.

How it stays safe to run on pull requests:

- Use it on `pull_request`, never `pull_request_target`: the job then runs
  with the pull request's code and a token that can't write anywhere else.
- Pull requests from forks get no secrets, so there is no API key: the action
  skips the check with a notice and a line in the job summary, and the job
  passes. Run it from a branch in the repository to get a proof. (When a fork's
  run does have a key, through a `server-url` and `api-key` that aren't
  secrets, the proof goes to the job summary only, as the token is read-only.)
- Every input reaches the shell through environment variables, never by
  pasting it into a script, so a branch name or claim text can't run as a
  command. The API key is masked in the log.
- The comment it updates is found by a hidden marker at its start and its
  author (`comment-author`, default `github-actions[bot]`, which must also be a
  bot account; set it to the token's login when `github-token` is a personal
  token); text a contributor writes elsewhere can't redirect it. Markdown and
  HTML in claim text are escaped, and `@` mentions don't notify anyone.
- Screenshot file names are checked again before they reach the step's
  outputs.

Pin the action to a commit SHA, as above, and the binary to a release with
`version`.

## How this repository uses it

`.github/workflows/verify.yml` runs on every pull request. It builds the
images, starts a stack with `openbase up`, serves a fixture page and the
dashboard to the session on one address (`.github/verify/serve.py`, which
answers only the session network's addresses), and runs
[`.github/verify/dogfood.yml`](../.github/verify/dogfood.yml): the fixture
form refuses an empty email and confirms a real one, the dashboard refuses a
wrong admin key, and the admin key signs in and lists the projects. The proof
is posted on the pull request. The job is non-blocking: it builds the server
and browser images on a shared runner, so how long it takes depends on that
build and the runner's load more than on the check, which itself takes a few
seconds. A separate job lints the workflow and the action with actionlint and
zizmor.

It checks out the pull request's head commit, the one the proof names.

The CLI's behaviour above is covered by `internal/verify` unit tests (parser,
origin rules, masking, the proof scan and archives, the comment) and by two
integration tests against a real stack: `cmd/openbase/verify_integration_test.go`
runs a passing check, a failing check and a refused proof and inspects every
file written, and `cmd/openbase/verify_review_integration_test.go` checks that
a secret stays out of console lines and failed requests (plain and base64)
and out of a script log cut at 1 MB, that a redirect to another origin stops
an `env` value from being typed, and that a process a script leaves behind
can't write into the proof.

### Not covered yet

- Secrets in other encodings than those above (HTML entities, hex, split
  across lines) are not masked; secret-shaped strings in them are still
  caught only when they keep their usual form.
- JPEG, GIF, WebP and video files are scanned for known secrets and for a zip
  archive inside, but data hidden after their end in another form is not
  looked for (PNG is checked to its end).
- A process a script starts in a new session (`setsid`) escapes the process
  group and keeps running after the step. It can't reach the proof, which is
  read once and written from memory, but it is not stopped. On Windows no
  process group is used at all.
- When a script's output passes 1 MB, the cut drops any trailing start of a
  known secret, but not the start of an unknown token.
- The origin check runs just before typing; a page that navigates in the few
  milliseconds between the check and the keystrokes is not caught.

