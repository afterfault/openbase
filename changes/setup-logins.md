### Local mode logins

- `openbase connect CLIENT --local` at a terminal offers to sign the agent in: pick Chrome, Edge or Brave, tick the sites on the consent page, and the agent's sessions start with those logins (saved login `default`, written into the entry as `OPENBASE_LOCAL_LOGIN=default`). It asks you to quit a browser that keeps its cookie file locked, and for sites whose cookies the browser locks to itself (app-bound encryption on Windows) it opens a sign-in window for each site you name. `--logins-from chrome|edge|brave|chromium|none` and `--login <name>|none` answer without asking.
- Cookie import reads Brave: `openbase b cookies import --from brave` and `openbase login --import-from brave`.
- A browser shown on screen (a `handoff` or consent window, or `OPENBASE_DISPLAY=headed`) no longer opens a blank `about:blank` window beside the page it shows.
