.PHONY: help fmt lint vulncheck vet build test coverage bench run clean

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

fmt: ## Format Go source files with gofmt
	gofmt -s -w .

lint: ## Run golangci-lint static analysis
	golangci-lint run ./...

vulncheck: ## Run govulncheck vulnerability analysis
	govulncheck ./...

vet: ## Run go vet static analysis
	go vet ./...

build: ## Build all packages
	go build ./...

test: ## Run unit tests with race detector
	go test -v -race ./...

coverage: ## Run tests and print per-function coverage report
	go test -race -covermode=atomic -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

bench: ## Run benchmarks with memory allocation stats
	go test -bench=. -benchmem -run='^$$' ./...

run: ## Run the shortener locally (requires GOOGLE_SHEET_ID)
	@test -n "$(GOOGLE_SHEET_ID)" || { echo "Error: GOOGLE_SHEET_ID is required (e.g., GOOGLE_SHEET_ID=... make run)"; exit 1; }
	go run ./cmd/shortener

clean: ## Remove build, test, and coverage artifacts
	rm -f shortener coverage.out coverage.html junit.xml
