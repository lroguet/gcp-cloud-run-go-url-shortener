![Codecov](https://img.shields.io/codecov/c/github/lroguet/gcp-cloud-run-go-url-shortener)

# Cloud Run Go URL Shortener
A lightweight, serverless URL shortener and dynamic redirector service written in Go and deployed on **Google Cloud Run**, using a **Google Sheet** as its backend database.

## Google Sheet Format
The Google Sheet stores shortcut mappings across two columns (`A:B`):

- **Column A (Shortcut)**: Case-insensitive shortcut key. Leading/trailing whitespace and `/` characters are trimmed.
- **Column B (Destination URL)**: Target URL using `http://` or `https://`. Header rows, blank rows, and rows with invalid URLs are ignored.

Subpaths appended to a shortcut (e.g., `/<shortcut>/extra/path`) are forwarded onto the destination URL, and original query parameters are preserved.

## Google Sheet Setup

### Finding the Sheet ID
Open your Google Sheet in a browser and look at the URL in the address bar:

```text
https://docs.google.com/spreadsheets/d/<SHEET_ID>/edit#gid=0
```

The **Sheet ID** is the value between `/d/` and `/edit`. Use this value for the `GOOGLE_SHEET_ID` environment variable (and replace `YOUR_GOOGLE_SHEET_ID` in `service.yaml`).

> **Note:** By default, the service reads from the first tab of the spreadsheet. To use a specific tab instead, set `SHEET_NAME` to the tab name shown at the bottom of the sheet.

### Creating a Least-Privilege GCP Service Account
Create a dedicated service account for the Cloud Run service rather than reusing the default Compute Engine service account:

```bash
gcloud iam service-accounts create YOUR_SERVICE_ACCOUNT \
  --display-name="Cloud Run URL Shortener" \
  --project YOUR_PROJECT_ID
```

This creates `YOUR_SERVICE_ACCOUNT@YOUR_PROJECT_ID.iam.gserviceaccount.com`, which matches `serviceAccountName` in `service.yaml`.

- **No GCP IAM roles required:** Do not grant any project-level IAM roles to this service account. Google Sheets access is governed exclusively by the Sheet's sharing settings, Cloud Run forwards `stdout` logs to Cloud Logging automatically, and container images are pulled by the Cloud Run Service Agent.
- **Deployer permission:** The user or CI/CD identity running `gcloud run services replace` only needs `iam.serviceAccounts.actAs` (included in `roles/iam.serviceAccountUser`, as well as project Owner/Editor roles) on this service account.

### Sharing the Sheet with the GCP Service Account
The Cloud Run service authenticates to the Google Sheets API using its configured GCP service account and only requires **read-only** access:

1. Ensure the **Google Sheets API** is enabled in your GCP project:
   ```bash
   gcloud services enable sheets.googleapis.com --project YOUR_PROJECT_ID
   ```
2. Copy the service account email address (`YOUR_SERVICE_ACCOUNT@YOUR_PROJECT_ID.iam.gserviceaccount.com`). If you are reusing an existing service account, you can find it in the Google Cloud Console under **IAM & Admin → Service Accounts** or list service accounts via CLI:
   ```bash
   gcloud iam service-accounts list --project YOUR_PROJECT_ID
   ```
3. Open your Google Sheet and click **Share** in the top-right corner.
4. Paste the full service account email address into the **Add people, groups, and calendar events** input.
5. Set its role to **Viewer** (read-only access is sufficient).
6. Uncheck **Notify people** (service accounts cannot receive email) and click **Share**.

## Configuration (Environment Variables)

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `GOOGLE_SHEET_ID` | Yes | — | ID of the Google Sheet containing the URL mappings. |
| `SHEET_NAME` | No | *(first sheet)* | Optional sheet/tab name within the spreadsheet. |
| `HOME_REDIRECT` | No | — | Destination URL to redirect requests to `/`. |
| `404_REDIRECT` | No | — | Destination URL to redirect unmatched shortcuts. |
| `CACHE_TTL` | No | `5s` | Duration to cache sheet mappings (must be a positive Go duration, e.g., `5s`, `1m`). |
| `PORT` | No | `8080` | Port to listen on. |
| `LISTEN_ADDR` | No | *(all interfaces)* | Optional host/IP address to bind to (combined with `PORT`, e.g., `127.0.0.1`). |

## Local Development & Testing
Run tests, static analysis, or start the server locally from the repository root:

```bash
go test -v -race ./...
go vet ./...
go run ./cmd/shortener
```

## Build
Replace `YOUR_PROJECT_ID`, `YOUR_REGION` (e.g., `europe-west1` or `us-central1`), and `YOUR_AR_REPO` (your Artifact Registry repository name) with your own values:

```bash
gcloud builds submit \
  --tag YOUR_REGION-docker.pkg.dev/YOUR_PROJECT_ID/YOUR_AR_REPO/shortener \
  --project YOUR_PROJECT_ID
```

## Deploy
Update the placeholder values (`YOUR_PROJECT_ID`, `YOUR_REGION`, `YOUR_AR_REPO`, `YOUR_SERVICE_ACCOUNT`, `YOUR_GOOGLE_SHEET_ID`, and redirect URLs) in `service.yaml` (see [Google Sheet Setup](#google-sheet-setup) for finding your Sheet ID and sharing the Sheet with the service account), then run:

```bash
gcloud run services replace service.yaml \
  --region YOUR_REGION \
  --project YOUR_PROJECT_ID

gcloud run services set-iam-policy url-shortener policy.yaml \
  --region YOUR_REGION \
  --project YOUR_PROJECT_ID
```
