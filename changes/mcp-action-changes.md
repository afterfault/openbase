### Fewer snapshots in MCP

- Actions (`click`, `type`, `fill`, `select_option`, `press`, `hover`,
  `scroll`, `drag`, `navigate`) now say what they changed on the page:
  URL, title, dialogs, status and result-count text, and elements added,
  removed or changed, grouped by landmark, with refs you can use next.
  A navigation returns an outline of the new page. `observe: "none"`
  turns this off; `observe: "snapshot"` returns a full snapshot.
- `snapshot` takes `find` to search the whole page and return only the
  matching elements, with their refs and the landmark they are in.
- A snapshot longer than `maxChars` starts with an outline of every
  landmark, instead of showing only the top of the page.
