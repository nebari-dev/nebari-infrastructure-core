.PHONY: help build test test-unit test-integration test-coverage test-race clean fmt vet lint vuln install pre-commit release-snapshot docs starters tofu-lock images-list images-plan images-scan

# Variables
BINARY_NAME=nic
CMD_DIR=./cmd/nic
PKG_DIRS=$(shell go list ./... | grep -v /vendor/)
GO_FILES=$(shell find . -type f -name '*.go' -not -path "./vendor/*")

# Build information
VERSION?=$(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT?=$(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
DATE?=$(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
CLI_PKG=github.com/nebari-dev/nebari-infrastructure-core/internal/cli
LDFLAGS=-ldflags "-s -w -X $(CLI_PKG).version=$(VERSION) -X $(CLI_PKG).commit=$(COMMIT) -X $(CLI_PKG).date=$(DATE)"

help: ## Display this help message
	@echo "Nebari Infrastructure Core - Makefile commands:"
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'

build: ## Build the binary
	@echo "Building $(BINARY_NAME)..."
	CGO_ENABLED=0 go build -trimpath $(LDFLAGS) -o $(BINARY_NAME) $(CMD_DIR)
	@echo "Built $(BINARY_NAME) successfully"

docs: ## Generate CLI and configuration reference documentation
	@mkdir -p docs/reference/cli docs/configuration
	@rm -f docs/reference/cli/*.md docs/configuration/*.md
	go run ./cmd/docgen

starters: ## Generate the Nebi starter workspaces into dist/starters
	@echo "Generating starters..."
	go run ./cmd/starters -out dist/starters

images-list: ## List rendered images and who sets them (needs network for chart repos)
	go run ./cmd/imagepin list

images-plan: ## Show the validated changes to pin NIC-set images by digest, except those in Go code (read-only; needs network for chart repos and image registries)
	go run ./cmd/imagepin plan

images-scan: ## Render NIC, resolve the rendered images to digests and scan each platform's image with Trivy, as CI does (needs network, trivy, jq)
	@rm -rf dist/image-scan && mkdir -p dist/image-scan
	go run ./cmd/imagepin inventory -o dist/image-scan/inventory.json || \
		echo "imagepin reported unresolved images; the scan will fail on them"
	bash scripts/image-scan.sh dist/image-scan/inventory.json dist/image-scan

build-all: ## Build binaries for all platforms
	@echo "Building for all platforms..."
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath $(LDFLAGS) -o $(BINARY_NAME)-linux-amd64 $(CMD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath $(LDFLAGS) -o $(BINARY_NAME)-linux-arm64 $(CMD_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath $(LDFLAGS) -o $(BINARY_NAME)-darwin-amd64 $(CMD_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath $(LDFLAGS) -o $(BINARY_NAME)-darwin-arm64 $(CMD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath $(LDFLAGS) -o $(BINARY_NAME)-windows-amd64.exe $(CMD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -trimpath $(LDFLAGS) -o $(BINARY_NAME)-windows-arm64.exe $(CMD_DIR)
	@echo "Built all platform binaries successfully"

install: ## Install the binary to $GOPATH/bin
	@echo "Installing $(BINARY_NAME)..."
	CGO_ENABLED=0 go install -trimpath $(LDFLAGS) $(CMD_DIR)
	@echo "Installed $(BINARY_NAME) to $(shell go env GOPATH)/bin/$(BINARY_NAME)"

clean: ## Remove build artifacts
	@echo "Cleaning..."
	rm -f $(BINARY_NAME)
	rm -f $(BINARY_NAME)-*
	rm -f coverage.out
	rm -f *.test
	@echo "Cleaned successfully"

fmt: ## Format Go code
	@echo "Running go fmt..."
	gofmt -s -w $(GO_FILES)
	@echo "Formatted successfully"

vet: ## Run go vet
	@echo "Running go vet..."
	go vet $(PKG_DIRS)
	@echo "Vet passed successfully"

lint: ## Run golangci-lint
	@echo "Running golangci-lint..."
	@which golangci-lint > /dev/null || (echo "Error: golangci-lint is not installed. See https://golangci-lint.run/welcome/install/" && exit 1)
	golangci-lint run
	@echo "Lint passed successfully"

vuln: ## Run govulncheck security gate (fails on reachable, fixable vulnerabilities)
	@echo "Running govulncheck gate..."
	@./scripts/govulncheck-gate.sh

test: test-unit ## Run unit tests (default)

test-unit: ## Run unit tests only
	@echo "Running unit tests..."
	go test -v -short $(PKG_DIRS)
	@echo "Unit tests passed successfully"

test-integration: ## Run integration tests (uses testcontainers, requires Docker)
	@echo "Running integration tests with testcontainers..."
	@which docker > /dev/null || (echo "Error: Docker is not installed or not running" && exit 1)
	go test -v -tags=integration ./pkg/providers/cluster/aws -timeout 30m
	@echo "Integration tests passed successfully"

test-all: ## Run all tests (unit + integration)
	@echo "Running all tests..."
	$(MAKE) test-unit
	$(MAKE) test-integration
	@echo "All tests passed successfully"

test-journeys: ## Run user journey tests against the cluster in $KUBECONFIG
	@echo "Running user journey tests..."
	@which pixi > /dev/null || (echo "Error: pixi is not installed (https://pixi.sh)" && exit 1)
	cd tests/user_journeys && pixi run test
	@echo "User journey tests passed successfully"

test-journeys-lib: ## Run tests of the journey library itself (no cluster needed)
	cd tests/user_journeys && pixi run test-lib

LOCAL_CONFIG?=./examples/local-config.yaml
REGEN_APPS?=

test-coverage: ## Run unit tests with coverage
	@echo "Running unit tests with coverage..."
	go test -v -short -coverprofile=coverage.out -covermode=atomic $(PKG_DIRS)
	go tool cover -func=coverage.out
	@echo "Coverage report generated: coverage.out"

test-race: ## Run unit tests with race detection
	@echo "Running unit tests with race detection..."
	go test -v -short -race $(PKG_DIRS)
	@echo "Race tests passed successfully"

check: fmt vet lint test ## Run all checks (fmt, vet, lint, test)
	@echo "All checks passed successfully"

pre-commit: ## Install pre-commit hooks
	@echo "Installing pre-commit hooks..."
	@which pre-commit > /dev/null || (echo "Error: pre-commit is not installed. Install with: pip install pre-commit" && exit 1)
	pre-commit install
	@echo "Pre-commit hooks installed successfully"

pre-commit-run: ## Run pre-commit hooks on all files
	@echo "Running pre-commit hooks..."
	pre-commit run --all-files

release-snapshot: ## Create a snapshot release (local testing)
	@echo "Creating snapshot release..."
	@which goreleaser > /dev/null || (echo "Error: goreleaser is not installed. See https://goreleaser.com/install/" && exit 1)
	goreleaser release --snapshot --clean
	@echo "Snapshot release created successfully"

deps: ## Download Go dependencies
	@echo "Downloading dependencies..."
	go mod download
	go mod verify
	@echo "Dependencies downloaded successfully"

deps-update: ## Update Go dependencies
	@echo "Updating dependencies..."
	go get -u ./...
	go mod tidy
	@echo "Dependencies updated successfully"

CLUSTER_PROVIDERS ?= $(patsubst pkg/providers/cluster/%/templates/main.tf,%,$(wildcard pkg/providers/cluster/*/templates/main.tf))
TOFU_PLATFORMS := linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64

tofu-lock: ## Regenerate OpenTofu provider lockfiles (UPGRADE=1 to bump provider versions)
	@for p in $(CLUSTER_PROVIDERS); do \
		echo "==> $$p"; \
		( cd pkg/providers/cluster/$$p/templates && \
			trap 'rm -rf .terraform' EXIT && \
			tofu init -backend=false -input=false $(if $(filter 1,$(UPGRADE)),-upgrade) && \
			tofu providers lock $(addprefix -platform=,$(TOFU_PLATFORMS)) ) || exit 1; \
	done

.DEFAULT_GOAL := help
