# Change notes

Each pull request that changes behaviour adds one file here instead of editing
the "Unreleased" list in [CHANGELOG.md](../CHANGELOG.md), so pull requests
don't conflict over that list.

- Name it `changes/<topic>.md`, with a short topic in lowercase and hyphens,
  e.g. `changes/search-query-limit.md`. One pull request, one file; if a
  later pull request changes the same feature before a release, edit that
  file.
- Write it the way CHANGELOG.md is written: a `### Heading` line, a blank
  line, then bullets for what users of OpenBase will notice.

```markdown
### Search

- `POST /v1/search` takes queries of up to 1000 characters, up from 200.
```

At release time `scripts/changes-collect.sh` appends every note, sorted by
file name, to the end of CHANGELOG.md's "## Unreleased" section and deletes
the files. This README stays.
