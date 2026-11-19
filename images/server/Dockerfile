FROM golang:1.27.0-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY cmd/openbase ./cmd/openbase
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/openbase ./cmd/openbase

FROM alpine:3.23
RUN apk add --no-cache ca-certificates su-exec && \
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
