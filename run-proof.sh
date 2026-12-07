#!/bin/bash
# run-proof.sh BIN MODE OUT ROOT: starts BIN serve against a throwaway Postgres and
# a session network, runs proof.mjs, then removes everything it started.
set -u
BIN=$1; MODE=$2; OUT=$3; ROOT=$4; HERE=$(cd "$(dirname "$0")" && pwd)
LBL="--label run=ob-agent-tabs"
NET=ob-proof-$MODE-$$; PG=ob-proof-pg-$MODE-$$
docker network create $LBL "$NET" >/dev/null
GW=$(docker network inspect --format '{{(index .IPAM.Config 0).Gateway}}' "$NET")
docker run -d --rm $LBL --name "$PG" -p 127.0.0.1::5432 --tmpfs /var/lib/postgresql/data -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17 >/dev/null
PGADDR=$(docker port "$PG" 5432/tcp | head -1)
for i in $(seq 60); do docker exec "$PG" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
sleep 2; docker exec "$PG" psql -U postgres -qc 'CREATE ROLE openbase_app LOGIN' >/dev/null
PORT=$((20000 + RANDOM % 20000)); SITEPORT=$((40000 + RANDOM % 9000))
KEY=ob_live_$(head -c 200 /dev/urandom | tr -dc 'A-Za-z0-9' | head -c 32)
"$HERE/node" "$HERE/site.mjs" "$GW" "$SITEPORT" & SITEPID=$!
cd "$ROOT"
env OPENBASE_LISTEN_ADDR=127.0.0.1:$PORT OPENBASE_PUBLIC_URL=http://127.0.0.1:$PORT OPENBASE_SESSION_NETWORK=$NET \
  OPENBASE_DATABASE_URL="postgres://openbase_app@$PGADDR/postgres?sslmode=disable" OPENBASE_DATABASE_MIGRATE_URL="postgres://postgres@$PGADDR/postgres?sslmode=disable" \
  OPENBASE_BOOTSTRAP_API_KEY=$KEY OPENBASE_SECRET_KEY=$(head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 48) \
  OPENBASE_BROWSER_IMAGE=openbase/browser:ob-agent-tabs OPENBASE_BLOB_DIR=$(mktemp -d) OPENBASE_EGRESS_ALLOW=$GW/32 \
  OPENBASE_SESSION_MEMORY=384m OPENBASE_SESSION_SHM=128m OPENBASE_SESSION_LABELS=run=ob-agent-tabs \
  OPENBASE_MAX_SESSIONS=2 OPENBASE_MAX_STARTING=1 \
  "$BIN" serve > "$OUT/$MODE-server.log" 2>&1 & SRV=$!
for i in $(seq 120); do curl -fs "http://127.0.0.1:$PORT/healthz" >/dev/null && break; sleep 1; done
BASE=http://127.0.0.1:$PORT KEY=$KEY SITE=http://$GW:$SITEPORT OUT=$OUT MODE=$MODE "$HERE/node" "$HERE/proof.mjs" > "$OUT/$MODE-driver.log" 2>&1
echo "driver exit=$?" >> "$OUT/$MODE-driver.log"
kill $SRV; wait $SRV 2>/dev/null; kill $SITEPID
for c in $(docker ps -aq --filter label=openbase.network=$NET); do docker rm -f "$c" >/dev/null; done
for n in $(docker network ls -q --filter label=openbase.network=$NET); do docker network rm "$n" >/dev/null; done
docker rm -f "$PG" >/dev/null 2>&1; docker network rm "$NET" >/dev/null
echo done
