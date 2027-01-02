# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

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
HELM_OUT := $(or $(TMPDIR),/tmp)/openbase-helm-check.yaml

.PHONY: web build test test-integration lint fmt image image-functions image-server conformance tasks spec-sync spec-check llms clean generate generate-check helm-check license-check license-fix notices k8s-up k8s-down k8s-conformance demos

web:
	cd web && bun install --frozen-lockfile && bun run build

build:
	go build ./...
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase ./cmd/openbase
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase-agent ./cmd/openbase-agent
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/openbase-operator ./cmd/openbase-operator

test:
	go test -race -count=1 ./...

# cmd/openbase alone took 846 s of the old 15 m on main (2026-11-28), so a
# busy runner host ran it out of time; the timeout is a hang guard. CI runs
# this in parallel parts (scripts/ci-integration-shard.sh), each with its own
# INTEGRATION_PKGS, INTEGRATION_FLAGS and, from the environment, INTEGRATION_RUN
# (a -run pattern).
INTEGRATION_PKGS ?= ./...
test-integration:
	go test -race -count=1 -tags integration -timeout 60m $(INTEGRATION_FLAGS) $${INTEGRATION_RUN:+-run "$$INTEGRATION_RUN"} $(INTEGRATION_PKGS)

# License layout (LICENSE, docs/licensing.md): SPDX headers, no Apache-2.0
# file importing AGPL code, manifest license fields.
license-check:
	go run ./scripts/spdx

license-fix:
	go run ./scripts/spdx -fix

# THIRD_PARTY_NOTICES for the openbase binary, as the release ships it
# (run make web first). The browser images generate the agent's own.
notices:
	go run ./scripts/notices -pkgs ./cmd/openbase -goos darwin,linux,windows \
	  -web internal/web/dist/.vite/license.md -o THIRD_PARTY_NOTICES

lint:
	@test -z "$$(gofmt -l $$(git ls-files '*.go'))" || (gofmt -l $$(git ls-files '*.go'); echo 'gofmt needed'; exit 1)
	go vet ./...
	go vet -tags 'integration gate' ./...
	golangci-lint run ./...
	go run ./scripts/guardrails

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

# /llms-full.txt: regenerate after editing docs/llms/llms.txt or a document it carries.
llms:
	OPENBASE_UPDATE_LLMS=1 go test -count=1 -run TestLLMSFullIsCurrent ./docs/llms

# Operator API: deepcopy functions and the CRD manifest.
generate:
	$(CONTROLLER_GEN) object:headerFile=scripts/spdx/boilerplate.go.txt paths=./internal/operator/api/...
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
	  | grep -q "object.spec.runtimeClassName in \['gvisor'\]"
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --kube-version 1.29.0 | grep -q ValidatingAdmissionPolicy
	# Scaling: one replica keeps Recreate and no PDB; three replicas on a
	# ReadWriteOnce volume roll, get a PDB and a required podAffinity.
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) | grep -q "type: Recreate"
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) | grep -q -e PodDisruptionBudget -e podAffinity
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set controlPlane.replicas=3 > $(HELM_OUT)
	grep -q "replicas: 3" $(HELM_OUT) && grep -q "type: RollingUpdate" $(HELM_OUT) && grep -q "kind: PodDisruptionBudget" $(HELM_OUT)
	grep -q "requiredDuringSchedulingIgnoredDuringExecution" $(HELM_OUT) && grep -q "fieldPath: metadata.name" $(HELM_OUT)
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set controlPlane.replicas=3 --set 'persistence.accessModes={ReadWriteMany}' | grep -q podAffinity
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set controlPlane.replicas=3 --set persistence.enabled=false 2>&1 | grep -q "needs shared blob storage"
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set controlPlane.autoscaling.enabled=true > $(HELM_OUT)
	grep -q "kind: HorizontalPodAutoscaler" $(HELM_OUT) && grep -q "kind: PodDisruptionBudget" $(HELM_OUT)
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set controlPlane.autoscaling.enabled=true -s templates/deployment.yaml | grep -q "replicas:"
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set controlPlane.autoscaling.enabled=true --set controlPlane.autoscaling.keda.enabled=true > $(HELM_OUT)
	grep -q "kind: ScaledObject" $(HELM_OUT) && grep -q "kind: TriggerAuthentication" $(HELM_OUT) && ! grep -q "kind: HorizontalPodAutoscaler" $(HELM_OUT)
	grep -q "status IN ('PENDING','RUNNING')" $(HELM_OUT) && grep -q "kubernetes.io/metadata.name: keda" $(HELM_OUT)
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set controlPlane.autoscaling.keda.enabled=true 2>&1 | grep -q "keda.enabled needs"
	# Warm pools: a gVisor pool on a gVisor installation and a runc default.
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --kube-version 1.37.0 -f $(HELM_CHART)/ci/warm-values.yaml > $(HELM_OUT)
	grep -q 'value: "fast:size=2,max=6,headless=true,viewport=1280x720,runtimeClass=gvisor,ratio=0.25;slow:size=1,maxAge=10m"' $(HELM_OUT)
	grep -q "object.spec.runtimeClassName in \['kata', 'gvisor'\]" $(HELM_OUT) && grep -q "verbs: \[get, list, watch, create, delete, patch\]" $(HELM_OUT)
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set sessions.warmPool.size=3 | grep -q 'name: OPENBASE_WARM_POOL_SIZE, value: "3"'
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) -f $(HELM_CHART)/ci/warm-values.yaml --set sessions.warmPool.size=3 | grep -q OPENBASE_WARM_POOLS
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) -f $(HELM_CHART)/ci/warm-values.yaml --set sessions.warmPool.size=3 | grep -q OPENBASE_WARM_POOL_SIZE
	# Defaults: gVisor sessions with a two-browser warm pool.
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) > $(HELM_OUT)
	grep -q 'name: OPENBASE_K8S_RUNTIME_CLASS, value: "gvisor"' $(HELM_OUT) && grep -q 'name: OPENBASE_WARM_POOL_SIZE, value: "2"' $(HELM_OUT)
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set 'sessions.warmPool.pools[0].name=x' --set 'sessions.warmPool.pools[0].sise=2' 2>&1 | grep -q 'unknown key "sise"'
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --kube-version 1.37.0 --set "sessions.runtimeClassName=a'b" 2>&1 | grep -q "not a valid RuntimeClass name"
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set service.sessionAffinity=ClientIP | grep -q "sessionAffinity: ClientIP"
	rm -f $(HELM_OUT)
	# Release pinning: the chart, its appVersion and the operator manifest
	# carry one release tag, and no rendered image is :latest or unpinned
	# (helper images also by digest).
	./scripts/release-version.sh check
	helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) | ./scripts/check-pinned-images.sh
	helm template ob $(HELM_CHART) -n openbase --set postgres.bundled=false --set postgres.external.existingSecret=db \
	  --set secrets.existingSecret=keys --set browser.prepull=false | ./scripts/check-pinned-images.sh
	./scripts/check-pinned-images.sh deploy/operator/operator.yaml deploy/operator/ci/postgres.yaml
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set image.tag=latest 2>/dev/null | ./scripts/check-pinned-images.sh 2>/dev/null
	! helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) --set nodeSetup.image=busybox:1.37 2>/dev/null | ./scripts/check-pinned-images.sh 2>/dev/null
	# The internal (agent) listener is never published: its Service stays
	# ClusterIP whatever type the public Service has.
	test "$$(helm template ob $(HELM_CHART) -n openbase $(HELM_KEYS) -s templates/service.yaml --set service.type=LoadBalancer \
	  | grep -c '^  type: ClusterIP')" = 1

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
