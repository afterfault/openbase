# Contributing to OpenBase

Thanks for helping. OpenBase is infrastructure other people's agents depend on,
so the bar for changes is that they work against a real browser, handle the
failure cases, and keep the API compatible with Browserbase.

## Before you start

- Read [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) for how the parts fit and
  the [rules](#rules) below, which every change follows.
- For anything larger than a bug fix, open an issue first so we can agree on the
  approach.
- API work starts from [`spec/COVERAGE.md`](spec/COVERAGE.md): find the
  operation, check its phase and notes, and match the vendored spec exactly.

## Development setup

You need Go (the version in `go.mod` downloads itself), Docker, bun 1.4 or
newer, Node.js 22 and, for the browser-use tasks, uv.

```sh
make build              # binaries in bin/
make image              # browser image
make test               # unit tests
make test-integration   # Postgres, Docker and Chromium
make conformance        # full stack plus the conformance suite
```

## Rules

- **Done means it works against a real browser.** Unit tests may fake a
  dependency, but every feature also has an integration or conformance test that
  runs real Chromium, real Postgres and real Docker.
- **Failure paths are features.** Handle the failures listed in
  `docs/ARCHITECTURE.md` (crash, disconnect, timeout, OOM, restart) that apply
  to the change, and test at least one of them.
- **Match Browserbase exactly.** Field names, casing, status codes, defaults and
  error bodies follow `spec/browserbase/openapi.yaml`. If a behavior can't be
  matched, reject the request with a clear `400` or `501` rather than ignoring
  an option, and record it in `spec/COVERAGE.md`.
- **No secrets in the repo.** Keys come from environment variables only. Never
  log an API key, signing key or agent token; tests check this.
- **Keep docs true.** If behavior changes, update `docs/` and `spec/COVERAGE.md`
  in the same pull request.

### Go conventions

- Standard library first: `net/http` routing, `log/slog`, `context`. Open an
  issue before adding a dependency.
- Every blocking call takes a `context.Context`. Every goroutine has an owner
  that stops it.
- Errors are wrapped with `%w` and compared with `errors.Is`. Handlers map
  errors to Browserbase's status codes in one place.

TypeScript packages use bun as the package manager; test runners execute under
Node through `bunx vitest`, because Playwright's CDP client is not supported on
the bun runtime. Python uses uv.

## Making a change

1. Branch from `main`.
2. Write the failing test first: a unit test for logic, an integration or
   conformance test for anything that touches the browser, the API or storage.
3. Make it pass. Cover at least one failure path (crash, disconnect, timeout,
   bad input).
4. Run `make lint test` and the relevant integration or conformance tests.
   `make lint` includes the guardrails ([`docs/guardrails.md`](docs/guardrails.md)):
   write files with `internal/safefile`, start programs with
   `internal/safeexec`, match hosts with `internal/hostmatch` and keep keys in
   `internal/secret` values.
5. Update the docs the change affects, including `spec/COVERAGE.md`, and add a
   change note: one new file, `changes/<topic>.md`, with a `### Heading` and
   bullets in the style of `CHANGELOG.md`. Don't edit `CHANGELOG.md` itself;
   the notes are moved into it at release time
   ([`changes/README.md`](changes/README.md)).
6. Open a pull request using the template. Paste the test commands you ran and
   their output.

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org):
`feat(api): ...`, `fix(gateway): ...`, `docs: ...`, `test(conformance): ...`.

## CI on the self-hosted runner

While the repository is private, CI runs on the project's self-hosted runner;
once it is public, every job moves to GitHub-hosted runners with no change to
the workflows. On the self-hosted runner, setup-go's cache is off and Go keeps
its module and build caches in a directory on the runner host, used by this
repository only: a step before each setup-go sets `GOMODCACHE` and `GOCACHE` under
`OPENBASE_CI_GO_CACHE` (top of each workflow) when the runner's user can write it, and
a runner host without it uses Go's defaults in the runner's home. Create it
once on a runner host, owned by the runner's user and closed to everyone else:

```sh
sudo install -d -m 755 /mnt/volume_blr1_1795277818626/ci-cache
sudo install -d -o openbase-ci -g openbase-ci -m 700 \
  /mnt/volume_blr1_1795277818626/ci-cache/afterfault-openbase
```

Go creates `go-mod` and `go-build` inside it and trims build-cache entries
unused for five days by itself. To start over, delete both while no job runs.

Jobs don't rely on tools installed by hand on a runner host, since some hosts
are recreated each night. `scripts/ci-host-prep.sh` runs before the jobs that
need ffmpeg, docker buildx, Docker Compose v2 or the pinned SearXNG image, and
installs what is missing with apt-get (as root, or with passwordless sudo). It
fails with an error naming the tool when it can't.

## Reporting bugs and security issues

Bugs go in GitHub issues; include the version, deployment shape and the request
or script that fails. Security issues go through private reporting as described
in [`SECURITY.md`](SECURITY.md), never in a public issue.

## License and Contributor License Agreement

OpenBase is AGPL-3.0-only, with the examples and the Functions SDK under
Apache-2.0 ([`LICENSE`](LICENSE), [`docs/licensing.md`](docs/licensing.md)).
Afterfault also licenses it commercially, so every contribution is accepted
under the [Contributor License Agreement](CLA.md). You keep the copyright in
your work; the agreement lets Afterfault distribute it under the project's open
source licenses and under commercial terms, and includes a patent license.

- **Individuals:** on your first pull request a bot asks you to sign. Reply on
  the pull request with `I have read the OpenBase CLA Document and I hereby sign the CLA`.
  One signature covers all your future pull requests. Everyone signs,
  maintainers included; only dependency bots are skipped.
- **Commits by someone else:** if your pull request contains commits that
  GitHub attributes to another account and that are not signed (GitHub shows
  them as "Unverified"), the CLA check fails, because anyone can put another
  person's email address in a commit. Have that person open the pull request,
  or sign the commits. Maintainers also look at "Unverified" commits before
  merging.
- **Organizations:** if you contribute as part of your job, your employer signs
  the [corporate agreement](CLA-CORPORATE.md) and lists who may contribute.

Every new source file starts with an SPDX header for its directory, for example:

```go
// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only
```

`make license-fix` adds it for you and `make license-check` (part of CI)
checks it. Code under an Apache-2.0 directory must not import AGPL code. If you
add code written by someone else, keep its license and copyright lines, add it
to [`NOTICE`](NOTICE), and say so in the pull request.
