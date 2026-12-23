# Cloud Run Go URL Shortener
A lightweight, serverless URL shortener and dynamic redirector service written in Go and deployed on **Google Cloud Run**, using a **Google Sheet** as its backend database.

## Google Sheet Format
The Google Sheet stores shortcut mappings across two columns (`A:B`):

- **Column A (Shortcut)**: Case-insensitive shortcut key. Leading/trailing whitespace and `/` characters are trimmed.
- **Column B (Destination URL)**: Target URL using `http://` or `https://`. Header rows, blank rows, and rows with invalid URLs are ignored.

Subpaths appended to a shortcut (e.g., `/<shortcut>/extra/path`) are forwarded onto the destination URL, and original query parameters are preserved.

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
Update the placeholder values (`YOUR_PROJECT_ID`, `YOUR_REGION`, `YOUR_AR_REPO`, `YOUR_SERVICE_ACCOUNT`, `YOUR_GOOGLE_SHEET_ID`, and redirect URLs) in `service.yaml` and share your Google Sheet (read-only) with the configured service account, then run:

```bash
gcloud run services replace service.yaml \
  --region YOUR_REGION \
  --project YOUR_PROJECT_ID

gcloud run services set-iam-policy url-shortener policy.yaml \
  --region YOUR_REGION \
  --project YOUR_PROJECT_ID
```
