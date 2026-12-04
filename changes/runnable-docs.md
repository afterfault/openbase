### Docs

- The `openbase b` quick start (docs/cli-browse.md) fills and clicks the refs
  its sample sign-in page has (`@e2`, `@e4`).
- The benchmark reproduce steps run `scripts/stack.sh` from `bench/`, where
  they `cd` to.
- docs/embed.md names where live-view links come from
  (`GET /v1/sessions/{id}/debug`) instead of a command that does not exist.
- A docs test (docs/doccheck) checks every link and anchor, every
  `openbase` command, subcommand and flag against the real help, every API
  call against the server's routes, and the make targets, scripts and test
  names that shell examples use; CI runs it.
