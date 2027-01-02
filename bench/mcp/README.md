# MCP comparison

`compare.mjs` measures what a browser MCP server costs an agent, for OpenBase
(`openbase mcp` in local mode), [Playwright MCP](https://github.com/microsoft/playwright-mcp)
and [Chrome DevTools MCP](https://github.com/ChromeDevTools/chrome-devtools-mcp):

- **Tool list tokens**: the tools/list entries (name, description, input
  schema), which an agent carries on every turn.
- **Task tokens**: every result and argument of one task, the way an agent
  would run it. `shop`: navigate, search a shop, add an item to the cart,
  sign in. `checkout`: open a product from a catalog, buy it, fill the
  checkout form (four text fields, a country `<select>`, express shipping, the
  terms box) and place the order, across four pages that share a header,
  navigation and footer; each server fills the form its own best way
  (OpenBase: one `fill` for the text fields, then `select_option` and two
  clicks; Playwright MCP: one `browser_fill_form`; DevTools: one `fill_form`).
  It acts by ref and takes a snapshot only when it has no ref for the next
  element (refs from earlier results count, except for an element the page
  re-rendered, unless the server keeps refs valid across re-renders, as
  OpenBase does). Checks that the task worked are not counted.
- **Click ms / Fill ms**: the median time of one call, from the client.

The fixture site (`fixture.mjs`) runs on 127.0.0.1, and its search answers
after 120 ms, so the search click has to wait for a fetch. Tokens are counted
with o200k_base.

`--t3 /path/to/t3code` adds [T3 Code](https://github.com/pingdotgg/t3code)'s
browser to the checkout task: `t3/checkout.ts` calls the code behind its
`preview_snapshot` and `preview_act` tools for server-hosted tabs
(`apps/server/src/preview/ServerBrowserPage.ts`) on the same Chromium, and
`t3/tools.ts` lists its 14 browser tools as its MCP server does. Each result is
counted as the tool returns it (JSON). Its timings leave out T3 Code's MCP
transport and preview broker, so they are a lower bound; `preview_act` takes
one field per call. The checkout needs `pnpm install --filter "t3..."
--ignore-scripts`; the scripts are copied into `apps/server` for the run.

```sh
cd bench/mcp && npm install
node compare.mjs --runs 5 --openbase "$(command -v openbase)"
# one profile: --servers openbase "--openbase-args=--profile full"
# every call's result: --verbose
# one task: --tasks checkout; with T3 Code: --t3 /path/to/t3code
```

`OPENBASE_CHROME` (or `--chrome`) sets the browser binary for all three.

## Results

2026-12-06, Linux container (4 vCPU), headless Chromium 1243, 5 runs each,
OpenBase core profile, Playwright MCP 0.0.86, Chrome DevTools MCP 1.15.0, T3
Code `dc6ce654`. "Before" is the core profile without the repeated-landmark
and duplicate-text changes (`internal/mcp-speed`). The core profile lists 14 tools since `session_release` and `scroll` joined it.

shop:

| Server              | Tools | Tool list tokens | Task tokens | Calls (snapshots) | Click ms | Fill ms | Task ms |
| ------------------- | ----- | ---------------- | ----------- | ----------------- | -------- | ------- | ------- |
| OpenBase before     | 13    | 2326             | 2694        | 9 (1)             | 97       | 77      | 813     |
| OpenBase            | 13    | 2326             | 1904        | 9 (1)             | 93       | 75      | 790     |
| Playwright MCP      | 25    | 3921             | 6756        | 12 (4)            | 587      | 34      | 3177    |
| Chrome DevTools MCP | 33    | 6285             | 6508        | 12 (4)            | 206      | 257     | 2237    |

checkout:

| Server                        | Tools | Tool list tokens | Task tokens | Calls (snapshots) | Click ms | Fill ms | Task ms |
| ----------------------------- | ----- | ---------------- | ----------- | ----------------- | -------- | ------- | ------- |
| OpenBase before               | 13    | 2326             | 3625        | 9 (1)             | 91       | 97      | 787     |
| OpenBase                      | 13    | 2326             | 2552        | 9 (1)             | 133      | 96      | 817     |
| Playwright MCP                | 25    | 3921             | 7796        | 9 (4)             | 596      | 152     | 2286    |
| Chrome DevTools MCP           | 33    | 6285             | 7557        | 9 (4)             | 170      | 534     | 1645    |
| T3 Code (lower bound on time) | 14    | 3094             | 16622       | 15 (4)            | 88       | 24      | 761     |

The checkout again on 2027-01-01, 3 runs each, with T3 Code `dd67cea4` and
OpenBase `69228e2` (14 core tools):

| Server                        | Tools | Tool list tokens | Task tokens | Calls (snapshots) | Click ms | Fill ms | Task ms |
| ----------------------------- | ----- | ---------------- | ----------- | ----------------- | -------- | ------- | ------- |
| OpenBase                      | 14    | 2691             | 2520        | 9 (1)             | 113      | 130     | 1015    |
| Playwright MCP                | 25    | 3921             | 7801        | 9 (4)             | 621      | 229     | 2575    |
| Chrome DevTools MCP           | 33    | 6285             | 7557        | 9 (4)             | 190      | 611     | 1996    |
| T3 Code (lower bound on time) | 14    | 3071             | 16622       | 15 (4)            | 57       | 63      | 839     |

Where the checkout tokens go: OpenBase reads the catalog once (one snapshot)
and every later page arrives inline in the click that opened it, with the
header, navigation and footer it already showed cut to one line each.
Playwright MCP and DevTools snapshot each of the four pages, each with the
whole header and footer. T3 Code's snapshots carry a `[box=x,y,w,h]` on every
node and the page's `innerText` next to the tree (8.8k tokens for the
catalog alone).

Click ms is the median over clicks that change the page in place and clicks
that navigate; Playwright MCP waits after a click for requests it started.
OpenBase's results also report what changed, with refs, which is why it needs
fewer snapshots.
