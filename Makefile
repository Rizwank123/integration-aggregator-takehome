# Makefile for the Integration Aggregator service.
#
#   make up     - bring up minikube, OpenBao (with oauthapp plugin), and the
#                 service (idempotent: safe to run twice).
#   make down   - tear everything down.
#   make build  - build the Go binary.
#   make run    - run the service locally.
#   make test   - run unit tests.
#   make perf   - run the k6 performance test against a running service.
#
# Secrets (OPENBAO_TOKEN, REDIRECT_URL) are read from a local .env file and
# injected into the cluster at deploy time via a Kubernetes Secret. They are
# never committed to the repository (.gitignore covers .env).

SHELL := /bin/bash
.ONESHELL:
.SHELLFLAGS := -eu -o pipefail -c

# ---- Configuration (override via environment) ----
MINIKUBE ?= minikube
KUBECTL ?= kubectl
HELM ?= helm
GO ?= go

NAMESPACE ?= default
RELEASE ?= integration-aggregator
CHART := deploy/helm/integration-aggregator
IMAGE := ghcr.io/rizwank123/integration-aggregator-takehome:latest
PORT ?= 8080

ENV_FILE ?= .env
OPENAO_CHART := https://openbao.github.io/openbao-helm
OPENAO_RELEASE := openbao

.PHONY: all build run test up down perf clean helm-deps openbao-deploy service-deploy

all: build

# ---- Build / run / test (local, no cluster) ----

build:
	$(GO) build -o bin/aggregator ./cmd/aggregator

run: build
	@if [ ! -f "$(ENV_FILE)" ]; then \
		echo "Missing $(ENV_FILE). Copy .env.example and fill in secrets."; \
		exit 1; \
	fi
	set -a; . ./$(ENV_FILE); set +a
	./bin/aggregator \
		-addr :$(PORT) \
		-openbao-url "$${OPENBAO_URL:-http://localhost:8200}" \
		-openbao-mount "$${OPENBAO_MOUNT:-oauth2}" \
		-openbao-token "$${OPENBAO_TOKEN}" \
		-redirect-url "$${REDIRECT_URL}" \
		-scopes "$${SCOPES}"

test:
	$(GO) test ./...
	$(GO) vet ./...

# ---- Cluster lifecycle ----

# `make up` is idempotent: each step checks current state before acting.
up:
	@echo "==> Ensuring minikube cluster"
	@if ! $(MINIKUBE) status >/dev/null 2>&1; then \
		$(MINIKUBE) start; \
	else \
		echo "minikube already running"; \
	fi
	$(MINIKUBE) addons enable ingress >/dev/null 2>&1 || true

	@echo "==> Ensuring Helm"
	@if ! command -v $(HELM) >/dev/null 2>&1; then \
		echo "Helm not found; install it (https://helm.sh/docs/intro/install/)"; \
		exit 1; \
	fi

	@echo "==> Deploying OpenBao"
	@$(HELM) repo add openbao $(OPENAO_CHART) >/dev/null 2>&1 || true
	$(HELM) repo update >/dev/null 2>&1
	$(HELM) upgrade --install $(OPENAO_RELEASE) openbao/openbao \
		--namespace $(NAMESPACE) --create-namespace \
		--set dev=true \
		--wait

	@echo "==> Loading env and creating Kubernetes secret (from local .env, not committed)"
	@if [ ! -f "$(ENV_FILE)" ]; then \
		echo "Missing $(ENV_FILE). See .env.example."; \
		exit 1; \
	fi
	set -a; . ./$(ENV_FILE); set +a
	$(KUBECTL) create secret generic $(RELEASE)-env \
		--namespace $(NAMESPACE) \
		--from-literal=openbao-token="$$OPENBAO_TOKEN" \
		--from-literal=redirect-url="$$REDIRECT_URL" \
		--dry-run=client -o yaml | $(KUBECTL) apply -f -

	@echo "==> Registering oauthapp plugin and policy in OpenBao"
	# Port-forward OpenBao, then configure the plugin via the OpenBao API.
	@$(MAKE) openbao-deploy

	@echo "==> Building and deploying service image"
	$(MAKE) service-deploy

	@echo "==> Integration Aggregator is up"
	@echo "    Service:   $(MINIKUBE) service $(RELEASE) --namespace $(NAMESPACE) --url"
	@echo "    OpenBao:   $(MINIKUBE) service $(OPENAO_RELEASE) --namespace $(NAMESPACE) --url"

down:
	@echo "==> Uninstalling service chart"
	-$(HELM) uninstall $(RELEASE) --namespace $(NAMESPACE) 2>/dev/null || true
	@echo "==> Uninstalling OpenBao"
	-$(HELM) uninstall $(OPENAO_RELEASE) --namespace $(NAMESPACE) 2>/dev/null || true
	@echo "==> Stopping minikube"
	-$(MINIKUBE) stop 2>/dev/null || true
	@echo "done"

# ---- OpenBao plugin setup (run against port-forwarded OpenBao) ----

openbao-deploy:
	@echo "    Configuring OpenBao plugin via port-forward"
	@kubectl port-forward svc/$(OPENAO_RELEASE) 8200:8200 --namespace $(NAMESPACE) & \
		PF_PID=$$!; \
		for i in $$(seq 1 30); do \
			if curl -sf http://127.0.0.1:8200/v1/sys/health >/dev/null 2>&1; then break; fi; \
			sleep 1; \
		done; \
		set -a; . ./$(ENV_FILE); set +a; \
		# Register plugin (idempotent: ignores 'already registered' errors) \
		curl -s -X POST http://127.0.0.1:8200/v1/sys/plugins/catalog/oauthapp \
			-H "X-Vault-Token: $$OPENBAO_TOKEN" \
			-d '{"command":"oauthapp","sha256":"","args":[]}' >/dev/null 2>&1 || true; \
		# Enable secrets engine at mount path \
		curl -s -X POST http://127.0.0.1:8200/v1/sys/mounts/oauth2 \
			-H "X-Vault-Token: $$OPENBAO_TOKEN" \
			-d '{"type":"oauthapp"}' >/dev/null 2>&1 || true; \
		# Least-privilege policy for the service \
		curl -s -X PUT http://127.0.0.1:8200/v1/sys/policies/aggregator \
			-H "X-Vault-Token: $$OPENBAO_TOKEN" \
			-d '{"path":"oauth2/*","policy":{"capabilities":["read","update","list"]}}' >/dev/null 2>&1 || true; \
		kill $$PF_PID 2>/dev/null || true
	@echo "    OpenBao plugin configured"

# ---- Service deployment via Helm ----

service-deploy:
	@echo "    Building container image"
	docker build -t $(IMAGE) -f docker/Dockerfile .
	$(MINIKUBE) image load $(IMAGE)

	@echo "    Installing/upgrading Helm chart (idempotent)"
	set -a; . ./$(ENV_FILE); set +a
	for i in $$(seq 1 5); do \
		if $(HELM) upgrade --install $(RELEASE) $(CHART) \
			--namespace $(NAMESPACE) --create-namespace \
			--set image.repository=ghcr.io/rizwank123/integration-aggregator-takehome \
			--set image.tag=latest \
			--set openbao.url="$$OPENBAO_URL" \
			--set openbao.mount="$$OPENBAO_MOUNT" \
			--set redirectURL="$$REDIRECT_URL" \
			--set scopes="$$SCOPES"; then \
			break; \
		fi; \
		echo "    Helm install attempt $$i failed, retrying in 5s..."; \
		sleep 5; \
	done
	@echo "    Waiting for deployment to be ready"
	for i in $$(seq 1 12); do \
		if $(KUBECTL) wait --for=condition=available deployment/$(RELEASE) \
			--namespace $(NAMESPACE) --timeout=60s; then \
			break; \
		fi; \
		echo "    Wait attempt $$i failed, retrying in 5s..."; \
		sleep 5; \
	done

# ---- Performance test ----

perf:
	@if ! command -v k6 >/dev/null 2>&1; then \
		echo "k6 not found; install it (https://k6.io/docs/getting-started/installation)"; \
		exit 1; \
	fi
	k6 run perf/load-test.js

clean:
	rm -rf bin/
