# Embed a live browser in an ADE

A chat log on the left and the live OpenBase browser on the right, in about
200 lines. A scripted agent (no model) drives the browser over MCP; the page
embeds the session with [`@afterfault/openbase-embed`](../../packages/embed) and a
control token, so you can press **Take control**, use the page, and **Give
back**. While you hold control the agent's clicks come back as
`human_in_control`; it calls `wait_for_human` and carries on when you give
the browser back. **Connect an account** signs in to a site once and saves it
to a context.

```sh
# On the OpenBase server: let this page's origin embed the live view.
export OPENBASE_LIVE_ALLOWED_ORIGINS=http://localhost:5178
openbase up
eval "$(openbase up | grep '^  export')"   # OPENBASE_API_KEY, BROWSERBASE_BASE_URL

cd examples/embed-ade
bun install
bun server.ts                               # open http://localhost:5178
```

| Variable | Default | |
|---|---|---|
| `EXAMPLE_URL` | `https://books.toscrape.com/` | the site the agent opens |
| `EXAMPLE_CLICKS` | `a[href*="travel_2"]\|article.product_pod h3 a` | the selectors it clicks, separated by `\|` |
| `SIGNIN_URL` | this server's practice sign-in page | the page **Connect an account** opens; the browser must reach it |
| `PORT`, `HOST` | `5178`, `localhost` | where this example listens |
| `STEP_PAUSE_MS` | `2500` | the pause between the agent's steps |

The API key stays in `server.ts`: it mints the embed tokens
(`POST /v1/x/sessions/{id}/embed-tokens`) and starts sign-ins
(`POST /v1/x/accounts/connect`), and the page gets only the links. See
[docs/embed.md](../../docs/embed.md).
