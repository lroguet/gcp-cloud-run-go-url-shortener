.PHONY: help test coverage vet build run

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

test: ## Run unit tests with race detector
	go test -v -race ./...

coverage: ## Run tests and print per-function coverage report
	go test -race -covermode=atomic -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

vet: ## Run go vet static analysis
	go vet ./...

build: ## Build all packages
	go build ./...

run: ## Run the shortener locally (requires GOOGLE_SHEET_ID)
	@test -n "$(GOOGLE_SHEET_ID)" || { echo "Error: GOOGLE_SHEET_ID is required (e.g., GOOGLE_SHEET_ID=... make run)"; exit 1; }
	go run ./cmd/shortener
