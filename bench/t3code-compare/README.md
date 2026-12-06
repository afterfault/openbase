# T3 Code preview tools vs OpenBase MCP

One scripted shopping task, run through T3 Code's built-in browser automation and through
`openbase mcp`, on the same Chromium and the same local fixture. It measures what the model reads
(tool results and the tool list, in o200k tokens) and how long each call takes.

## The task

`server.mjs` serves a small shop on `localhost:4173`: a listing of 24 products with a header,
nav and footer, a product page, and a checkout form (four text fields, a country `<select>`, a
shipping radio group, a terms checkbox). The script opens the listing, opens "Trail Runner 3",
clicks Buy now, fills the form with express shipping to the United Kingdom, places the order and
reads the confirmation. A run passes only if the confirmation page shows the order number and the
server received `ship=exp` and `country=United Kingdom`.

Both arms make the calls a careful agent would make: one snapshot per page, then act on refs
from it. Neither arm takes screenshots.

## The arms

- **T3 Code** (`bench-t3.ts`): calls T3 Code's own `apps/server/src/preview/ServerBrowserPage.ts`
  (`snapshotMetadata`, `click`, `type`, `select`), the code behind `preview_snapshot` and
  `preview_act` for server-hosted tabs, with the same Chromium flags and 2x render scale. Each
  result is serialized as the tool returns it (JSON). `preview_act` takes one field per call, so
  the form is six calls. The timings are a **lower bound** for T3 Code: they leave out its MCP
  transport, its preview broker and the `status` call it makes after every action. The desktop
  app's native tabs take another path (`DesktopBrowserChannel`) that this does not measure.
- **OpenBase** (`ob-run.mjs`): the real `openbase mcp --profile browse` over stdio in local mode,
  timed at the MCP client. Three snapshot styles: default, `interactive: true` and `compact: true`.
  `fill` takes all four text fields in one call.
- Tool lists: `t3-tools.ts` builds T3 Code's 14 browser tools (`preview_*`, `t3_preview_list`,
  `t3_preview_close`) with `effect/ai`'s JSON Schema, as its MCP server lists them; `ob-list.mjs`
  reads OpenBase's list from the server.

## Results

T3 Code `400ee5fe` (Dec 6 2026), OpenBase `9d4992f` (v0.3.2 + main), Chrome for Testing 158,
4 vCPU Linux VM, 5 runs per arm, all passed. Latency is the median.

|                                   | T3 Code preview | OpenBase default | OpenBase interactive | OpenBase compact |
| --------------------------------- | --------------- | ---------------- | -------------------- | ---------------- |
| Tool calls                        | 15              | 12               | 12                   | 12               |
| Tool-result tokens for the task   | 16.3k           | 6.3k             | 3.1k                 | 3.7k             |
| Listing page snapshot             | 8.2k            | 3.4k             | 1.1k                 | 1.7k             |
| Action call (click, type, select) | 64 ms           | 364 ms           | 363 ms               | 364 ms           |
| Snapshot call                     | 50 ms           | 9 ms             | 8 ms                 | 8 ms             |
| Whole task, wall time             | 0.8 s           | 2.1 s            | 2.1 s                | 2.1 s            |

| Tool list                   | Tools | Tokens |
| --------------------------- | ----- | ------ |
| T3 Code browser tools       | 14    | 3.1k   |
| OpenBase `--profile browse` | 22    | 5.5k   |
| OpenBase full               | 32    | 6.9k   |

Where T3 Code's snapshot tokens go: on the four snapshots of this task, the accessibility tree is
13.7k tokens with `[box=x,y,w,h]` on every node, 10.0k without the boxes and 9.3k without
`[cursor=pointer]` as well; each snapshot also carries the page's `innerText` (1.2k on the
listing) next to the tree.

Where OpenBase's time goes: every action waits for the page to settle and then reports what
changed (a fixed 150 ms settle plus the change report), which is why its actions take ~360 ms and
why the agent rarely needs another snapshot. Its tool list is also larger. Both are being worked
on; rerun this after those changes land.

## Run it

```sh
git clone https://github.com/pingdotgg/t3code && (cd t3code && pnpm install --filter "t3..." --ignore-scripts)
T3CODE=$PWD/t3code OPENBASE_BIN=$(which openbase) CHROME=/path/to/chrome RUNS=5 ./run.sh
```

`run.sh` copies two scripts into `t3code/apps/server` for the run and removes them after.
Results land in `results/` (ignored by git).
