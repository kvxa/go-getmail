BINARY_NAME ?= go-getmail
BIN_DIR     ?= bin
CMD_PKG     ?= ./cmd/go-getmail
GO          ?= go
DOCKER_TAG  ?= go-getmail:local

.PHONY: help build run test race vet fmt check clean docker-build

## Display available commands
help:
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z0-9_-]+:.*?##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Build go-getmail binary into ./bin/go-getmail
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN_DIR)/$(BINARY_NAME) $(CMD_PKG)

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

docker-build: ## Build container image locally
	docker build -t $(DOCKER_TAG) .

clean: ## Remove build artifacts and coverage files
	rm -rf $(BIN_DIR) $(BINARY_NAME) coverage.out
