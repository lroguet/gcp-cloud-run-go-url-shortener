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
- [Troubleshooting](#troubleshooting)
- [License](#license)

---

## Features

- **Zero-database operations** — Add, edit, or remove shortcuts directly in a Google Sheet with no redeploy.
- **Smart prefix routing** — Case-insensitive matching, longest-prefix multi-segment shortcuts, subpath forwarding, and query parameter preservation.
- **Resilient caching** — In-memory TTL cache with stale-while-revalidate fallback so temporary Google Sheets API errors do not break redirects.
- **Instant link updates** — Uses `302 Found` redirects so browsers do not permanently cache old destinations when you edit the Sheet.
- **Minimal & secure** — Runs as a static Go binary in a `distroless/static-debian12:nonroot` container, validates `http://` / `https://` targets, and requires **zero GCP IAM roles** on its runtime service account.
- **Cloud-native observability** — Emits structured JSON logs formatted for Cloud Logging (`severity` field) and shuts down gracefully on `SIGTERM`.

---

## How It Works

```mermaid
flowchart LR
    U["User / Browser"] -->|"GET /docs/net/http?q=1"| CR["Cloud Run (Go Shortener)"]
    CR -->|"Cache hit (within CACHE_TTL)"| R["302 Found Redirect"]
    CR -->|"Cache miss / refresh"| GS["Google Sheets API (Read-Only)"]
    GS -->|"Columns A:B (or stale cache on error)"| CR
```

---

## Google Sheet Format

Store your shortcut mappings in columns `A` and `B` of a Google Sheet:

| Column A (Shortcut) | Column B (Destination URL) |
| --- | --- |
| `Shortcut` | `Destination URL` *(header row is ignored automatically)* |
| `gh` | `https://github.com/lroguet/gcp-cloud-run-go-url-shortener` |
| `docs` | `https://pkg.go.dev` |
| `docs/go` | `https://go.dev/doc` |

### Parsing Rules

- **Case-insensitive & trimmed**: Leading/trailing whitespace and `/` characters are stripped from shortcuts (e.g., ` /Docs/ ` matches `/docs`).
- **Validated targets**: Only absolute `http://` and `https://` URLs with a non-empty host are loaded. Header rows, blank rows, and invalid URLs are skipped (with a warning logged).
- **Duplicate shortcuts**: If the same shortcut appears multiple times, the last row wins (with a warning logged).

### Redirect Behavior Examples

| Incoming Request | Result | Reason |
| --- | --- | --- |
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

1. Create an Artifact Registry Docker repository (first time only):
   ```bash
   gcloud artifacts repositories create "$AR_REPO" \
     --repository-format=docker \
     --location="$REGION" \
     --project="$PROJECT_ID"
   ```
2. Build and push the container image:
   ```bash
   gcloud builds submit \
     --tag "${REGION}-docker.pkg.dev/${PROJECT_ID}/${AR_REPO}/shortener" \
     --project "$PROJECT_ID"
   ```
3. Copy `service.example.yaml` to `service.yaml` (git-ignored so real IDs are never committed) and replace the placeholder values:
   ```bash
   cp service.example.yaml service.yaml
   ```
4. Deploy the service and apply the public invoker policy:
   ```bash
   gcloud run services replace service.yaml \
     --region "$REGION" \
     --project "$PROJECT_ID"

   gcloud run services set-iam-policy url-shortener policy.yaml \
     --region "$REGION" \
     --project "$PROJECT_ID"
   ```

> [!WARNING]
> Both `--allow-unauthenticated` and `policy.yaml` grant `roles/run.invoker` to `allUsers`, making the URL shortener publicly accessible without authentication. In corporate GCP organizations with the **Domain Restricted Sharing** policy enabled, this step may be blocked unless an exception is configured.

### 5. Verify Deployment

Fetch your service URL and test a shortcut from your Sheet:

```bash
SERVICE_URL=$(gcloud run services describe url-shortener \
  --region "$REGION" \
  --project "$PROJECT_ID" \
  --format 'value(status.url)')

curl -I "${SERVICE_URL}/gh"
```

You should see an `HTTP/2 302` response with a `location:` header pointing to your destination URL.

---

## Configuration

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `GOOGLE_SHEET_ID` | Yes | — | ID of the Google Sheet containing the URL mappings. |
| `SHEET_NAME` | No | *(first tab)* | Optional tab name within the spreadsheet. |
| `HOME_REDIRECT` | No | — | Destination URL for `/`. When unset, returns HTTP `404` HTML. |
| `404_REDIRECT` | No | — | Destination URL for unmatched shortcuts. When unset, returns HTTP `404` plain text (`service.example.yaml` pre-populates the GitHub repository URL). |
| `CACHE_TTL` | No | `5s` | Duration to cache Sheet mappings (positive Go duration, e.g., `5s`, `1m`). |
| `PORT` | No | `8080` | Port to listen on. |
| `LISTEN_ADDR` | No | *(all interfaces)* | Optional host/IP address to bind to (combined with `PORT`, e.g., `127.0.0.1`). |

> [!TIP]
> **Tuning `CACHE_TTL`**: The `5s` default makes Sheet edits visible almost immediately. Under higher traffic or multiple Cloud Run instances, increasing `CACHE_TTL` (e.g., `1m`–`5m`) reduces Sheets API calls and helps stay well within Google Sheets API per-minute read quotas.

---

## Local Development & Testing

To run the server locally against a real Google Sheet, authenticate Application Default Credentials with the Sheets read-only scope (using an account that has Viewer access to your Sheet):

```bash
gcloud auth application-default login \
  --scopes=https://www.googleapis.com/auth/spreadsheets.readonly,https://www.googleapis.com/auth/cloud-platform
```

Run tests, static analysis, or start the server using `make` or standard `go` commands:

```bash
# With Make
make test
make coverage
make vet
make build
GOOGLE_SHEET_ID="$SHEET_ID" make run

# Or directly with Go
go test -v -race ./...
go vet ./...
GOOGLE_SHEET_ID="$SHEET_ID" go run ./cmd/shortener
```

---

## Custom Domain (Optional)

To serve short links from your own domain (such as `go.example.com`) instead of `*.a.run.app`, attach a custom domain via [Cloud Run Domain Mappings](https://cloud.google.com/run/docs/mapping-custom-domains) or place a [Global External Application Load Balancer](https://cloud.google.com/run/docs/integrate/lb-custom-domains) in front of the service.

---

## Troubleshooting

<details>
<summary><strong>403 PERMISSION_DENIED when querying Google Sheets</strong></summary>

- Confirm the Google Sheets API (`sheets.googleapis.com`) is enabled in your GCP project.
- Verify the Google Sheet is shared as **Viewer** with the exact Cloud Run runtime service account email (`<SERVICE_ACCOUNT>@<PROJECT_ID>.iam.gserviceaccount.com`), or with your user account when running locally via ADC.
- Double-check that `GOOGLE_SHEET_ID` contains only the ID between `/d/` and `/edit`, with no extra slashes or query parameters.

</details>

<details>
<summary><strong>allUsers IAM policy rejected by Organization Policy</strong></summary>

If `gcloud run services set-iam-policy` or `--allow-unauthenticated` fails due to `constraints/iam.allowedPolicyMemberDomains`, your GCP organization restricts public access. Follow Google Cloud's guide on [allowing public access on Cloud Run](https://cloud.google.com/run/docs/authenticating/public) or front the service with an authorized load balancer/proxy.

</details>

<details>
<summary><strong>Edits in the Google Sheet are not appearing immediately</strong></summary>

Wait up to `CACHE_TTL` (default `5s`) for the in-memory cache to expire on active Cloud Run instances. If the Sheets API returned a transient error, the server intentionally serves stale cached data until the next retry window (`CACHE_TTL`) passes.

</details>

<details>
<summary><strong>A shortcut row is missing or not redirecting</strong></summary>

Check Cloud Run logs in Cloud Logging for `WARNING` entries:
- `skipping invalid shortcut URL` — Column B must be an absolute `http://` or `https://` URL with a host.
- `duplicate shortcut, overwriting previous value` — Another row lower in the Sheet uses the same shortcut key.
- If your links live on a tab other than the first tab, make sure `SHEET_NAME` is set to match the tab name exactly.

</details>

---

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
