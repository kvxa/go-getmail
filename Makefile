BINARY_NAME ?= go-getmail
BIN_DIR     ?= bin
CMD_PKG     ?= ./cmd/go-getmail
GO          ?= go
LDFLAGS     ?= -s -w
DOCKER_TAG  ?= go-getmail:local
PLATFORMS   ?= linux/amd64,linux/arm64

.PHONY: help build build-all run test race vet fmt check clean docker-build docker-buildx

## Display available commands
help:
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z0-9_-]+:.*?##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Build go-getmail binary into ./bin/go-getmail (honors GOOS/GOARCH)
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(if $(GOOS),GOOS=$(GOOS)) $(if $(GOARCH),GOARCH=$(GOARCH)) $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY_NAME) $(CMD_PKG)

build-all: ## Cross-compile binaries for linux/darwin (amd64, arm64) into ./bin
	@mkdir -p $(BIN_DIR)
	@set -e; for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do \
		os=$${target%/*}; arch=$${target#*/}; \
		echo "Building $(BIN_DIR)/$(BINARY_NAME)-$$os-$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY_NAME)-$$os-$$arch $(CMD_PKG); \
	done

run: build ## Build and run go-getmail with ./go-getmail.yaml
	./$(BIN_DIR)/$(BINARY_NAME)

test: ## Run all unit and integration tests
	$(GO) test -v ./...

race: ## Run all tests with the Go race detector enabled
	$(GO) test -race -v ./...

vet: ## Run go vet static analysis across all packages
	$(GO) vet ./...

fmt: ## Format all Go source files with gofmt
	gofmt -s -w cmd internal

check: vet race ## Run static analysis and race-enabled test suite

docker-build: ## Build container image locally for current architecture
	docker build -t $(DOCKER_TAG) .

docker-buildx: ## Build multi-arch container images (linux/amd64,linux/arm64) via Buildx
	docker buildx build --platform $(PLATFORMS) --provenance=false --sbom=false --output type=image,push=false,oci-mediatypes=false -t $(DOCKER_TAG) .

clean: ## Remove build artifacts and coverage files
	rm -rf $(BIN_DIR) $(BINARY_NAME) dist coverage.out
