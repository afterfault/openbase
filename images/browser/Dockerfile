# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# The Go stages run on the build host's platform and cross-compile for the
# target (TARGETOS/TARGETARCH, set by BuildKit), so a multi-arch build never
# runs the Go compiler under emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/ internal/
COPY cmd/openbase-agent/ cmd/openbase-agent/
COPY scripts/notices/ scripts/notices/
# The notices of the Go modules are generated first and embedded in the agent.
RUN --mount=type=tmpfs,target=/root/.cache/go-build \
    go run ./scripts/notices -pkgs ./cmd/openbase-agent -goos linux -o internal/agent/third_party_notices.txt && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /openbase-agent ./cmd/openbase-agent

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS runtime
# Chromium pin: the Debian trixie-security package version and an archive
# snapshot that contains it for amd64 and arm64. Both architectures install
# the same Debian package version from the same snapshot, so the image ships
# one Chromium build on each. Bump both together (see docs/browser-image.md,
# "Updating Chromium"; scripts/chromium-bump.sh does it);
# scripts/chromium-freshness.sh fails when CHROMIUM is more than one major
# behind Chrome stable.
ARG SNAPSHOT=20261209T000000Z
ARG CHROMIUM=156.0.8078.129-1~deb13u1
RUN rm /etc/apt/sources.list.d/debian.sources \
 && echo "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/${SNAPSHOT}/ trixie main" > /etc/apt/sources.list \
 && echo "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/${SNAPSHOT}/ trixie-security main" >> /etc/apt/sources.list \
 && apt-get -o Acquire::Retries=3 update \
 && DEBIAN_FRONTEND=noninteractive apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
      chromium="${CHROMIUM}" chromium-common="${CHROMIUM}" ca-certificates libnss3-tools tzdata xvfb tini iptables nftables \
      fonts-liberation fonts-noto-cjk fonts-noto-color-emoji \
      pulseaudio pulseaudio-utils \
 && cd /tmp && apt-get -o Acquire::Retries=3 download fonts-crosextra-carlito fonts-crosextra-caladea \
 && install -d -m 0755 /usr/share/openbase/stealth-fonts /usr/share/doc/openbase/stealth-fonts /etc/openbase \
 && for d in fonts-crosextra-*.deb; do dpkg-deb -x "$d" /tmp/stealth-fonts; done \
 && find /tmp/stealth-fonts -name '*.ttf' -exec install -m 0644 {} /usr/share/openbase/stealth-fonts/ \; \
 && for p in carlito caladea; do install -m 0644 /tmp/stealth-fonts/usr/share/doc/fonts-crosextra-$p/copyright /usr/share/doc/openbase/stealth-fonts/$p-copyright; done \
 && rm -rf /tmp/stealth-fonts /tmp/fonts-crosextra-*.deb /var/lib/apt/lists/* \
 && useradd --uid 10001 --home-dir /tmp --no-create-home --shell /usr/sbin/nologin browser \
 && install -d -m 0755 /etc/chromium/policies/managed
RUN install -d -m 0755 /usr/share/doc/openbase
# Stealth sessions' fonts (docs/stealth.md, "Fonts"): Carlito and Caladea,
# metric-compatible with Calibri and Cambria, outside the system's font
# directories so only the stealth configuration lists them.
COPY --chmod=0644 images/browser/stealth-fonts.conf /etc/openbase/stealth-fonts.conf
RUN FONTCONFIG_FILE=/etc/openbase/stealth-fonts.conf fc-cache /usr/share/openbase/stealth-fonts
USER 10001:10001
EXPOSE 9223

FROM runtime
ENV PATH="/usr/lib/chromium:/usr/local/bin:/usr/bin:/bin"
COPY --from=build /openbase-agent /usr/local/bin/openbase-agent
COPY --chmod=0755 images/browser/entrypoint /usr/local/bin/openbase-entrypoint
# Chromium's managed policy: no file: pages in any session
# (docs/navigation-policies.md). chrome: pages are refused by the gateway's CDP
# filter instead: blocking any chrome: URL here makes Chromium 156 drop its
# CDP connection, which ends the session.
# The directory is created above as root with 0755: a directory COPY creates
# here is unreadable to the browser user, and Chromium then ignores the policy.
COPY --chmod=0644 images/browser/policy.json /etc/chromium/policies/managed/openbase.json
# License texts and notices (docs/licensing.md). openbase-agent licenses
# prints the notices of everything compiled into it.
COPY --chmod=0644 LICENSE /usr/share/doc/openbase/LICENSE
COPY --chmod=0644 LICENSE-AGPL-3.0 /usr/share/doc/openbase/LICENSE-AGPL-3.0
COPY --chmod=0644 NOTICE /usr/share/doc/openbase/NOTICE
COPY --chmod=0644 internal/agent/rrweb/LICENSE /usr/share/doc/openbase/rrweb-LICENSE
LABEL org.opencontainers.image.licenses="AGPL-3.0-only"
ENTRYPOINT ["/usr/local/bin/openbase-entrypoint"]
