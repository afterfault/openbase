### MCP

- `openbase mcp` lists a new **core** profile by default: 12 page tools (`navigate`, `snapshot`, `click`, `fill`, `type`, `press`, `select_option`, `query`, `screenshot`, `wait_for`, `tabs`, `handoff`) in about 2,300 tokens, down from 32 tools and 6,500 tokens. Rarely used parameters are left out of the listed schemas. Every other tool and parameter still answers by name; `--profile browse` or `--profile full` (or `OPENBASE_MCP_PROFILE`) lists more. The HTTP endpoint's default stays `full`.
- Actions no longer sleep a fixed 150 ms and then wait 200 ms for a request that may never come. They wait until the DOM goes quiet (30 ms without a mutation, at most 150 ms), for a navigation to commit, and up to 60 ms for a fetch to start. Clicks and fills that change the page in place take about 60 to 80 ms instead of about 370 ms, and clicks that navigate about 45 ms instead of 175 ms.
- In the core and browse profiles `snapshot` returns the compact view by default (`compact: false` gives the tree).
- An action that lands on a small new page (a sign-in form, a confirmation) returns that page in the compact view instead of an outline, so it needs no `snapshot` call.
