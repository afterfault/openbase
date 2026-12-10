### Live fork

- `POST /v1/sessions/{id}/fork` no longer fails forks that the start cap
  (`OPENBASE_MAX_STARTING`) refuses: they wait for a start slot, up to the new
  `waitSec` field. **New default: `waitSec` is 30**, so a call that sent only
  `count` may now take up to 30 s plus a start instead of failing at once;
  `0` keeps the old answer, and the most is 300. A fork of 20 under a cap of 3
  now answers with 20 forks in one call. A fork the memory guard refuses
  waits the same way, since the guard counts the call's own pending forks.
  Refusals for live sessions (`OPENBASE_MAX_SESSIONS`, project concurrency)
  still fail at once. At most 4 calls of a project and 64 on a server wait at once, and
  a fork admitted more than 10 s after the call read the source gets a fresh
  copy of its state.
- `"stream": true` (or `Accept: application/x-ndjson`) answers one line per
  fork as soon as it is running with its state, then a summary line, so forks
  from the warm pool no longer wait for cold ones.
- Forks now also carry each tab's top-frame IndexedDB (typed values, in place
  before the page loads, so sign-ins kept there survive), typed form fields
  and scroll position. The new `carry` field picks them. **New default:
  `["indexeddb", "scroll"]`**; form fields are opt-in (`"forms"`), and fields
  that may hold a secret are never read. `[]` carries what forks carried
  before. Page state over a limit is left out and reported, never failing the
  fork. Each fork reports what it carried and what it left out, and why, in a
  `carried` object. See [docs/live-fork.md](docs/live-fork.md).
