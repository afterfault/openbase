#!/bin/sh
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Follows docs/agents/SETUP.md as written on a clean Ubuntu container: every
# ```sh block in order (except those marked "agent-setup-test: skip"), as an
# unprivileged user with only curl and ca-certificates installed, then checks
# the output the document promises. Needs Go, Docker and python3.
#
# Three things differ from a user's machine, applied as text substitutions to
# the blocks so the commands themselves stay the document's:
#   - install.sh and the release come from this checkout, served on 127.0.0.1;
#   - openbase up gets a stack name, free ports and locally built images;
#   - the API port 8080 in the verify step becomes that free port.
# The container uses the host's Docker (CLI, Compose plugin and socket), and
# HOME is a host directory mounted at the same path, because the Compose files
# openbase up writes are read by the host's Docker daemon.
#
#   scripts/agent-setup-test.sh HTTP_PORT API_PORT SMTP_PORT SERVER_IMAGE BROWSER_IMAGE
set -eu
usage="usage: agent-setup-test.sh HTTP_PORT API_PORT SMTP_PORT SERVER_IMAGE BROWSER_IMAGE"
http_port=${1:?$usage} api_port=${2:?$usage} smtp_port=${3:?$usage}
server_image=${4:?$usage} browser_image=${5:?$usage}
tag=${AGENT_SETUP_TEST_TAG:-local}
# A stack name is at most 31 characters and CI tags are longer, so use a checksum of the tag.
stack=agent-setup-$(printf %s "$tag" | cksum | cut -d" " -f1)
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/agent-setup.XXXXXX")
image=openbase-agentsetup:$tag
server=""
cleanup() {
	if [ -n "$server" ]; then kill "$server" 2>/dev/null || true; fi
	# OPENBASE_HOME is set explicitly: a job that exported its own (CI's Examples
	# job does) would otherwise send down to another home, and the stack leaked.
	OPENBASE_HOME="$work/home/.openbase" HOME="$work/home" "$work/build/openbase" down --name "$stack" --volumes >/dev/null 2>&1 || true
	# Then whatever is left of this stack only, by its Compose project and session
	# network: down cannot see a stack whose files never got written.
	label=label=com.docker.compose.project=openbase-$stack
	docker ps -aq --filter "label=openbase.network=openbase-sessions-$stack" | xargs -r docker rm -f >/dev/null 2>&1 || true
	docker ps -aq --filter "$label" | xargs -r docker rm -fv >/dev/null 2>&1 || true
	docker volume ls -q --filter "$label" | xargs -r docker volume rm -f >/dev/null 2>&1 || true
	docker network ls -q --filter "$label" | xargs -r docker network rm >/dev/null 2>&1 || true
	docker network rm "openbase-sessions-$stack" >/dev/null 2>&1 || true
	docker image rm -f "$image" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT INT TERM

arch=$(uname -m)
case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
mkdir -p "$work/release" "$work/build" "$work/home"
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
	-ldflags "-s -w -X github.com/afterfault/openbase/internal/version.Version=v0.0.0-agentsetup" \
	-o "$work/build/openbase" "$root/cmd/openbase"
tar -C "$work/build" -czf "$work/release/openbase_linux_$arch.tar.gz" openbase
(cd "$work/release" && sha256sum "openbase_linux_$arch.tar.gz" >SHA256SUMS)
cp "$root/scripts/install.sh" "$work/release/install.sh"
python3 -m http.server "$http_port" --bind 127.0.0.1 --directory "$work/release" >"$work/http.log" 2>&1 &
server=$!

# The blocks, with the substitutions above.
awk '
	/<!-- agent-setup-test: skip -->/ { skip = 1; next }
	/^```sh$/ { inblock = 1; next }
	/^```$/ && inblock { inblock = 0; skip = 0; print ""; next }
	inblock && !skip { print }
' "$root/docs/agents/SETUP.md" |
	sed -e "s#https://github.com/afterfault/openbase/releases/latest/download/install.sh#http://127.0.0.1:$http_port/install.sh#" \
		-e "s#^openbase up\$#openbase up --name $stack --port $api_port --smtp-port $smtp_port --image $server_image --browser-image $browser_image#" \
		-e "s#127.0.0.1:8080#127.0.0.1:$api_port#g" \
		-e "s#^CLIENT=claude-code\$#CLIENT=cursor#" >"$work/steps.sh"
for want in "127.0.0.1:$http_port/install.sh" "openbase up --name $stack" "127.0.0.1:$api_port/llms.txt" "CLIENT=cursor"; do
	grep -qF "$want" "$work/steps.sh" || { echo "FAIL: SETUP.md changed; the substitution for $want no longer applies"; cat "$work/steps.sh"; exit 1; }
done
if grep -q "openbase login" "$work/steps.sh"; then echo "FAIL: the login step needs a person; mark it skip"; exit 1; fi

printf 'FROM ubuntu:24.04\nRUN apt-get update -qq && apt-get install -y -qq --no-install-recommends curl ca-certificates >/dev/null && rm -rf /var/lib/apt/lists/*\n' |
	docker build -q -t "$image" - >/dev/null

plugin=""
for d in "${DOCKER_CONFIG:-$HOME/.docker}/cli-plugins" /usr/local/lib/docker/cli-plugins /usr/local/libexec/docker/cli-plugins /usr/lib/docker/cli-plugins /usr/libexec/docker/cli-plugins; do
	if [ -x "$d/docker-compose" ]; then plugin="$d/docker-compose" && break; fi
done
[ -n "$plugin" ] || { echo "FAIL: no docker compose plugin on this host"; exit 1; }
sock=${DOCKER_HOST:-unix:///var/run/docker.sock}
sock=${sock#unix://}

for _ in 1 2 3 4 5 6 7 8 9 10; do
	if curl -fsS -o /dev/null "http://127.0.0.1:$http_port/SHA256SUMS" 2>/dev/null; then break; fi
	sleep 0.5
done

echo "== docs/agents/SETUP.md steps"
cat "$work/steps.sh"
echo "== output"
# A CI job's test-run label (OPENBASE_TEST_RUN) goes on this container and on
# the sessions of the stack it starts, so the job's last step removes them by
# label (scripts/ci-test-run-cleanup.sh).
set --
if [ -n "${OPENBASE_TEST_RUN:-}" ]; then
	set -- --label "openbase.test-run=$OPENBASE_TEST_RUN" -e "OPENBASE_SESSION_LABELS=openbase.test-run=$OPENBASE_TEST_RUN"
fi
set +e
docker run --rm "$@" --network host --user "$(id -u):$(id -g)" --group-add "$(stat -c %g "$sock")" \
	-e HOME="$work/home" -e OPENBASE_DOWNLOAD_BASE="http://127.0.0.1:$http_port" \
	-v "$(command -v docker):/usr/bin/docker:ro" -v "$plugin:/usr/libexec/docker/cli-plugins/docker-compose:ro" \
	-v "$sock:/var/run/docker.sock" -v "$work:$work" -w "$work/home" \
	"$image" sh -eu "$work/steps.sh" >"$work/out.txt" 2>&1
code=$?
set -e
# The stack is thrown away at the end, but its keys stay out of logs anyway.
sed -e 's/ob_live_[A-Za-z0-9]*/ob_live_[redacted]/g' -e 's/Admin key   [0-9a-f]*/Admin key   [redacted]/' "$work/out.txt"
[ "$code" -eq 0 ] || { echo "FAIL: a step exited $code"; exit 1; }

failed=0
expect() {
	if grep -qF "$1" "$work/out.txt"; then echo "ok   $2"; else echo "FAIL $2 (no \"$1\" in the output)"; failed=1; fi
}
expect "v0.0.0-agentsetup" "openbase version prints the installed version"
expect "export OPENBASE_API_KEY=" "openbase up prints the export lines"
expect "Connected Cursor (user scope): wrote $work/home/.cursor/mcp.json" "openbase connect writes the client's file"
expect "opened and released a browser session" "openbase connect --check opens and releases a session"
expect "# OpenBase" "the server serves /llms.txt"
exit "$failed"
