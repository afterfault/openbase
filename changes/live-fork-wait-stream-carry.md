### Live fork

- `POST /v1/sessions/{id}/fork` no longer fails forks that the start cap
  (`OPENBASE_MAX_STARTING`) refuses: they wait for a start slot, up to the new
  `waitSec` field (default 60, at most 300; `0` fails them at once as before).
  A fork of 20 under a cap of 3 now answers with 20 forks in one call.
  Refusals for live sessions (`OPENBASE_MAX_SESSIONS`, project concurrency)
  still fail at once, and waiting forks leave a slot to other creates that the
  cap refused.
- `"stream": true` (or `Accept: application/x-ndjson`) answers one line per
  fork as soon as it is running with its state, then a summary line, so forks
  from the warm pool no longer wait for cold ones.
- Forks now also carry each tab's top-frame IndexedDB (typed values, in place
  before the page loads, so sign-ins kept there survive), typed form fields
  and scroll position. The new `carry` field picks them (default all three;
  `[]` carries what forks carried before). Each fork reports what it carried
  and what it left out, and why, in a `carried` object. See
  [docs/live-fork.md](docs/live-fork.md).
