# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Function runtime: Node.js for invocations, Bun for bundling at build time.
# bun is the target platform's binary for the final image; bun-build and deps
# run on the build host's platform. The installed packages are JavaScript
# only, so they are the same files on every architecture and a multi-arch
# build installs them once, without emulation.
FROM oven/bun:1.4.3-alpine@sha256:629e17411f1f129dbec3af78d5af9c9f2a937435c80349437206c6b0b7422373 AS bun
FROM --platform=$BUILDPLATFORM oven/bun:1.4.3-alpine@sha256:629e17411f1f129dbec3af78d5af9c9f2a937435c80349437206c6b0b7422373 AS bun-build

FROM --platform=$BUILDPLATFORM node:24-alpine@sha256:116b800c3754b440ee0aa3ed2f20f5bf3d99a554bfd9adeea09ea8017f6e85f5 AS deps
COPY --from=bun-build /usr/local/bin/bun /usr/local/bin/bun
RUN apk add --no-cache libstdc++ libgcc
WORKDIR /opt/openbase
COPY images/functions/package.json images/functions/bun.lock ./
COPY images/functions/shim/ shim/
RUN bun install --frozen-lockfile --production && cp -rL shim node_modules/@browserbasehq/sdk-functions.tmp \
 && rm -rf node_modules/@browserbasehq/sdk-functions && mv node_modules/@browserbasehq/sdk-functions.tmp node_modules/@browserbasehq/sdk-functions

FROM node:24-alpine@sha256:116b800c3754b440ee0aa3ed2f20f5bf3d99a554bfd9adeea09ea8017f6e85f5
RUN apk upgrade --no-cache && apk add --no-cache libstdc++ libgcc tini \
 && adduser -D -H -u 10001 -h /tmp -s /sbin/nologin fn \
 && mkdir -p /usr/share/doc/openbase
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
COPY --from=deps /opt/openbase/node_modules /opt/openbase/node_modules
COPY images/functions/runner.mjs /opt/openbase/runner.mjs
# License texts and notices (docs/licensing.md). The npm packages in
# /opt/openbase/node_modules keep their own license files.
COPY LICENSE LICENSE-AGPL-3.0 LICENSE-APACHE-2.0 NOTICE /usr/share/doc/openbase/
# Outbound HTTP goes to the runner's forwarder, which reaches the session's
# egress proxy over the shared socket. CDP stays on loopback.
ENV NODE_USE_ENV_PROXY=1 HTTP_PROXY=http://127.0.0.1:3128 HTTPS_PROXY=http://127.0.0.1:3128 \
    http_proxy=http://127.0.0.1:3128 https_proxy=http://127.0.0.1:3128 NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost \
    HOME=/tmp NODE_ENV=production
USER 10001:10001
WORKDIR /tmp
LABEL org.opencontainers.image.licenses="AGPL-3.0-only AND Apache-2.0"
ENTRYPOINT ["/sbin/tini", "--", "node", "/opt/openbase/runner.mjs"]
