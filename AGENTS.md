# Working on OpenBase

Instructions for anyone changing this repository, human or coding agent. Read
`docs/ARCHITECTURE.md` before writing code and `spec/COVERAGE.md` before
touching an API handler.

## What we are building

A self-hostable browser platform for AI agents that is wire-compatible with
Browserbase's v1 API. Existing Browserbase SDK, Stagehand and browser-use code
must work against OpenBase by changing only the base URL. Compatibility is the
product: a response that differs from Browserbase's shape is a bug even if our
shape is nicer.

## Layout

| Path | What |
| --- | --- |
| `cmd/openbase` | Control plane binary: API, CDP gateway, session lifecycle |
| `cmd/openbase-agent` | Session agent, runs inside every browser container |
| `internal/contract` | Shared types across seams. Change only with review from every owner |
| `internal/*` | Control-plane packages, see the table in `docs/ARCHITECTURE.md` |
| `images/browser` | Browser container image (Chromium + agent) |
| `deploy/compose` | Single-node `docker compose` install |
| `spec/` | Vendored Browserbase spec and the coverage matrix |
| `conformance/` | API conformance suite (TypeScript, Vitest) |
| `tasks/` | Real-world agent task suite (Stagehand in TypeScript, browser-use in Python) |
| `web/` | Dashboard (React, Vite, bun), built by `make web` and embedded at `/dashboard/`. First version built at the owner's request (2026-11-24); design changes go through the design lead. |
| `docs/` | Architecture, decisions, operator and user docs |

## Commands

```sh
make build              # go build ./... and the binaries into bin/
make test               # unit tests (go test -race ./...)
make test-integration   # needs Docker; starts Postgres in a container
make lint               # go vet, golangci-lint, gofmt check
make image              # builds openbase/browser:dev
make conformance        # starts a local stack and runs conformance/ against it
make spec-check         # fails if Browserbase's published API drifted
```

Go is pinned in `go.mod`; the toolchain downloads automatically. The TypeScript
packages use bun as the package manager (`bun install`, `bunx`), never npm.
Test runners execute under Node through `bunx vitest`, because Playwright's
CDP client is not supported on the bun runtime. Python uses uv.

## Rules

- **Done means it works against a real browser.** Nothing is done because a
  mock passed. Unit tests may fake a dependency, but every feature also has an
  integration or conformance test that runs real Chromium, real Postgres and
  real Docker.
- **Failure paths are features.** Every change handles the failures listed in
  `docs/ARCHITECTURE.md` (crash, disconnect, timeout, OOM, restart) that apply to
  it, and tests at least one of them.
- **Match Browserbase exactly.** Field names, casing, status codes, defaults and
  error bodies follow `spec/browserbase/openapi.yaml`. If you cannot match a
  behavior, reject the request with a clear `400` or `501` rather than
  ignoring an option, and record it in `spec/COVERAGE.md`.
- **Stay in your lane.** A task brief lists the files you own. Touch other files
  only when the brief allows it, and say so in the pull request.
- **No secrets in the repo.** Keys come from environment variables only. Never
  log an API key, signing key or agent token; tests check this.
- **Small, reviewable commits** with Conventional Commit messages
  (`feat(gateway): ...`, `fix(session): ...`, `test(conformance): ...`). No
  AI-attribution or `Co-Authored-By` lines.
- **Keep docs true.** If behavior changes, update `docs/`, `spec/COVERAGE.md`
  and, for decisions or plan deviations, `docs/DECISIONS.md` in the same PR.

## Go conventions

- Standard library first: `net/http` routing, `log/slog`, `context`. Approved
  dependencies: `github.com/jackc/pgx/v5`, `github.com/coder/websocket`, the
  Docker Engine client (`github.com/moby/moby/client` and `.../api`),
  `github.com/google/uuid`. Ask before adding another.
- Every blocking call takes a `context.Context`. Every goroutine has an owner
  that stops it.
- Errors are wrapped with `%w` and compared with `errors.Is`. Handlers map
  errors to Browserbase's status codes in one place.
- Configuration comes from `OPENBASE_*` environment variables through
  `internal/config`; nothing else reads the environment.
- `gofmt` and `golangci-lint run` are clean.

## Pull requests

One PR per task brief. The description states what changed, how it was tested
(paste the commands and their result), which failure cases are covered, and
anything left open. CI must be green before review.
