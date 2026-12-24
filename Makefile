GO_BIN      ?= $(shell if [ -x "$$HOME/.local/bin/mise" ]; then echo "$$HOME/.local/bin/mise exec -- go"; else echo "go"; fi)
NPM_BIN     ?= $(shell command -v npm || ls -d "$$HOME"/.nvm/versions/node/*/bin/npm "$$HOME"/.local/share/fnm/node-versions/*/installation/bin/npm /opt/homebrew/bin/npm /usr/local/bin/npm 2>/dev/null | tail -n 1)

.PHONY: help lint test test-web test-npm audit build build-web build-all npm-pack npm-publish verify verify-local docker-build spike

help:
	@echo "Axon Developer & Verification Targets"
	@echo "  make verify        Full CI gate (arch_check + oss_audit + go vet + go test -race + web build)"
	@echo "  make lint          Run gofmt check, go vet, and architecture boundary check (A1-A6)"
	@echo "  make audit         Run open-source leak & hygiene audit (scripts/oss_audit.sh)"
	@echo "  make test          Run Go unit & race tests (go test -race -count=1 ./...)"
	@echo "  make test-web      Run Web UI typecheck & tests"
	@echo "  make test-npm      Run @tyrantlucifer/axon-cli npm wrapper tests"
	@echo "  make build         Compile bin/axond and bin/axon"
	@echo "  make build-web     Build TypeScript/React Web UI into web/dist"
	@echo "  make build-all     Build Web UI and embed it into bin/axond + bin/axon"
	@echo "  make npm-pack      Cross-compile macOS arm64 + Linux CLIs and pack/smoke-test @tyrantlucifer/axon-cli"
	@echo "  make npm-publish   Publish @tyrantlucifer/axon-cli to https://registry.npmjs.org"
	@echo "  make docker-build  Build multi-stage production Docker image (axon:latest)"
	@echo "  make spike         Inspect local Go/Node toolchains and installed Agent CLIs"

lint:
	@UNFMT=$$($(GO_BIN)fmt -l cmd internal web/embed.go); \
	if [ -n "$$UNFMT" ]; then echo "Unformatted Go files:"; echo "$$UNFMT"; exit 1; fi
	@$(GO_BIN) vet ./...
	@GO_BIN="$(GO_BIN)" bash scripts/arch_check.sh

audit:
	@bash scripts/oss_audit.sh

test:
	@$(GO_BIN) test -race -count=1 ./...

test-web:
	@if [ -z "$(NPM_BIN)" ]; then echo "ERROR: npm not found" >&2; exit 1; fi
	@cd web && PATH="$$(dirname "$(NPM_BIN)"):$$PATH" "$(NPM_BIN)" run typecheck && PATH="$$(dirname "$(NPM_BIN)"):$$PATH" "$(NPM_BIN)" test

test-npm:
	@if [ -z "$(NPM_BIN)" ]; then echo "ERROR: npm not found" >&2; exit 1; fi
	@PATH="$$(dirname "$(NPM_BIN)"):$$PATH" "$(NPM_BIN)" test --prefix npm

build-web:
	@if [ -z "$(NPM_BIN)" ]; then echo "ERROR: npm not found" >&2; exit 1; fi
	@cd web && PATH="$$(dirname "$(NPM_BIN)"):$$PATH" "$(NPM_BIN)" run build

build:
	@mkdir -p bin
	@$(GO_BIN) build -o bin/axond ./cmd/axond
	@$(GO_BIN) build -o bin/axon ./cmd/axon
	@./bin/axond --version && ./bin/axon version

build-all: build-web build

npm-pack:
	@GO_BIN="$(GO_BIN)" bash scripts/release-npm.sh --pack

npm-publish:
	@GO_BIN="$(GO_BIN)" AXON_VERSION="$(AXON_VERSION)" bash scripts/release-npm.sh --publish

docker-build:
	@docker build -f deploy/docker/Dockerfile -t axon:latest .

verify-local:
	@GO_BIN="$(GO_BIN)" bash scripts/arch_check.sh
	@bash scripts/oss_audit.sh
	@$(GO_BIN) vet ./...
	@$(GO_BIN) test -race -count=1 ./...
	@if [ -z "$(NPM_BIN)" ]; then echo "ERROR: npm not found" >&2; exit 1; fi; \
		cd web && PATH="$$(dirname "$(NPM_BIN)"):$$PATH" "$(NPM_BIN)" test && PATH="$$(dirname "$(NPM_BIN)"):$$PATH" "$(NPM_BIN)" run build
	@PATH="$$(dirname "$(NPM_BIN)"):$$PATH" "$(NPM_BIN)" test --prefix npm
	@echo "ALL VERIFICATION GATES PASSED"

verify: verify-local

spike:
	@bash scripts/spike.sh
