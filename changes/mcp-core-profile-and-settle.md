### MCP

- `openbase mcp` lists a new **core** profile by default: 13 tools (`navigate`, `snapshot`, `click`, `fill`, `type`, `press`, `select_option`, `query`, `screenshot`, `wait_for`, `tabs`, `handoff`, `session_release`) in about 2,300 tokens, down from 32 tools and 6,500 tokens. Rarely used parameters are left out of the listed schemas. Every other tool and parameter still answers by name, through the stdio bridge too; `--profile browse` or `--profile full` (or `OPENBASE_MCP_PROFILE`) lists more. The HTTP endpoint's default stays `full`.
- Actions no longer sleep a fixed 150 ms and then wait 200 ms for a request that may never come. They wait until the DOM goes quiet (30 ms without a mutation, at most 150 ms; after a click, key press or select, until the first change or 150 ms, since handlers often update the page from a short timer), for a navigation to commit, up to 60 ms for a fetch to start (400 ms after typing into a search box, whose suggestions are often debounced), and for a navigation that starts once the action's own request answers. Fills take about 90 ms instead of about 380 ms (a search box about 400 ms, as before), and clicks about 130 ms instead of 180 to 300 ms.
- The integration guides describe core as the default tool list; `--profile browse` and `--profile full` list more.
- In the core and browse profiles `snapshot` returns the compact view by default (`compact: false` gives the tree).
- An action that lands on a small new page (a sign-in form, a confirmation) returns that page in the compact view instead of an outline, so it needs no `snapshot` call.

### Compiled functions

- `POST /v1/x/compiled/{name}/run` answers a run that ended once its session is released, so a run started right after it no longer gets 429 when the project's concurrency is full.
