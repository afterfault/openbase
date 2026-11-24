# Single-node OpenBase

Use a Linux host with Docker Engine and Docker Compose. From the repository root run

```sh
make image
cd deploy/compose
cp .env.example .env
docker compose up -d --build --wait
curl -fsS http://127.0.0.1:8080/readyz
```

Create a project and save its key privately. Each command writes one value on stdout.

```sh
project=$(docker compose exec -T openbase openbase projects create --name first)
export BROWSERBASE_API_KEY=$(docker compose exec -T openbase openbase keys create --project "$project" --name first)
export BROWSERBASE_BASE_URL=http://127.0.0.1:8080
```

To provision a known key for automation, set `OPENBASE_BOOTSTRAP_API_KEY` in `.env` before starting. `serve` installs it for the default project on each start. The installer generates a signing secret in the `data` volume on first use. To supply your own, set `OPENBASE_SECRET_KEY` to at least 32 random bytes and keep it stable across restarts.

The API and CDP gateway share the loopback port. The internal agent port is available on the session bridge. Postgres 17 uses a Unix socket in a volume shared with the server. The server entrypoint switches to UID 65532 and the local Docker socket group before opening either listener. The Docker socket grants the server control over this host. Use a dedicated host for this deployment.

Stagehand 4 opens the advertised CDP URL twice, once from Node and once from its extension inside Chromium. Set `OPENBASE_CONNECT_URL` to a gateway address that both can reach. A hosted installation can use its `wss://` reverse-proxy address. For a client on the same Linux Docker host, the server's session-bridge address works too. Get the current address with the following command and set `OPENBASE_CONNECT_URL=ws://<address>:8080` in `.env`. Apply it with `docker compose up -d --wait` and check the address after recreating the service. Host loopback addresses refer to the browser container itself when used by an extension.

```sh
docker inspect --format '{{(index .NetworkSettings.Networks "openbase-sessions").IPAddress}}' "$(docker compose ps -q openbase)"
```

For multiple installations on one daemon, configure a distinct `OPENBASE_SESSION_NETWORK` and `OPENBASE_PORT` for each. `docker compose restart openbase` preserves running browsers. Release sessions before taking down the full installation. Keep the `pgdata` and `data` volumes together when backing up the installation. Configuration is documented in [configuration.md](../../docs/configuration.md).
