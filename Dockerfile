# Stage 1: Build Premium React/TypeScript/Vite PWA into web/dist (no Node runtime in production!)
FROM node:22-alpine AS frontend-build
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY frontend ./
RUN npm run build

# Stage 2: Static Go build embedding web/dist via go:embed (pure Go + modernc.org/sqlite, CGO_ENABLED=0)
FROM golang:1.25-alpine AS go-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/embed.go
COPY --from=frontend-build /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/openportfolio ./cmd/openportfolio

# Stage 3: Minimal hardened non-root runtime with on-demand poppler-utils (pdftotext)
FROM alpine:3.21 AS runtime
ARG OPENPORTFOLIO_VERSION=v0.1.0
ARG OPENPORTFOLIO_REVISION=unknown
LABEL org.opencontainers.image.title="OpenPortfolio" \
      org.opencontainers.image.version="${OPENPORTFOLIO_VERSION}" \
      org.opencontainers.image.revision="${OPENPORTFOLIO_REVISION}"
RUN apk add --no-cache poppler-utils tzdata ca-certificates \
    && addgroup -g 10001 -S openportfolio \
    && adduser -u 10001 -S openportfolio -G openportfolio \
    && mkdir -p /data/backups /data/receipts /data/config /backups \
    && chown -R 10001:10001 /data /backups

COPY --from=go-build /out/openportfolio /app/openportfolio

USER 10001:10001
WORKDIR /app
EXPOSE 8080

ENV OPENPORTFOLIO_ENV=production \
    OPENPORTFOLIO_LISTEN_ADDR=:8080 \
    OPENPORTFOLIO_DATA_DIR=/data \
    OPENPORTFOLIO_TIMEZONE=Europe/Vienna

HEALTHCHECK --interval=60s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/openportfolio"]
CMD ["serve"]
