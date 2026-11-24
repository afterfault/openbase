SHELL := /bin/bash
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/afterfault/openbase/internal/version.Version=$(VERSION)
BROWSER_IMAGE ?= openbase/browser:dev
SERVER_IMAGE ?= openbase/openbase:dev

.PHONY: web build test test-integration lint fmt image image-server conformance tasks spec-sync spec-check clean

web:
	cd web && bun install --frozen-lockfile && bun run build

build:
	go build ./...
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase ./cmd/openbase
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase-agent ./cmd/openbase-agent

test:
	go test -race -count=1 ./...

test-integration:
	go test -race -count=1 -tags integration -timeout 15m ./...

lint:
	@test -z "$$(gofmt -l $$(git ls-files '*.go'))" || (gofmt -l $$(git ls-files '*.go'); echo 'gofmt needed'; exit 1)
	go vet ./...
	golangci-lint run ./...

fmt:
	gofmt -w $$(git ls-files '*.go')

image:
	docker build -f images/browser/Dockerfile -t $(BROWSER_IMAGE) .

image-server:
	docker build -f images/server/Dockerfile -t $(SERVER_IMAGE) .

conformance:
	./scripts/conformance-local.sh

tasks:
	cd tasks && bun install --frozen-lockfile && bunx tsx src/cli.ts $(ARGS)

spec-sync:
	python3 scripts/sync-browserbase-spec.py

spec-check:
	python3 scripts/sync-browserbase-spec.py --check

clean:
	rm -rf bin dist
