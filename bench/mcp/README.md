# MCP comparison

`compare.mjs` measures what a browser MCP server costs an agent, for OpenBase
(`openbase mcp` in local mode), [Playwright MCP](https://github.com/microsoft/playwright-mcp)
and [Chrome DevTools MCP](https://github.com/ChromeDevTools/chrome-devtools-mcp):

- **Tool list tokens**: the tools/list entries (name, description, input
  schema), which an agent carries on every turn.
- **Task tokens**: every result and argument of one task, the way an agent
  would run it: navigate, search a shop, add an item to the cart, sign in.
  It acts by ref and takes a snapshot only when it has no ref for the next
  element (refs from earlier results count, except for an element the page
  re-rendered, unless the server keeps refs valid across re-renders, as
  OpenBase does). Checks that the task worked are not counted.
- **Click ms / Fill ms**: the median time of one call, from the client.

The fixture site (`fixture.mjs`) runs on 127.0.0.1, and its search answers
after 120 ms, so the search click has to wait for a fetch. Tokens are counted
with o200k_base.

```sh
cd bench/mcp && npm install
node compare.mjs --runs 5 --openbase "$(command -v openbase)"
# one profile: --servers openbase "--openbase-args=--profile full"
# every call's result: --verbose
```

`OPENBASE_CHROME` (or `--chrome`) sets the browser binary for all three.

## Results

2026-12-06, Linux container, headless Chromium 1243, 5 runs each, Playwright
MCP 0.0.86, Chrome DevTools MCP 1.15.0.

| Server                               | Tools | Tool list tokens | Task tokens | Calls (snapshots) | Click ms | Fill ms | Task ms |
| ------------------------------------ | ----- | ---------------- | ----------- | ----------------- | -------- | ------- | ------- |
| OpenBase before (main 9d4992f, full) | 32    | 6549             | 5430        | 11 (3)            | 174      | 374     | 2242    |
| OpenBase core (default)              | 13    | 2326             | 2694        | 9 (1)             | 103      | 84      | 899     |
| OpenBase browse                      | 22    | 4936             | 2694        | 9 (1)             | 101      | 85      | 921     |
| OpenBase full                        | 32    | 6191             | 5178        | 9 (1)             | 105      | 83      | 905     |
| Playwright MCP                       | 25    | 3921             | 6768        | 12 (4)            | 591      | 30      | 3191    |
| Chrome DevTools MCP                  | 33    | 6285             | 6508        | 12 (4)            | 210      | 256     | 2358    |

Click ms is the median over clicks that change the page in place and clicks
that navigate; Playwright MCP waits after a click for requests it started.
OpenBase waits up to 150 ms after a click, key press or select for the page's
first change, since handlers often update the page from a short timer, and up
to 400 ms after typing into a search box for its search request to start.
OpenBase's results also report what changed, with refs, which is why it needs
fewer snapshots.
