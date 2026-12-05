# @afterfault/openbase-embed

Show an OpenBase session's live browser in your own page: the screen, the
agent's cursor and clicks, its steps, banners, and Take control / Give back.
Framework-free custom elements, React wrappers and a headless events client;
about 8.5 KB gzipped, no dependencies, no fonts loaded.

```html
<script type="module" src="openbase-embed.js"></script>
<openbase-browser viewer-url="..." events-url="..." control steps theme="auto"></openbase-browser>
```

```tsx
import { OpenBaseBrowser, OpenBaseConnect } from "@afterfault/openbase-embed/react";
import { connect } from "@afterfault/openbase-embed";
```

Your server mints `viewer-url` and `events-url` with
`POST /v1/x/sessions/{id}/embed-tokens`. The attributes, events, theming
variables and security model are in [docs/embed.md](../../docs/embed.md).

```sh
bun install
bun test           # component and client tests (happy-dom)
bun run typecheck
bun run lint
bun run build      # dist/openbase-embed.js, prints the gzipped size
```

Apache-2.0, unlike the OpenBase server.
