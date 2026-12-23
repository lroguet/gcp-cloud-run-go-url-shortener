FROM golang:1.27-alpine AS builder
WORKDIR /app

# Cache module downloads across builds
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-w -s" -o shortener ./cmd/shortener

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /app/shortener /shortener
ENTRYPOINT ["/shortener"]
