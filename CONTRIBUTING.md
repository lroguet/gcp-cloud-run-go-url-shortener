# Contributing

Thank you for contributing to **Cloud Run Go URL Shortener**!

## Prerequisites

- **Go `1.27+`** (see [`go.mod`](go.mod))
- **Optional linters/security scanners** (used by `make lint` and `make vulncheck`):
  - [`golangci-lint`](https://golangci-lint.run/welcome/install/)
  - [`govulncheck`](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck) (`go install golang.org/x/vuln/cmd/govulncheck@latest`)

Unit tests run completely offline — no GCP project, credentials, or Google Sheet are required to develop and test changes.

## Development Workflow

This repository follows **test-driven development (TDD)**:

1. Write or update unit tests first to describe the expected behavior or reproduce a bug.
2. Run `make test` to confirm the new test fails before your implementation.
3. Implement the change and re-run `make test` until everything passes.

### Package Layout

- `cmd/shortener` — Application entrypoint, config loading, Cloud Logging setup, and HTTP server lifecycle.
- `internal/redirect` — HTTP handler (`/_healthz`, routing, headers, logging), URL validation, and TTL cache.
- `internal/sheets` — Google Sheets API client wrapper.

## Local Checks

Run the local checks before opening a pull request:

```bash
make fmt        # Format Go source files
make vet        # Run go vet static analysis
make lint       # Run golangci-lint (if installed)
make test       # Run unit tests with the race detector
make coverage   # Generate atomic test coverage report
make vulncheck  # Check dependencies for known vulnerabilities (if installed)
```

Other helpful targets: `make bench`, `make build`, `make clean`, and `make help`.

## Security & Secrets Hygiene

- **Never commit real credentials, keys, secrets, or live Sheet IDs.**
- Keep local deployment manifests (`service.yaml`), `.env` files, and JSON credential files untracked (they are listed in [`.gitignore`](.gitignore)).
- Update [`service.example.yaml`](service.example.yaml) using placeholder values whenever adding or changing deployment configuration.

## Pull Requests

- Keep pull requests focused on a single change or logical set of changes.
- Ensure your branch passes all checks defined in [`.github/workflows/ci.yml`](.github/workflows/ci.yml) (`go vet`, `go build`, race-enabled unit tests with coverage, and Docker image build).
- Update [`README.md`](README.md) (and [`service.example.yaml`](service.example.yaml) if applicable) when changing configuration options, HTTP behavior, or developer commands.
