<!--
SPDX-FileCopyrightText: 2026 Afterfault
SPDX-License-Identifier: AGPL-3.0-only
-->

# Guardrails: bug classes the code makes hard to write

Reviews of OpenBase kept finding the same kinds of bug in new code: a file
written through a symlink, an API key in `--dry-run` output, a host matched
with `strings.HasSuffix`, a command taken from a config file. Fixing each
instance left the next one free to happen. The guardrails remove the class
instead: one shared package does the risky thing correctly, and a lint rule
or CI check stops new code from doing it another way.

| Bug class | What prevents it now | Enforced by |
| --- | --- | --- |
| Running a program a config file, a repository or `PATH` chose | `internal/safeexec` | forbidigo bans `exec.Command`, `exec.CommandContext`, `os.StartProcess` and `syscall.Exec`; `scripts/guardrails` (rules `execcmd`, `devtool`) |
| Two parsers disagreeing about a host (case, trailing dot, punycode, BOM, CRLF) | `internal/hostmatch`, fuzzed against `net/url` and `idna` | `scripts/guardrails` (rule `hostsuffix`) |
| Allowlists that fail open or cover a public suffix | `hostmatch.List` and `hostmatch.ParseRule` | `scripts/guardrails`; allowlists use `ParseRule` |
| Secrets printed in output, logs, errors or JSON | `internal/secret` | the type: a `secret.Value` only prints `[redacted]` |
| Unsafe file writes (symlinks, races, loose modes) | `internal/safefile` | forbidigo bans `os.WriteFile`, `os.Create`, `os.OpenFile`, `ioutil.WriteFile` and `syscall.Open` |
| A page that runs out of memory killing the browser or the agent | the Docker runtime starts sandboxes at `oom_score_adj` -999, and the agent puts Chromium's browser process and zygotes back there after Chromium sets them to 0, below its renderers (300) and utility processes (200) | `internal/runtime/docker` test `TestSessionContainersRankBelowTabs`, `internal/agent` test `TestRestoreOOMFloor`; the integration test `TestTabOutOfMemoryKeepsSession` checks the order in a running sandbox (`cmd/openbase/oomorder_test.go`) |
| Recovery that repeats the failure the call is leaving: reloading a crashed page that crashes each time it loads, before the call that replaces it, so that call crashes too | `browser.Recover` takes what the call is about to open (`browser.Opening`) and leaves that tab's crashed page alone; a page that crashes again within 30 seconds of being reloaded is left on `about:blank`. A tool that loads a page into an existing tab passes its `Opening` to `browserSession` (MCP) or `opening` (`openbase b`) | `TestRealNavigateAwayFromACrashingPage`, `TestRealCrashLoopIsNotReloadedAgain`, `TestGotoLeavesACrashingPage`, and the integration test `TestTabOutOfMemoryKeepsSession`, which fails when `navigate` reloads the page it replaces |
| Docker cleanup races failing tests | `internal/dockertest` | tests use it for every container and network removal |
| Two parsers disagreeing about a JSON message (`RPID` next to `rpId`, `Method` next to `method`, a key repeated): Go's `encoding/json` matches keys without case and keeps the last, browsers and Chromium match exactly | `internal/exactjson`, tested against `encoding/json` | passkey options and answers and the CDP control gate read through it: `TestGetRefusesWhatEncodingJSONWouldReadAsTheName`, `TestParseOptionsReadsKeysAsTheBrowserDoes`, `TestControlGateRefusesWhatCouldChangeThePersonsPage` |
| An agent link accepted where a person is meant (the MCP `live_view` link is a control link the agent can open itself) | `auth.VerifyLiveGrant` is the only way to read a live token, and its grant says `Person`; the check that ignored the scope (`VerifyLive`) is gone. Person-only actions check `Person`, never `Control`; while a person holds control an agent link only watches | `TestAgentLinkCannotFinishThePersonsSignIn`, `TestAgentLinksAreNotAPerson`, and the `TestEmbed` subtests "an agent's live_view link is not a person" and "connected accounts" |
| A compiled function's repair widening what a step does: a repaired or fallback element that sends a data-changing call from a read-only step, a selector that matches several elements or another role, a repair command's answer used by every later run unreviewed | `compile.ValidSelector` (a whitelist of one-element selector forms), the runner's request watch (`widened`) and role check, and candidate versions that a person promotes | `TestRepairCannotWidenReadOnlyStep`, `TestRepairKeepsRoleAndName`, `TestValidSelectorOneSelector`, `TestMutatingClickNotRetriedAfterActError`; the integration test `TestCompile` (candidate, promote) |
| Recording more than a run needs: the page's call values (queries, headers, bodies) stored for every run | capture is opt-in per run (`run_start compile=true`); other runs keep `compile.ShapeCall` (method, path, field types) | `TestShapeCallKeepsNoValues`, `TestPrivacyDocSaysCaptureIsOptIn`, the integration test `TestCompileReview` (M2) |
| A server-run repair program reached by any project, many at once, or from the server's working directory | `OPENBASE_COMPILE_REPAIR_PROJECTS` allow-list (empty by default), a semaphore (`OPENBASE_COMPILE_REPAIR_CONCURRENCY`), an empty temporary `cmd.Dir` | the integration test `TestCompileReview` (S6) |
| Workflow mistakes (unpinned actions, persisted credentials, cancelled or replaced main runs) | pinned actions, per-run concurrency groups outside pull requests | the `workflow-lint` job (actionlint and zizmor) |

## Files: `internal/safefile`

- `WriteAtomic(path, data, mode)` writes a temporary file in the same
  directory and renames it into place, so readers see the old file or the new
  one, never half of either. It replaces a symlink at `path` rather than
  writing through it, and syncs the directory after the rename so the new
  name survives a crash.
- `WriteSecret(path, data)` is `WriteAtomic` at mode 0600, for anything that
  holds a key (credentials, the stack's settings, cookie stores, CA keys).
- `Create` and `CreateFile` create a new file with `O_EXCL`: they fail if
  anything, including a dangling symlink, is already there.
- `Backup` writes a timestamped copy next to a file, exclusively, so a planted
  link at the backup name cannot redirect it.
- `Inside(root, path)` resolves symlinks, dangling ones included, and refuses a
  path that leads outside `root`. A dangling link's target is resolved from
  its parent's real location, so a link under a symlinked directory
  (`sub -> .`, `sub/dang -> ../victim`) is judged where it really points. `Root` (on `os.Root`) writes inside a
  directory without ever leaving it.
- `RenameNew` renames without replacing an existing file
  (`RENAME_NOREPLACE` on Linux).

## Secrets: `internal/secret`

`secret.Value[T]` (and `secret.Secret`, for strings) prints `[redacted]`
through every printer: `%v`, `%+v`, `%#v`, `%s`, `%q`, `%x`, `String`,
JSON, text marshalling and `slog`. The value lives in a closure, so even
reflection-based printing of a struct that holds one cannot reach it. The real
value comes out only through `Reveal()`, which is easy to find in review:
call it where the value leaves the process (a request header, a child's
environment, a file written with `WriteSecret`, a signature). `secret.Equal`
compares in constant time.

Secret values today: the CLI's API key (`config.Client.APIKey`),
`openbase verify`'s API key and `--env` values, and Web Bot Auth signing keys
(`botauth.Signer.Key`, `botauth.DirectoryKey.Key`).

Still plain strings, by design for now: the saved credentials file's struct
(it is the 0600 file's own format), the terminal client's settings, the
stack's settings and result, tunnel and MCP bridge options, server
configuration keys and API wire types. They get the key from a secret value
at the boundary with `Reveal()`.

## Hosts: `internal/hostmatch`

- `Canonical(host)` is the one spelling hosts are compared in: lowercase,
  IDNA (UTS 46) to punycode, no trailing dot, one form for IP literals
  (`0x7f.1` becomes `127.0.0.1`, as in browsers). It refuses control
  characters (CR, LF, tab) and zero-width joiners; a byte order mark is
  dropped, as browsers do.
- `Under(host, domain)` is the label-boundary suffix check: `a.example.com`
  is under `example.com`, `evilexample.com` is not.
- `ParseRule` reads one list entry (`example.com`, `*.example.com`, an IP).
  It refuses a wildcard over a public suffix (`*.co.uk`, `*.com`,
  `*.github.io`), and a bare public suffix (`co.uk`) where bare entries also
  cover subdomains, unless the caller allows it.
  Allowlists never allow it; blocklists and URL patterns may.
- `List` compiles entries, refuses bad ones, and fails closed: an empty or
  nil list matches nothing. `MatchURL` refuses URLs with user info.
- `Origin(u)` compares origins in canonical form, default port dropped.

Users: navigation policies, Web Bot Auth scope, agent egress and API egress
validation, the diet host lists, search and cookie domain matching, and
`openbase verify --allow-origin`.

**Deliberate exception.** Agent egress with no domain list configured means
"no restriction", not "nothing allowed". That is the product's existing
default for sessions without an egress policy; the code checks for the nil
list explicitly, so the exception is visible, and any list that is set fails
closed like every other.

## Programs: `internal/safeexec`

A `safeexec.Program` comes from one of three constructors, and only a
Program runs:

- `Fixed(name)`: a system tool from a short, fixed list (git, the OS URL
  openers, certutil, the keychain tools), looked up only in the system
  directories (`/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`, `/usr/local/bin`,
  `/opt/homebrew/bin`; on Windows `System32` and Git's `cmd`). `PATH` is never
  read, so a planted binary earlier on it cannot be chosen.
- `DevTool(name)`: a developer tool (bun, docker, go) found on `PATH`, with a
  relative entry (`.` or empty) refused. `scripts/guardrails` (rule `devtool`)
  allows it only in `scripts/` and test-support packages (`*test`), never in
  code that ships.
- `Abs(path)`: an absolute path the code owns (`/usr/bin/certutil`, the
  browser image's binaries).
- `OptIn(command, why)`: a command the user chose on purpose, with the reason
  recorded (`--allow-scripts`, `OPENBASE_FFMPEG`, the user's own MCP client
  configuration). `openbase connect --check` runs a project file's command
  only when it is the openbase binary connect itself wrote there.

The zero Program runs nothing and returns an error. Arguments are always
passed as argv, never through a shell.

## Tests: `internal/dockertest`

`RemoveContainers` and `RemoveNetworks` treat "No such container", "No
such network" and "network NAME not found" as removed (any other "not found",
such as a missing image or a 404 from the daemon, is a failure), and wait out "removal ... is already
in progress" and "has active endpoints". A container started with `--rm`, or
one the control plane is reaping, is often going away when the test's cleanup
removes it too; that used to fail the test.

## Lint rules and how to keep one call

`make lint` runs gofmt, `go vet` (also with the `integration` and `gate` tags), golangci-lint and `go run ./scripts/guardrails`.
CI runs the same.

- **forbidigo** bans `os.WriteFile`, `os.Create`, `os.OpenFile`,
  `ioutil.WriteFile`, `syscall.Open`, `syscall.Creat`, `exec.Command`,
  `exec.CommandContext`, `os.StartProcess` and `syscall.Exec`/`ForkExec`/
  `StartProcess` outside `internal/safefile` and `internal/safeexec`. Test
  files are exempt.
- **scripts/guardrails** has three rules:
  - `hostsuffix` flags `HasSuffix`, `CutSuffix` and `TrimSuffix` (from
    `strings` or `bytes`, also when passed as a value) when they compare a
    host: an argument named like a host (`host`, `domain`, `origin`,
    `authority`) with a non-literal suffix or a one-label suffix such as
    `".com"`, or any dot-led DNS suffix literal (`".example.com"`). Port and
    wildcard checks (`":443"`, `"*"`) and file extensions on file names
    pass. `internal/hostmatch` is exempt.
  - `execcmd` flags an `exec.Cmd{}` literal outside `internal/safeexec`.
  - `devtool` flags `safeexec.DevTool` outside `scripts/` and `*test`
    packages.
  Test files are exempt from all three.

To keep one call that is safe, say why on the line:

```go
f, err := os.OpenFile(p, os.O_RDONLY, 0) //nolint:forbidigo // read-only open of a file the user named
if strings.HasSuffix(name, ".corp.example") { //guardrails:allow hostsuffix a label check on a fixed test name
```

nolintlint refuses a `//nolint` without a reason or without a linter name, and
`scripts/guardrails` ignores an allow comment without a reason.

## Workflows

- Every third-party action is pinned to a commit, with the tag in a comment.
  The `workflow-lint` job runs actionlint 1.7.12 and zizmor 1.33.1 (both
  pinned) over `.github/workflows` and `.github/actions`.
- Checkouts set `persist-credentials: false`. Release builds run without
  setup caches, so no other run can seed what a release ships.
- The CLA workflow keeps `pull_request_target` and `issue_comment`, which it
  needs for pull requests from forks; it never checks out pull request code.
  Those triggers and its archived (pinned) action carry zizmor ignores with
  that reason.
- Concurrency. GitHub keeps one pending run per group and cancels an older
  pending run when a newer one queues, whatever `cancel-in-progress` says, so
  only runs that may replace each other share a group:
  - `ci`, `verify` and `chromium-freshness`: pull request runs share one group
    per pull request, and a newer push cancels the older run. For `ci` and
    `chromium-freshness`, pushes to main share one group too, and a newer push
    cancels the older run: its result no longer describes main, and the
    queue it builds delays every pull request. Every other run (a tag, a
    release, a schedule, a manual dispatch) gets a group of its own
    (`github.run_id`), so nothing cancels or replaces it.
  - `cla`: the group is set on the job, so a skipped comment run joins none.
    `pull_request_target` runs share one group per pull request and cancel
    older ones; each signing or recheck comment run gets its own group.
  - `k8s-e2e`: every run gets its own group and none is cancelled. Runs use
    the same kind cluster name and host ports, so the job waits for a lock
    on the runner host (`/tmp/openbase-k8s-e2e.lock`, up to an hour) before
    creating the cluster and releases it in its last step.

**Cleanup on cancellation.** Every job that starts Docker resources removes
them in a step with `if: always()`, which also runs when the run is cancelled,
the job times out or an earlier step fails or times out. `bench/scripts/stack.sh
down` removes the Compose project by its label as well as with `compose down`,
so a stack whose `up` was cancelled half way (no state file yet, or containers
compose created after the teardown) still goes. As a backstop, the Docker jobs
in `ci.yml` run `scripts/ci-host-prep.sh sweep` first: it removes
`openbase-*ci-<run id>*` Compose projects and `openbase-sessions-*` networks
whose run GitHub reports as completed. It never touches other names or the
current run, and keeps everything when it cannot read a run's status.
`CI_SWEEP_DRY_RUN=1` prints what it would remove; `scripts/cihostprep` tests
it against stub `docker` and `gh` commands.

## Not done yet

- `openbase connect` writes a client's config through `EvalSymlinks` and then
  `WriteAtomic`, on purpose: users keep those configs as symlinks into a
  dotfiles repository, and connect should update the file they point at. It
  is not yet on `os.Root`. The paths are the user's own config files,
  not ones a repository chose, and `WriteAtomic` replaces rather than
  follows a link at the final name.

## Adding to this

When a review finds a bug, ask whether it is an instance of a class above. If
it is, the fix belongs in the shared package, and the review should ask why
the guardrail did not stop it. If it is a new class, add a package or a rule
and a row to the table.