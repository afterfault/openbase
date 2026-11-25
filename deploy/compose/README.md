# Single-node OpenBase

Use a Linux host with Docker Engine and Docker Compose. From the repository root run

```sh
cd deploy/compose
cp .env.example .env
docker compose up -d --wait
curl -fsS http://127.0.0.1:8080/readyz
```

The first start pulls the published images. To run your own build, run `make image` first, set `OPENBASE_BROWSER_IMAGE=openbase/browser:dev` in `.env` and add `--build`.

The dashboard is at `/dashboard/`; sign in with the key from `docker compose exec openbase cat /var/lib/openbase/admin-key`. Or create a project and save its key privately. Each command writes one value on stdout.

```sh
project=$(docker compose exec -T openbase openbase projects create --name first)
export BROWSERBASE_API_KEY=$(docker compose exec -T openbase openbase keys create --project "$project" --name first)
export BROWSERBASE_BASE_URL=http://127.0.0.1:8080
```

To provision a known key for automation, set `OPENBASE_BOOTSTRAP_API_KEY` in `.env` before starting. `serve` installs it for the default project on each start. The installer generates a signing secret in the `data` volume on first use. To supply your own, set `OPENBASE_SECRET_KEY` to at least 32 random bytes and keep it stable across restarts.

The API and CDP gateway share the loopback port. The internal agent port is available on the session bridge. Postgres 17 uses a Unix socket in a volume shared with the server. The server entrypoint switches to UID 65532 and the local Docker socket group before opening either listener. The Docker socket grants the server control over this host. Use a dedicated host for this deployment.

Stagehand 4 opens the advertised CDP URL twice, once from Node and once from its extension inside Chromium. The session agent answers the second connection inside the browser container, so the default `ws://127.0.0.1:8080` works for clients on this host. For other clients set `OPENBASE_CONNECT_URL` to the host name they use, such as your reverse proxy's `wss://` address. Avoid a non-loopback IP literal: Chromium cannot remap it to the agent. See [the quickstart](../../docs/quickstart.md).

To hide browser start-up time, set `OPENBASE_WARM_POOL_SIZE` in `.env` (for example `2`): the server keeps that many browsers started with the default settings, and a new session that asks for nothing a warm browser lacks (no extensions, context, custom viewport or fingerprint) takes one instead of starting cold. Warm browsers use memory like sessions. For several pools with their own settings, see `OPENBASE_WARM_POOLS` in [configuration.md](../../docs/configuration.md); it is not passed through by this compose file, so add it to the `openbase` service's `environment` if you need it.

For multiple installations on one daemon, configure a distinct `OPENBASE_SESSION_NETWORK` and `OPENBASE_PORT` for each. `docker compose restart openbase` preserves running browsers. Release sessions before taking down the full installation. Keep the `pgdata` and `data` volumes together when backing up the installation. Configuration is documented in [configuration.md](../../docs/configuration.md).
