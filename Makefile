SHELL := /bin/bash
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/afterfault/openbase/internal/version.Version=$(VERSION)
BROWSER_IMAGE ?= openbase/browser:dev
SERVER_IMAGE ?= openbase/openbase:dev
FUNCTION_IMAGE ?= $(subst /browser:,/functions:,$(BROWSER_IMAGE))

CONTROLLER_GEN ?= go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0
HELM_CHART := deploy/helm/openbase
# Fixed, non-secret values so helm lint/template render without a cluster.
HELM_KEYS := --set secrets.secretKey=helm-check-secret-key-not-a-real-secret-0000 \
  --set secrets.adminKeyValue=helm-check-admin-key --set postgres.password=helm-check

.PHONY: web build test test-integration lint fmt image image-functions image-server conformance tasks spec-sync spec-check clean generate generate-check helm-check k8s-up k8s-down k8s-conformance demos

web:
	cd web && bun install --frozen-lockfile && bun run build

build:
	go build ./...
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase ./cmd/openbase
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase-agent ./cmd/openbase-agent
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase-operator ./cmd/openbase-operator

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

image: image-functions
	docker build -f images/browser/Dockerfile -t $(BROWSER_IMAGE) .

image-functions:
	docker build -f images/functions/Dockerfile -t $(FUNCTION_IMAGE) .

image-server:
	docker build -f images/server/Dockerfile -t $(SERVER_IMAGE) .

conformance:
	./scripts/conformance-local.sh

# Operator API: deepcopy functions and the CRD manifest.
generate:
	$(CONTROLLER_GEN) object paths=./internal/operator/api/...
	$(CONTROLLER_GEN) crd paths=./internal/operator/api/... output:crd:dir=deploy/operator/crd

generate-check: generate
	@git diff --exit-code -- internal/operator/api deploy/operator/crd || (echo 'run make generate'; exit 1)

# Helm chart: lint, render every supported mode, validate the output, and
# check the chart's seccomp profile is the image's.
helm-check:
	cmp images/browser/seccomp-chromium.json $(HELM_CHART)/files/seccomp-chromium.json
	helm lint --strict $(HELM_CHART) $(HELM_KEYS)
	helm lint --strict $(HELM_CHART) -f $(HELM_CHART)/ci/kind-values.yaml $(HELM_KEYS)
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) > /dev/null
	helm template ob $(HELM_CHART) -n openbase -f $(HELM_CHART)/ci/kind-values.yaml --set sessions.runtimeClassName=gvisor $(HELM_KEYS) > /dev/null
	helm template ob $(HELM_CHART) -n openbase --set postgres.bundled=false --set postgres.external.existingSecret=db \
	  --set secrets.existingSecret=keys --set ingress.enabled=true --set persistence.enabled=false \
	  --set sessions.seccomp.profile=runtime/default --set browser.prepull=false --set networkPolicy.enabled=false > /dev/null
	! helm template ob $(HELM_CHART) -n openbase --set postgres.bundled=false > /dev/null 2>&1
	# Without cluster access and without explicit keys the chart refuses to
	# render rather than rotating the keys on every render (GitOps).
	helm template ob $(HELM_CHART) -n openbase 2>&1 | grep -q "cannot generate secret-key"
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set sessions.namespace=kube-system 2>&1 | grep -q "is not allowed"
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --kube-version 1.37.0 --set sessions.runtimeClassName=gvisor \
	  | grep -q "object.spec.runtimeClassName == 'gvisor'"
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --kube-version 1.29.0 | grep -q ValidatingAdmissionPolicy

# Reference cluster (kind + gVisor) and conformance on it; see docs/kubernetes.md.
k8s-up:
	./scripts/k8s-reference-cluster.sh up

k8s-down:
	./scripts/k8s-reference-cluster.sh down

k8s-conformance:
	./scripts/k8s-conformance.sh

tasks:
	cd tasks && bun install --frozen-lockfile && bunx tsx src/cli.ts $(ARGS)

spec-sync:
	python3 scripts/sync-browserbase-spec.py

spec-check:
	python3 scripts/sync-browserbase-spec.py --check

clean:
	rm -rf bin dist

# Rebuild the README and docs demo media (scripts/demos/README.md).
demos:
	scripts/demos/run.sh
