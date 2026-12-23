# Cloud Run Go URL Shortener

[![CI](https://github.com/lroguet/gcp-cloud-run-go-url-shortener/actions/workflows/ci.yml/badge.svg)](https://github.com/lroguet/gcp-cloud-run-go-url-shortener/actions/workflows/ci.yml)
[![Codecov](https://img.shields.io/codecov/c/github/lroguet/gcp-cloud-run-go-url-shortener)](https://codecov.io/gh/lroguet/gcp-cloud-run-go-url-shortener)
![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

A lightweight, serverless URL shortener and dynamic redirector written in Go for **Google Cloud Run**, powered by a **Google Sheet** as its live backend database.

---

## Contents

- [Features](#features)
- [How It Works](#how-it-works)
- [Google Sheet Format](#google-sheet-format)
- [Deployment Guide](#deployment-guide)
- [Configuration](#configuration)
- [Local Development & Testing](#local-development--testing)
- [Custom Domain (Optional)](#custom-domain-optional)
- [Security](#security)
- [Troubleshooting](#troubleshooting)
- [Contributing](#contributing)
- [License](#license)

---

## Features

- **Zero-database operations** — Add, edit, or remove shortcuts directly in a Google Sheet with no redeploy.
- **Smart prefix routing** — Case-insensitive matching, longest-prefix multi-segment shortcuts, subpath forwarding, and query parameter preservation.
- **Resilient caching** — In-memory TTL cache with singleflight cold-start deduplication, non-blocking stale reads during concurrent refreshes, and stale-if-error fallback with capped exponential backoff so temporary Google Sheets API errors do not break redirects.
- **Instant link updates** — Uses `302 Found` redirects with `Cache-Control: no-store` so browsers do not cache old destinations when you edit the Sheet.
- **Minimal & secure** — Runs as a static Go binary in `distroless/static-debian12:nonroot`, validates `http://` / `https://` targets, sets defensive HTTP headers, redacts query parameters from redirect logs, and requires **zero GCP IAM roles** on its runtime service account.
- **Cloud-native observability & probes** — Emits Cloud Logging–compatible JSON logs (`severity` with `WARN` mapped to `WARNING`, `message`, and structured `http.Server` error logs), exposes `/_healthz` for Cloud Run probes, and shuts down gracefully on `SIGTERM`.

---

## How It Works

```mermaid
flowchart LR
    U["User / Browser"] -->|"GET /docs/net/http?q=1"| CR["Cloud Run (Go Shortener)"]
    CR -->|"Cache hit (within CACHE_TTL)"| R["302 Found Redirect"]
    CR -->|"Cache miss / refresh"| GS["Google Sheets API (Read-Only)"]
    GS -->|"Columns A:B (or stale cache on error)"| CR
```

When the cache is cold, concurrent requests are deduplicated into a single Google Sheets fetch (if that initial fetch fails before the cache is ever populated, the server returns HTTP `500`). Once warm, an expired TTL triggers a synchronous refresh on the arriving request while concurrent requests receive stale cached data immediately. On transient Sheets API errors, the server continues serving stale entries and retries with exponential backoff capped at `max(CACHE_TTL, 5m)`.

### Package Layout

- `cmd/shortener` — Entrypoint, fail-fast environment configuration, Cloud Logging JSON logger setup, and graceful HTTP server lifecycle.
- `internal/redirect` — HTTP handler (`/_healthz`, prefix routing, defensive headers, query-redacted logging), URL validation, and TTL cache.
- `internal/sheets` — Read-only Google Sheets API client fetching columns `A:B`.

---

## Google Sheet Format

Store your shortcut mappings in columns `A` and `B` of a Google Sheet. Extra columns (`C+`) are ignored and can be used for notes or descriptions:

| Column A (Shortcut) | Column B (Destination URL) | Column C (Notes — ignored) |
| --- | --- | --- |
| `Shortcut` | `Destination URL` *(header row is skipped with a warning)* | `Description` |
| `gh` | `https://github.com/lroguet/gcp-cloud-run-go-url-shortener` | `Project repo` |
| `docs` | `https://pkg.go.dev` | `Go packages` |
| `docs/go` | `https://go.dev/doc` | `Go official docs` |

### Parsing Rules

- **Columns `A:B` only**: Only columns `A` and `B` are read; columns `C+` are ignored.
- **Case-insensitive & trimmed**: Leading/trailing whitespace and `/` characters are stripped from shortcuts (e.g., ` /Docs/ ` matches `/docs`).
- **Silent skips**: Blank, short (fewer than 2 columns), or non-string rows are skipped silently.
- **Validated targets**: Only absolute `http://` and `https://` URLs with a non-empty hostname (rejecting hostless URLs like `http://:80`) are loaded. Rows with an invalid Column B — including a header row like `Shortcut | Destination URL` — are skipped with a `WARNING` log entry (`skipping invalid shortcut URL`).
- **Duplicate shortcuts**: If the same shortcut appears multiple times, the last row wins and a `WARNING` log entry (`duplicate shortcut, overwriting previous value`) is logged.
- **Fail-fast startup**: The server exits immediately at startup if `GOOGLE_SHEET_ID` is missing or if `CACHE_TTL`, `HOME_REDIRECT`, or `404_REDIRECT` is invalid.

### Redirect Behavior Examples

| Incoming Request | Result | Reason |
| --- | --- | --- |
| `GET /_healthz` *(or `HEAD`)* | `200 OK` | Health check probe (does not query Google Sheets) |
| `GET /gh` | `302` → `https://github.com/lroguet/gcp-cloud-run-go-url-shortener` | Exact match |
| `GET /DOCS` | `302` → `https://pkg.go.dev` | Case-insensitive match |
| `GET /docs/go` | `302` → `https://go.dev/doc` | Longest-prefix multi-segment match |
| `GET /docs/net/http?tab=doc` | `302` → `https://pkg.go.dev/net/http?tab=doc` | Subpath forwarded + query preserved |
| `GET /` | `302` → `HOME_REDIRECT` *(or `404` HTML if unset)* | Root path handler |
| `GET /unknown` | `302` → `404_REDIRECT` *(or `404` plain text if unset)* | Unmatched shortcut handler |

---

## Deployment Guide

### Prerequisites

- A Google Cloud project with billing enabled
- The [Google Cloud CLI (`gcloud`)](https://cloud.google.com/sdk/docs/install) authenticated (`gcloud auth login`)
- A Google Sheet populated with your shortcuts (see [Google Sheet Format](#google-sheet-format))

### 1. Set Environment Variables

Open your Google Sheet and copy the `<SHEET_ID>` from the browser URL:

```text
https://docs.google.com/spreadsheets/d/<SHEET_ID>/edit#gid=0
```

Export your project settings once so every command below can be copied verbatim:

```bash
export PROJECT_ID="your-gcp-project-id"
export REGION="europe-west1"              # e.g., us-central1, europe-west1
export AR_REPO="url-shortener"            # Artifact Registry repository name
export SERVICE_ACCOUNT="url-shortener"    # Dedicated least-privilege SA name
export SHEET_ID="your-google-sheet-id"
```

### 2. Enable Required GCP APIs

```bash
gcloud services enable \
  sheets.googleapis.com \
  run.googleapis.com \
  cloudbuild.googleapis.com \
  artifactregistry.googleapis.com \
  --project "$PROJECT_ID"
```

### 3. Create a Least-Privilege Service Account & Share the Sheet

Create a dedicated runtime service account rather than reusing the default Compute Engine service account:

```bash
gcloud iam service-accounts create "$SERVICE_ACCOUNT" \
  --display-name="Cloud Run URL Shortener" \
  --project "$PROJECT_ID"
```

> [!IMPORTANT]
> **No GCP IAM roles are required** for this service account. Google Sheets access is controlled solely by sharing the Sheet with the service account email, Cloud Run forwards `stdout` logs to Cloud Logging automatically, and container images are pulled by the Cloud Run Service Agent.
>
> The user or CI/CD identity running the deployment only needs `iam.serviceAccounts.actAs` (included in `roles/iam.serviceAccountUser` or project Owner/Editor) on this service account.

Now grant the service account read-only access to your Google Sheet:

1. Print the full service account email:
   ```bash
   echo "${SERVICE_ACCOUNT}@${PROJECT_ID}.iam.gserviceaccount.com"
   ```
2. Open your Google Sheet and click **Share** in the top-right corner.
3. Paste the service account email into **Add people, groups, and calendar events**.
4. Set its role to **Viewer** (read-only access is sufficient).
5. Uncheck **Notify people** (service accounts cannot receive email) and click **Share**.

> [!NOTE]
> By default, the service reads from the first tab of the spreadsheet. To use a specific tab instead, set `SHEET_NAME` to the tab name shown at the bottom of the Sheet.

### 4. Build & Deploy

Choose either the one-command **Quickstart** or the declarative **Manifest** workflow:

#### Option A: Quickstart (`gcloud run deploy --source .`)

Builds the container with Cloud Build and deploys to Cloud Run in a single step:

```bash
gcloud run deploy url-shortener \
  --source . \
  --region "$REGION" \
  --project "$PROJECT_ID" \
  --service-account "${SERVICE_ACCOUNT}@${PROJECT_ID}.iam.gserviceaccount.com" \
  --set-env-vars "GOOGLE_SHEET_ID=${SHEET_ID},HOME_REDIRECT=https://example.com,404_REDIRECT=https://github.com/lroguet/gcp-cloud-run-go-url-shortener" \
  --allow-unauthenticated
```

#### Option B: Declarative Manifest (`service.example.yaml`)

`service.example.yaml` includes production-ready defaults (`maxScale: "5"`, `containerConcurrency: 100`, `timeoutSeconds: 15`, `CACHE_TTL: "30s"`, and `startupProbe`/`livenessProbe` on `/_healthz`). Bounding `maxScale` alongside `CACHE_TTL` caps total Google Sheets API read requests across instances during traffic spikes.

1. Create an Artifact Registry Docker repository (first time only):
   ```bash
   gcloud artifacts repositories create "$AR_REPO" \
     --repository-format=docker \
     --location="$REGION" \
     --project="$PROJECT_ID"
   ```
2. Build and push a **tagged** container image (e.g., using the Git commit SHA):
   ```bash
   export IMAGE_TAG="$(git rev-parse --short HEAD)"

   gcloud builds submit \
     --tag "${REGION}-docker.pkg.dev/${PROJECT_ID}/${AR_REPO}/shortener:${IMAGE_TAG}" \
     --project "$PROJECT_ID"
   ```
   > [!TIP]
   > Always use an explicit tag (such as a Git SHA or release version) instead of relying on an untagged `:latest` reference — `gcloud run services replace` may not roll out a new revision if the image string in `service.yaml` has not changed.
3. Copy `service.example.yaml` to `service.yaml` (git-ignored so real IDs are never committed) and replace the placeholder values, including `:YOUR_IMAGE_TAG`:
   ```bash
   cp service.example.yaml service.yaml
   ```
4. Deploy the service and grant public invoker access:
   ```bash
   gcloud run services replace service.yaml \
     --region "$REGION" \
     --project "$PROJECT_ID"

   gcloud run services add-iam-policy-binding url-shortener \
     --member="allUsers" \
     --role="roles/run.invoker" \
     --region "$REGION" \
     --project "$PROJECT_ID"
   ```
   > [!NOTE]
   > `add-iam-policy-binding` adds public access without disturbing other IAM bindings on the service. If you prefer declarative IAM via `policy.yaml` (`gcloud run services set-iam-policy url-shortener policy.yaml`), be aware that `set-iam-policy` **replaces all existing IAM bindings** on the service.

> [!WARNING]
> Granting `roles/run.invoker` to `allUsers` (via `--allow-unauthenticated`, `add-iam-policy-binding`, or `policy.yaml`) makes the URL shortener publicly accessible without authentication. In corporate GCP organizations with the **Domain Restricted Sharing** policy enabled, this step may be blocked unless an exception is configured.

### 5. Verify Deployment

Fetch your service URL and test both the health probe and a shortcut from your Sheet:

```bash
SERVICE_URL=$(gcloud run services describe url-shortener \
  --region "$REGION" \
  --project "$PROJECT_ID" \
  --format 'value(status.url)')

curl -I "${SERVICE_URL}/_healthz"
curl -I "${SERVICE_URL}/gh"
```

`/_healthz` should return `HTTP/2 200` and `/gh` should return `HTTP/2 302` with a `location:` header pointing to your destination URL.

---

## Configuration

The server validates `GOOGLE_SHEET_ID`, `CACHE_TTL`, `HOME_REDIRECT`, and `404_REDIRECT` at startup and exits immediately if any value is invalid.

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `GOOGLE_SHEET_ID` | Yes | — | ID of the Google Sheet containing the URL mappings. |
| `SHEET_NAME` | No | *(first tab)* | Optional tab name within the spreadsheet. |
| `HOME_REDIRECT` | No | — | Absolute `http://`/`https://` destination URL for `/`. When unset, returns HTTP `404` HTML. |
| `404_REDIRECT` | No | — | Absolute `http://`/`https://` destination URL for unmatched shortcuts. When unset, returns HTTP `404` plain text (`service.example.yaml` pre-populates the GitHub repository URL). |
| `CACHE_TTL` | No | `5s` | Duration to cache Sheet mappings (positive Go duration, e.g., `30s`, `1m`). `service.example.yaml` sets `30s`. |
| `PORT` | No | `8080` | Port to listen on. |
| `LISTEN_ADDR` | No | *(all interfaces)* | Optional host/IP address to bind to (combined with `PORT`, e.g., `127.0.0.1`). |

> [!TIP]
> **Tuning `CACHE_TTL`**: The `5s` code default makes Sheet edits visible almost immediately. Under higher traffic or multiple Cloud Run instances, increasing `CACHE_TTL` (e.g., `30s`–`5m`) and capping `maxScale` reduces Sheets API calls and helps stay well within per-minute read quotas.

---

## Local Development & Testing

### Prerequisites

- **Go `1.27+`**
- Unit tests run **completely offline** without GCP credentials or a Google Sheet.

### Running Against a Real Google Sheet

To run the server locally against a live Sheet, authenticate Application Default Credentials with the Sheets read-only scope (using an account with Viewer access to your Sheet):

```bash
gcloud auth application-default login \
  --scopes=https://www.googleapis.com/auth/spreadsheets.readonly,https://www.googleapis.com/auth/cloud-platform
```

If the Google Sheets API rejects user ADC requests with a missing quota project error, set your quota project explicitly:

```bash
gcloud auth application-default set-quota-project "$PROJECT_ID"
```

### Make Targets

| Target | Description |
| --- | --- |
| `make help` | List available Makefile targets |
| `make test` | Run unit tests with `-race` (offline, no GCP credentials needed) |
| `make coverage` | Run tests with atomic coverage and print per-function summary |
| `make bench` | Run Go benchmarks |
| `make fmt` | Format Go source files (`gofmt`) |
| `make vet` | Run `go vet` static analysis |
| `make lint` | Run `golangci-lint` |
| `make vulncheck` | Scan dependencies for vulnerabilities with `govulncheck` |
| `make build` | Build all packages |
| `make run` | Run the server locally (`GOOGLE_SHEET_ID="$SHEET_ID" make run`) |
| `make clean` | Remove local build and coverage artifacts |

Or run directly with Go:

```bash
go test -v -race ./...
go vet ./...
GOOGLE_SHEET_ID="$SHEET_ID" go run ./cmd/shortener
```

---

## Custom Domain (Optional)

To serve short links from your own domain (such as `go.example.com`) instead of `*.a.run.app`, attach a custom domain via [Cloud Run Domain Mappings](https://cloud.google.com/run/docs/mapping-custom-domains) or place a [Global External Application Load Balancer](https://cloud.google.com/run/docs/integrate/lb-custom-domains) in front of the service.

When fronting Cloud Run with a Load Balancer and Cloud Armor, set the ingress annotation `run.googleapis.com/ingress: internal-and-cloud-load-balancing` on the Cloud Run service so clients cannot bypass the load balancer by calling the `*.a.run.app` URL directly.

---

## Security

- **Sheet editor trust boundary**: Anyone with edit access to the Google Sheet controls all redirect destinations. Restrict Sheet edit access to trusted maintainers, enable version history review as needed, and grant the Cloud Run runtime service account **Viewer** (read-only) access only.
- **Target validation & forwarding**: Only absolute `http://` and `https://` URLs with a non-empty hostname are accepted. Incoming subpaths and query parameters are appended to the matched target URL.
- **Defensive headers & log privacy**: Responses include `X-Content-Type-Options: nosniff`, `Referrer-Policy: strict-origin-when-cross-origin`, and `X-Frame-Options: DENY`, plus `Cache-Control: no-store` on `302` redirects and `Content-Security-Policy: default-src 'none'` on the HTML 404 page. Query parameters are stripped/redacted from redirect info logs so sensitive tokens or PII are not written to Cloud Logging.
- **Public exposure & rate limiting**: Granting `allUsers` invoker access exposes the service to public internet traffic. Cap `maxScale` to bound backend Sheet calls and consider fronting with a Load Balancer + Cloud Armor (with `run.googleapis.com/ingress: internal-and-cloud-load-balancing`) if you require rate limiting or WAF rules.

---

## Troubleshooting

<details>
<summary><strong>403 PERMISSION_DENIED when querying Google Sheets</strong></summary>

- Confirm the Google Sheets API (`sheets.googleapis.com`) is enabled in your GCP project.
- Verify the Google Sheet is shared as **Viewer** with the exact Cloud Run runtime service account email (`<SERVICE_ACCOUNT>@<PROJECT_ID>.iam.gserviceaccount.com`), or with your user account when running locally via ADC.
- When running locally with user ADC, ensure a quota project is set (`gcloud auth application-default set-quota-project "$PROJECT_ID"`).
- Double-check that `GOOGLE_SHEET_ID` contains only the ID between `/d/` and `/edit`, with no extra slashes or query parameters.

</details>

<details>
<summary><strong>HTTP 500 on cold start</strong></summary>

If the very first Google Sheets API fetch fails before the in-memory cache has been populated, there are no stale entries to fall back to and the server returns HTTP `500` until a fetch succeeds. Check Cloud Logging for the underlying Sheets API error (such as permissions, invalid `GOOGLE_SHEET_ID`, or wrong `SHEET_NAME`).

</details>

<details>
<summary><strong>allUsers IAM policy rejected by Organization Policy</strong></summary>

If `add-iam-policy-binding`, `set-iam-policy`, or `--allow-unauthenticated` fails due to `constraints/iam.allowedPolicyMemberDomains`, your GCP organization restricts public access. Follow Google Cloud's guide on [allowing public access on Cloud Run](https://cloud.google.com/run/docs/authenticating/public) or front the service with an authorized load balancer/proxy.

</details>

<details>
<summary><strong>Edits in the Google Sheet are not appearing immediately</strong></summary>

Wait up to `CACHE_TTL` (default `5s`, or `30s` in `service.example.yaml`) for the in-memory cache to expire on active Cloud Run instances. If the Sheets API returned a transient error, the server intentionally serves stale cached data and retries with exponential backoff capped at `max(CACHE_TTL, 5m)`.

</details>

<details>
<summary><strong>A shortcut row is missing or not redirecting</strong></summary>

Blank, short, or non-string rows are skipped silently. For other issues, check Cloud Logging for `WARNING` entries:
- `skipping invalid shortcut URL` — Column B must be an absolute `http://` or `https://` URL with a non-empty hostname.
- `duplicate shortcut, overwriting previous value` — Another row lower in the Sheet uses the same shortcut key.
- If your links live on a tab other than the first tab, make sure `SHEET_NAME` is set to match the tab name exactly.

</details>

---

## Contributing

Contributions are welcome! See [CONTRIBUTING.md](CONTRIBUTING.md) for prerequisites, TDD workflow, local checks, and PR guidelines.

---

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
