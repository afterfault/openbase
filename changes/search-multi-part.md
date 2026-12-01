### Search

- `POST /v1/search` splits a long question that joins several facts into short keyword queries, one per part, searches them together with the question, and merges the results: one result per page, ranked by how much of the whole question it mentions. Short queries are searched as before.
- A split search lists every query it ran in the new `subQueries` field of the response, the query as sent first.
- `OPENBASE_SEARCH_PLAN` sets when questions are split: `auto` (the default: long multi-part questions on the built-in engines), `off` or `always`.
