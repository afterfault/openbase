# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# The web and Go stages run on the build host's platform: the dashboard is
# the same files on every architecture, and Go cross-compiles for the target
# (TARGETOS/TARGETARCH, set by BuildKit), so a multi-arch build runs neither
# under emulation.
FROM --platform=$BUILDPLATFORM oven/bun:1.4.5-alpine@sha256:da816670775f4c2b4e990b6b1847cf5540dcdc721a42033dd331ce7a88ba6a3b AS web
WORKDIR /src/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web ./
RUN bun run build

FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY --from=web /src/internal/web/dist ./internal/web/dist
COPY deploy/compose/embed.go deploy/compose/docker-compose.yml ./deploy/compose/
COPY deploy/compose/searxng/settings.yml ./deploy/compose/searxng/
COPY docs/llms/embed.go docs/llms/llms.txt docs/llms/llms-full.txt ./docs/llms/
COPY skills ./skills
COPY cmd/openbase ./cmd/openbase
COPY cmd/openbase-operator ./cmd/openbase-operator
COPY scripts/notices ./scripts/notices
ARG VERSION=dev
RUN --mount=type=tmpfs,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X github.com/afterfault/openbase/internal/version.Version=${VERSION}" -o /out/openbase ./cmd/openbase && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X github.com/afterfault/openbase/internal/version.Version=${VERSION}" -o /out/openbase-operator ./cmd/openbase-operator && \
    go run ./scripts/notices -pkgs ./cmd/openbase,./cmd/openbase-operator -goos linux \
      -web internal/web/dist/.vite/license.md -o /out/THIRD_PARTY_NOTICES

FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates su-exec ffmpeg && \
    addgroup -g 65532 openbase && adduser -D -H -u 65532 -G openbase openbase && \
    mkdir -p /var/lib/openbase/blobs /usr/share/doc/openbase && chown -R openbase:openbase /var/lib/openbase
COPY --from=build /out/openbase /usr/local/bin/openbase
COPY --from=build /out/openbase-operator /usr/local/bin/openbase-operator
# License texts and notices (docs/licensing.md).
COPY LICENSE LICENSE-AGPL-3.0 LICENSE-APACHE-2.0 NOTICE /usr/share/doc/openbase/
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/openbase/
COPY images/browser/seccomp-chromium.json /etc/openbase/seccomp-chromium.json
COPY --chmod=0555 deploy/compose/entrypoint.sh /usr/local/bin/openbase-compose
ENV OPENBASE_SECCOMP_PROFILE=/etc/openbase/seccomp-chromium.json \
    OPENBASE_BLOB_DIR=/var/lib/openbase/blobs
USER 65532:65532
LABEL org.opencontainers.image.licenses="AGPL-3.0-only"
ENTRYPOINT ["openbase"]
CMD ["serve"]
