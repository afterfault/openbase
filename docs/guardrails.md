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
| Running a program a config file, a repository or `PATH` chose | `internal/safeexec` | forbidigo bans `exec.Command` and `exec.CommandContext` |
| Two parsers disagreeing about a host (case, trailing dot, punycode, BOM, CRLF) | `internal/hostmatch`, fuzzed against `net/url` and `idna` | `scripts/guardrails` (rule `hostsuffix`) |
| Allowlists that fail open or cover a public suffix | `hostmatch.List` and `hostmatch.ParseRule` | `scripts/guardrails`; allowlists use `ParseRule` |
| Secrets printed in output, logs, errors or JSON | `internal/secret` | the type: a `secret.Value` only prints `[redacted]` |
| Unsafe file writes (symlinks, races, loose modes) | `internal/safefile` | forbidigo bans `os.WriteFile`, `os.Create` and `os.OpenFile` |
| Docker cleanup races failing tests | `internal/dockertest` | tests use it for every container and network removal |
| Workflow mistakes (unpinned actions, persisted credentials, cancelled main runs) | pinned actions, a shared concurrency block | the `workflow-lint` job (actionlint and zizmor) |

## Files: `internal/safefile`

- `WriteAtomic(path, data, mode)` writes a temporary file in the same
  directory and renames it into place, so readers see the old file or the new
  one, never half of either. It replaces a symlink at `path` rather than
  writing through it.
- `WriteSecret(path, data)` is `WriteAtomic` at mode 0600, for anything that
  holds a key (credentials, the stack's settings, cookie stores, CA keys).
- `Create` and `CreateFile` create a new file with `O_EXCL`: they fail if
  anything, including a dangling symlink, is already there.
- `Backup` writes a timestamped copy next to a file, exclusively, so a planted
  link at the backup name cannot redirect it.
- `Inside(root, path)` resolves symlinks, dangling ones included, and refuses a
  path that leads outside `root`. `Root` (on `os.Root`) writes inside a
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

- `Fixed(name)`: a tool from a short, fixed list (git, go, docker, bun, the
  OS URL openers, keychain tools), found on `PATH`. A relative `PATH` entry
  (`.` or empty) is refused.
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
such network" and "not found" as removed, and wait out "removal ... is already
in progress" and "has active endpoints". A container started with `--rm`, or
one the control plane is reaping, is often going away when the test's cleanup
removes it too; that used to fail the test.

## Lint rules and how to keep one call

`make lint` runs gofmt, `go vet`, golangci-lint and `go run ./scripts/guardrails`.
CI runs the same.

- **forbidigo** bans `os.WriteFile`, `os.Create`, `os.OpenFile`,
  `exec.Command` and `exec.CommandContext` outside `internal/safefile` and
  `internal/safeexec`. Test files are exempt.
- **scripts/guardrails** flags `strings.HasSuffix` when it compares a host:
  an argument named like a host (`host`, `domain`, `origin`, `authority`)
  with a non-literal suffix, or any dot-led DNS suffix literal
  (`".example.com"`). Port and wildcard checks (`":443"`, `"*"`) and file
  extensions pass. `internal/hostmatch` and test files are exempt.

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
- Concurrency: `ci`, `cla`, `chromium-freshness` and `verify` group runs by
  workflow and pull request (or ref) and cancel only pull request runs, so a
  run on main, a release, a scheduled or a manual run always finishes. `cla`
  groups comment runs by issue as well. `k8s-e2e` uses one group for the
  whole workflow and never cancels, because every run uses the same kind
  cluster name.

## Adding to this

When a review finds a bug, ask whether it is an instance of a class above. If
it is, the fix belongs in the shared package, and the review should ask why
the guardrail did not stop it. If it is a new class, add a package or a rule
and a row to the table.
