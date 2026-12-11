# Stage 1: Static Go build (pure Go + modernc.org/sqlite, CGO_ENABLED=0)
FROM golang:1.25-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY web ./web

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/openportfolio ./cmd/openportfolio

# Stage 2: Minimal hardened non-root runtime with on-demand poppler-utils (pdftotext)
FROM alpine:3.21
RUN apk add --no-cache poppler-utils tzdata ca-certificates \
    && addgroup -g 10001 -S openportfolio \
    && adduser -u 10001 -S openportfolio -G openportfolio \
    && mkdir -p /data/backups /data/receipts \
    && chown -R 10001:10001 /data

COPY --from=build /out/openportfolio /app/openportfolio

USER 10001:10001
WORKDIR /app
EXPOSE 8080

ENV OPENPORTFOLIO_LISTEN_ADDR=:8080 \
    OPENPORTFOLIO_DATA_DIR=/data \
    OPENPORTFOLIO_TIMEZONE=Europe/Vienna

HEALTHCHECK --interval=60s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/openportfolio"]
CMD ["serve"]
