### Search defaults and change notes

- Web search is on by default. The compose file runs its `searxng` service
  without a profile and `OPENBASE_SEARCH_URL` defaults to
  `http://searxng:8080`; `openbase up` also writes the SearXNG settings the
  service mounts, so search works in its stacks. An empty
  `OPENBASE_SEARCH_URL` still turns search off.
- `POST /v1/search` takes queries of up to 1000 characters, up from 200, so
  multi-hop questions written out in full are no longer refused.
- Changelog entries are now one file per change in `changes/` (see
  `changes/README.md`); `scripts/changes-collect.sh` moves them into
  CHANGELOG.md at release time.
