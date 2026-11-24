FROM golang:1.27.0-alpine@sha256:4c9fe60190a2a3350ddc51de80d0224b8a6698d12bdfc999fee45ea9d6c46dbc AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY cmd/openbase ./cmd/openbase
RUN --mount=type=tmpfs,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/openbase ./cmd/openbase

FROM alpine:3.23
RUN apk add --no-cache ca-certificates su-exec ffmpeg && \
    addgroup -g 65532 openbase && adduser -D -H -u 65532 -G openbase openbase && \
    mkdir -p /var/lib/openbase/blobs && chown -R openbase:openbase /var/lib/openbase
COPY --from=build /out/openbase /usr/local/bin/openbase
COPY images/browser/seccomp-chromium.json /etc/openbase/seccomp-chromium.json
COPY --chmod=0555 deploy/compose/entrypoint.sh /usr/local/bin/openbase-compose
ENV OPENBASE_SECCOMP_PROFILE=/etc/openbase/seccomp-chromium.json \
    OPENBASE_BLOB_DIR=/var/lib/openbase/blobs
USER 65532:65532
ENTRYPOINT ["openbase"]
CMD ["serve"]
