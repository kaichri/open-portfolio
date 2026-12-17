# OpenPortfolio

**Lightweight, self-hosted portfolio tracker with portfolio analytics and securities-backed lending.**

OpenPortfolio is a single-user, self-hosted web application for tracking a securities portfolio. It combines an
immutable transaction ledger, exact decimal money arithmetic, EUR valuation and performance analytics, dividend and
cash reporting, credit-line and collateral modelling with read-only stress simulation, and a two-phase import
pipeline for broker documents and CSV exports.

The application ships as **one hardened Docker container**: a Go monolith with an embedded SQLite database and an
embedded React/TypeScript progressive web app. There is no separate database container, no Node.js runtime in
production and no external service dependency.

> **Project status: v0.1.0, early but usable.** The application is implemented end to end and has been qualified with
> automated tests, benchmarks and independent reviews (see [Documentation](#documentation)). It has been operated
> with an empty ledger on a Synology NAS. Real broker documents, live Coinbase access and a real Parqet export have
> **not** been validated yet — see [Current limitations](#current-limitations). Interfaces marked *planned* below do
> not exist yet.

---

## Contents

- [Features](#features)
- [Architecture](#architecture)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Persistent data](#persistent-data)
- [Backup and restore](#backup-and-restore)
- [Security model](#security-model)
- [Supported imports and data sources](#supported-imports-and-data-sources)
- [Production deployment](#production-deployment)
- [Current limitations](#current-limitations)
- [Roadmap](#roadmap)
- [Development](#development)
- [Documentation](#documentation)
- [License](#license)

---

## Features

### Implemented and tested

| Area | What exists |
| --- | --- |
| Portfolio management | Multiple accounts (Flatex securities/cash, Coinbase crypto/cash), portfolios as account selections, saved views, consolidated and per-account scopes |
| Ledger | Append-only multi-leg ledger (`BUY`, `SELL`, `DIVIDEND`, `DEPOSIT`, `WITHDRAWAL`, `TRANSFER_IN/OUT`, `FEE`, `TAX`, `INTEREST`, `CREDIT_DRAW/REPAY`, `REVERSAL`), reversal-and-replace corrections, deterministic FIFO rebuild inside the same transaction |
| Money arithmetic | Exact decimal arithmetic (`cockroachdb/apd/v3`, precision 34) with per-operation scale and rounding; amounts are stored as canonical decimal strings in `STRICT` SQLite tables — no binary floating point and no SQLite `REAL`/`SUM()` on money |
| Valuation & performance | Historical EUR valuation with explicit `CURRENT`/`STALE`/`MISSING` data states, TWR, XIRR (IZF), drawdown, allocation, dividends and income, cost overview; venue priority XETRA → Stuttgart → other EUR venues → foreign currency + ECB FX; `COINBASE_SPOT` for crypto |
| Positions | Open and closed positions, per-position detail with price history, activity list and pagination (`total`/`hasMore`) |
| Cash | Cash accounts per currency, balances reconciled against ledger movements |
| Credit & collateral | Contractual credit line vs. collateral-bound limit, versioned lending factors per ISIN and venue, collateral value, headroom, critical price decline, interest and fee projection, explicit `CONFIRMED` / `USER_CONFIGURED` / `UNCONFIRMED` rule provenance, strict exclusion of crypto from securities collateral (domain service **and** SQLite `CHECK` constraints plus triggers) |
| Risk & simulation | Read-only stress simulation (global, per asset class and per instrument price shocks, lending haircuts, credit draw/repay, interest changes), trade simulation (buy/sell with fees and funding source), saved scenarios, scenario comparison, historical credit chart — guaranteed side-effect free |
| Imports | Two-phase import (preview without ledger writes → atomic commit with `Idempotency-Key`), optimistic locking version, three-stage duplicate/conflict detection, partial unique index on active external references, stored import batches and original receipts addressed by SHA-256 |
| Coinbase | Read-only adapter with CSV fallback, purchases/savings plans/sells/swaps (`CRYPTO_SWAP`), staking rewards, fees, internal transfers (neutral for TWR), idempotent sync with watermark protection, per-asset balance reconciliation |
| Authentication | Single `owner` account, Argon2id password hashing, server-side sessions (`owner_sessions`), `__Host-` cookie (`HttpOnly`, `Secure`, `SameSite=Strict`), CSRF token for unsafe methods, session rotation on login, logout, login rate limiting, proxy-trust boundaries; production start is fail-closed without a valid owner hash |
| Backup & restore | Atomic `VACUUM INTO` bundle with `PRAGMA integrity_check`, `PRAGMA foreign_key_check`, SHA-256 sums, manifest, original receipts and configuration; `verify-backup`, dry-run restore plan with digest, offline restore with crash-safe recovery journal, exclusive installation lock, startup recovery guard |
| PWA | Installable app shell, static-asset-only service worker (`runtimeCaching: []`, deny list for `/api/`, `/healthz`, `/mcp`, `/assets/`), responsive layouts at 390/768/1440 px, light and dark theme, `prefers-reduced-motion` support |
| Accessibility | Keyboard-operable UI, semantic table alternatives for charts, `axe-core` checks (0 critical/serious) in the browser test suite |
| Deployment | Reproducible three-stage Docker build, non-root `10001:10001`, read-only root filesystem, `cap_drop: ALL`, `no-new-privileges`, tmpfs `/tmp`, memory limit, health check, log rotation, OCI labels with version and revision |

### Tested evidence

- Go: full unit and integration suite (ledger, imports, valuation, credit, backup/restore, API, auth), `go vet`,
  `go test -race` on Linux for the concurrency-sensitive packages.
- Frontend: TypeScript type checking, unit tests, Playwright end-to-end suite covering the critical UI paths,
  authentication flows, CSP/PWA cache boundaries and accessibility checks.
- Performance: a 20 000-transaction / 10-year benchmark on Linux with p95 budgets for the standard API queries.
- Container: hardened production profile verified locally (hardening flags, fail-closed start, cookie flags, CSRF,
  session rotation, backup token scope, offline restore drill, RAM/CPU measurements).
- Independent reviews of the financial core, the backup/restore recovery design and the authentication layer are
  archived under [`docs/reviews/`](docs/reviews/) together with the remediation reports.

### Planned, not implemented

- **MCP endpoint (`/mcp`, Streamable HTTP) and the optional CK-MCP adapter** — currently *planned* for the next
  milestone. OpenPortfolio does **not** expose a native MCP interface today; the REST contracts are already
  documented in [`docs/contracts/m4-credit-and-stress-contracts.md`](docs/contracts/m4-credit-and-stress-contracts.md).
- Benchmark comparison, calendar and TER estimation.
- Full Parqet data migration **and** parallel operation — the Parqet export format is unverified; only a synthetic
  example adapter exists for mechanics testing.
- Live Coinbase API access — the read-only adapter is implemented, but live mode is locked until the private
  integration proof is completed; the CSV fallback is available.
- Multi-user accounts, roles or sharing.
- Automatic backup retention rotation and automatic encrypted off-site replication.

OpenPortfolio performs **all** financial calculations deterministically without any LLM. It is fully functional
without any AI service.

---

## Architecture

```text
one container (Alpine, uid/gid 10001, read-only rootfs)
├── /app/openportfolio          Go monolith (serve | backup | verify-backup | restore | recover-restore | hash-password)
│   ├── internal/ledger          append-only multi-leg ledger, corrections
│   ├── internal/costbasis       FIFO cost basis
│   ├── internal/valuation       EUR valuation, TWR/XIRR/drawdown, snapshots
│   ├── internal/credit          credit line, collateral, stress and trade simulation
│   ├── internal/imports         PDF/CSV adapters, two-phase import, receipts
│   ├── internal/coinbase        read-only adapter, CSV fallback, reconciliation
│   ├── internal/backup          atomic bundles, verify, offline restore, recovery
│   ├── internal/auth            owner password, sessions, CSRF, rate limit
│   └── internal/api             REST under /api/v1, embedded SPA
├── /app  + embedded web/dist   React/TypeScript PWA served via go:embed
├── /data                       SQLite database, receipts, configuration (volume)
└── /backups                    verification bundles (separate volume)
```

- **Backend:** Go, `modernc.org/sqlite` (pure Go, no CGO), WAL journal mode, `STRICT` tables, versioned SQL
  migrations with checksum control, `BEGIN IMMEDIATE` write transactions, controlled WAL checkpoints.
- **Frontend:** React 19, TypeScript, Vite, Tailwind CSS, Radix-based UI primitives, Motion, Apache ECharts,
  TanStack Table/Query/Router, Lucide icons, self-hosted fonts (Instrument Sans, JetBrains Mono).
- **PDF extraction:** on demand via `pdftotext -layout` (poppler-utils), with timeout and size limits. No PDF daemon,
  no background worker.
- **Design decisions:** [`docs/adr/`](docs/adr/) (ADR-0001 … ADR-0006), domain model in
  [`docs/architecture/domain-model.md`](docs/architecture/domain-model.md), REST contracts in
  [`docs/architecture/api-requirements.md`](docs/architecture/api-requirements.md).

### Measured resource usage (reference, local Docker on a development host)

| Metric | Value |
| --- | --- |
| Container image | ~70 MB (Alpine + poppler-utils + Go binary + PWA) |
| Idle RAM | ~6–21 MiB, 0.00 % CPU |
| Start until `/healthz` responds | < 1 s |
| API p95 (`/api/v1/summary`), 20 000 transactions / 10 years | < 11 ms warm; 10-year performance query ~300 ms cold |
| Peak RAM under repeated local logins | ~141 MiB (Argon2id 64 MiB per verification), budget < 200 MiB |

These numbers are development-host measurements, not a portable benchmark; the benchmark test and the container
verification scripts reproduce them.

---

## Quick start

### Prerequisites

- Go **1.25+** and Node.js **22+** for local development and builds.
- `pdftotext` (poppler-utils) only when you want to import PDF documents locally.
- Docker with Compose for the container workflow.

### Local development (synthetic data only)

```sh
# 1. Frontend: install, type-check, test, build into web/dist (embedded via go:embed)
cd frontend
npm ci --no-audit --no-fund
npm run typecheck
npm test
npm run build
cd ..

# 2. Backend: build, vet, test
go build -o ./openportfolio-dev ./cmd/openportfolio
go vet ./...
go test ./...

# 3. Run locally with the deterministic synthetic portfolio
OPENPORTFOLIO_ENV=development \
OPENPORTFOLIO_SEED_SYNTHETIC=true \
OPENPORTFOLIO_DATA_DIR=./data ./openportfolio-dev serve
```

Open <http://127.0.0.1:8080>. In `development` mode without an owner hash the API is unauthenticated — this is
deliberately impossible in production. Set `OPENPORTFOLIO_OWNER_PASSWORD_HASH` (see below) to exercise the real
login flow locally.

The synthetic seed is restricted to `OPENPORTFOLIO_ENV=development` **and** `OPENPORTFOLIO_SEED_SYNTHETIC=true`.
It contains canonical EUR amounts, synthetic instruments and one intentionally missing price.

### Docker

```sh
# Local development image: .env sets OPENPORTFOLIO_ENV=development (no auth, synthetic seed optional)
cp .env.example .env
docker compose -f docker-compose.yml up -d --build

# Hardened production profile: requires the private env/secret files, see Production deployment
docker compose --env-file <PRIVATE-COMPOSE-ENV-FILE> -f docker-compose.prod.yml config --quiet
docker compose --env-file <PRIVATE-COMPOSE-ENV-FILE> -f docker-compose.prod.yml up -d --build
```

`docker-compose.yml` is the local profile. `docker-compose.prod.yml` is the reference production profile:
non-root, read-only root filesystem, dropped capabilities, `no-new-privileges`, tmpfs `/tmp`, memory limit,
loopback-only port binding, file-backed owner-hash secret, health check and log rotation.

### Image metadata

```sh
docker build \
  --build-arg OPENPORTFOLIO_VERSION=v0.1.0 \
  --build-arg OPENPORTFOLIO_REVISION="$(git rev-parse HEAD)" \
  -t openportfolio:v0.1.0 .
```

---

## Configuration

All configuration is provided through environment variables. There is no configuration file in the image.

| Variable | Default | Meaning |
| --- | --- | --- |
| `OPENPORTFOLIO_ENV` | `production` | `production` or `development`. Production is fail-closed. |
| `OPENPORTFOLIO_LISTEN_ADDR` | `:8080` | HTTP listen address inside the container. |
| `OPENPORTFOLIO_DATA_DIR` | `./data` | Base directory for the database, receipts and configuration. |
| `OPENPORTFOLIO_DB_PATH` | `<data>/openportfolio.sqlite` | SQLite database path. Must be on a local filesystem. |
| `OPENPORTFOLIO_RECEIPTS_DIR` | `<data>/receipts` | Original import documents. |
| `OPENPORTFOLIO_CONFIG_DIR` | `<db-dir>/config` | Backed-up configuration files. |
| `OPENPORTFOLIO_BACKUP_DIR` | `<data>/backups` | Backup bundle target. Use a separate volume in production. |
| `OPENPORTFOLIO_TIMEZONE` | `Europe/Vienna` | Time zone for the valuation date and month boundaries. |
| `OPENPORTFOLIO_OWNER_PASSWORD_HASH` / `..._FILE` | – | Argon2id PHC string (or a file containing it). Mandatory in production. |
| `OPENPORTFOLIO_AUTH_TOKEN` / `..._FILE` | – | Technical bearer token, ≥ 32 characters. In production it is accepted **only** for `/api/v1/admin/backups` and `/api/v1/admin/backups/verify`. |
| `OPENPORTFOLIO_SESSION_TTL` | `12h` | Absolute session lifetime (maximum `720h`). |
| `OPENPORTFOLIO_COOKIE_SECURE` | `true` | `false` is only allowed in development. |
| `OPENPORTFOLIO_TRUSTED_PROXIES` | *(empty)* | Trusted reverse-proxy IPs/CIDRs. Empty means all forwarded headers are ignored. |
| `OPENPORTFOLIO_SEED_SYNTHETIC` | `false` | Synthetic seed; rejected in production. |
| `OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS` | `false` | Fail closed when an import document has no stored original receipt. |
| `OPENPORTFOLIO_VERIFY_SCRATCH_DIR` | – | Scratch directory for backup verification outside a read-only data tree. |

### Create an owner password hash

```sh
printf '%s' 'your-long-owner-passphrase' | docker run --rm -i --network none openportfolio:v0.1.0 hash-password
# or, with a local build:
printf '%s' 'your-long-owner-passphrase' | ./openportfolio-dev hash-password
```

The command reads the password **only from stdin**, prints exactly one Argon2id PHC string to stdout and never logs
or stores plaintext. Minimum length is 12 characters. Keep the hash in a file outside the repository (mode `0600`,
readable by UID 10001 in the container) and reference it with `OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE`.

Templates: [`.env.example`](.env.example) for local development,
[`deploy/nas/openportfolio.env.example`](deploy/nas/openportfolio.env.example) for a private production env file.

---

## Persistent data

| Path | Content |
| --- | --- |
| `/data/openportfolio.sqlite` (+ `-wal`, `-shm`) | Ledger, market data, valuation snapshots, imports, sessions |
| `/data/receipts/by-hash/...` | Original import documents, content addressed |
| `/data/config/` | Backed-up configuration files |
| `/backups/<bundle-id>/` | Verified backup bundles (separate volume) |

Operate the database **only on a local filesystem** (ext4, Btrfs, XFS, APFS, NTFS). Do not place it on SMB/NFS —
SQLite locking and `fsync` semantics are not reliable there. The container itself runs with a read-only root
filesystem, so all mutable state must live in the volumes above.

---

## Backup and restore

Backups are self-contained directories:

1. `VACUUM INTO` a temporary file,
2. `PRAGMA integrity_check` and `PRAGMA foreign_key_check`,
3. SHA-256 for every file, a manifest, original receipts and configured configuration files,
4. atomic publication via `os.Rename` (a previous valid bundle is never destroyed by a failed run).

```sh
# Create a bundle (CLI)
./openportfolio backup
# or over HTTP with the technical token (used by scheduled backups)
curl -fsS -X POST -H "Authorization: Bearer $OPENPORTFOLIO_AUTH_TOKEN" \
  --data '{}' http://127.0.0.1:8080/api/v1/admin/backups

# Verify a bundle without touching the live data
./openportfolio verify-backup --scratch-dir /tmp /backups/<bundle-id>

# Dry-run an offline restore and inspect the plan digest
./openportfolio restore --dry-run --scratch-dir /tmp /backups/<bundle-id> \
  /data/openportfolio.sqlite /data/receipts /data/config

# Restore offline (service stopped; the installation lock rejects a live target)
./openportfolio restore --scratch-dir /tmp /backups/<bundle-id> \
  /data/openportfolio.sqlite /data/receipts /data/config
```

Restores are crash safe: a recovery journal plus a startup guard roll an interrupted restore forward or back, and
every server start invalidates browser sessions (so a restored database can never resurrect an old session cookie).
Keep at least one verified copy **outside** the host, encrypted, and test a restore from it before importing real
financial data.

The complete operational runbook, including the Synology Reverse Proxy setup, scheduled backups and update/rollback
procedures, is [`docs/operations/nas-deployment.md`](docs/operations/nas-deployment.md).

---

## Security model

- **Single owner.** One account (`owner`), no registration, no roles. The owner password is stored as an Argon2id
  PHC string (`m=65536,t=3,p=2`, 16-byte salt, 32-byte key) with strict parsing bounds.
- **Server-side sessions.** Only the SHA-256 hash of the session token is stored. The cookie is `__Host-`,
  `HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/`, with an absolute TTL. Every login rotates the session; logout
  revokes it; a password change invalidates all sessions through a credential fingerprint.
- **CSRF protection.** All unsafe methods with a cookie session require `X-CSRF-Token` (constant-time comparison).
- **Rate limiting and generic errors.** Login attempts are limited per client and globally; wrong user and wrong
  password return the same `401 INVALID_CREDENTIALS`.
- **Fail-closed production start.** Missing/invalid owner hash, `SEED_SYNTHETIC=true`, insecure cookie mode or a
  too-short technical token abort the start.
- **Technical token scope.** The bearer token is limited to the backup endpoints in production and cannot read
  financial APIs.
- **Proxy trust boundaries.** Forwarded headers are ignored unless the direct peer is listed in
  `OPENPORTFOLIO_TRUSTED_PROXIES`; `X-Real-IP` is ignored; HSTS is only sent when HTTPS is positively detected.
- **Browser hardening.** Strict CSP without `unsafe-eval`, `Permissions-Policy`, `X-Content-Type-Options`,
  `X-Frame-Options: DENY`, `Referrer-Policy`, `Cache-Control: no-store` on `/api/*`, no CORS headers, correct `405`
  with `Allow`, and `404` for missing static assets.
- **No private data in the PWA cache.** The service worker precaches static assets only; API responses are never
  cached.
- **Container hardening.** Non-root, read-only root filesystem, `cap_drop: ALL`, `no-new-privileges`, tmpfs `/tmp`,
  memory limit, no Docker socket, no host mounts beyond the data and backup volumes and the read-only secret.
- **Data model.** All repository content and every test is synthetic. Real receipts, exports, balances and secrets
  belong outside the repository and outside the container image.

Please report vulnerabilities as described in [`SECURITY.md`](SECURITY.md).

---

## Supported imports and data sources

| Source | Status |
| --- | --- |
| Flatex AT PDF documents (buy, sell, dividend, savings plan, …) | Synthetic adapter (`flatex-at-synthetic-v1`) with `pdftotext -layout`. **Not yet validated against real broker documents**; unknown layouts are rejected deterministically as `UNSUPPORTED_FORMAT`. |
| Coinbase API | Read-only adapter implemented. Live mode is **locked** until the private integration proof is completed; the status endpoint reports the reason. |
| Coinbase CSV export | CSV fallback, including crypto purchases, savings plans, sells, swaps, staking rewards, fees and internal transfers. |
| Parqet historical export | **Unverified.** Only the synthetic example format `parqet-synthetic-example-v0` exists for mechanics tests. Do not expect a working Parqet migration yet. |
| Market prices and FX rates | Stored locally with source, timestamp and revision (`POST /api/v1/market-data/prices`, `POST /api/v1/market-data/fx`). No external market-data provider is bundled. |
| Manual bookings | Accounts, instruments, portfolios, activities, transfers, credit facilities and settings via the UI or REST. |

All amounts, instruments and fixtures in this repository are synthetic.

---

## Production deployment

1. Build the image with a unique tag plus `OPENPORTFOLIO_VERSION` and `OPENPORTFOLIO_REVISION`; never use `latest`.
2. Create a private directory outside the repository (`0700`) for the owner-hash file and the runtime env file.
3. Generate the owner hash (stdin only, `umask 077`), store it with mode `0600`, owner `10001:10001` and verify that
   UID 10001 can read it inside the container.
4. Create the private Compose env file with absolute paths, loopback port and image tag, and always pass it with
   `docker compose --env-file ...`.
5. Start with an empty data volume, then check `/healthz`, the hardening flags, the cookie flags and the
   unauthenticated `401` response.
6. Put a TLS-terminating reverse proxy in front of the loopback port. Keep `OPENPORTFOLIO_TRUSTED_PROXIES` empty
   until you have measured the actual proxy source address; then set exactly that address.
7. Schedule a daily backup through the technical token, verify the first bundle, and store at least one encrypted
   copy off the host.
8. Only then decide about importing real financial data — after a restore from the encrypted off-site copy into a
   separate instance has actually been performed.

Synology DSM is a tested deployment environment: the reference production profile is compatible with DSM 7
Container Manager and a DSM reverse proxy (TLS terminates at the proxy, the container port is bound to loopback
only). The concrete steps, including the caveats for hosts without CFS bandwidth or a PID controller, are in
[`docs/operations/nas-deployment.md`](docs/operations/nas-deployment.md).

---

## Current limitations

- **Real data is not yet validated.** Real Flatex PDF layouts, a real Parqet export and the live Coinbase API are
  open integration proofs (`IN-01`, `IN-02`, `IN-05` in
  [`docs/contracts/m0-open-integration-proofs.md`](docs/contracts/m0-open-integration-proofs.md)).
- **Credit contract rules are configurable, not authoritative.** Unconfirmed rules are reported as
  `UNCONFIRMED_MODEL`; nothing is silently assumed (no default lending factor).
- **XIRR has a deliberate numerical limit.** For payment streams with more than eight sign changes, or beyond the
  controlled computation budget, OpenPortfolio returns an explicit status (`AMBIGUOUS_ROOT`, `NUMERICAL_LIMIT`,
  `UNAVAILABLE`) instead of a wrong return. TWR remains the primary metric.
- **No native MCP interface yet.** The `/mcp` endpoint and the CK-MCP adapter are planned, not implemented.
- **No automated off-site backup replication and no retention rotation.** Both are deliberate MVP decisions.
- **Single user only.** No multi-user, roles or sharing.
- **Base images are not pinned by digest.** Pin digests if you need bit-reproducible builds.
- **Login rate limiting is in memory**, so the counters reset when the container restarts.
- **Windows-specific backup edge cases:** no user-space directory `fsync`; mapped-drive aliases (`SUBST`) are not
  detected. Linux/Docker is the intended production environment.

The full, prioritised list is maintained in [`docs/release-backlog.md`](docs/release-backlog.md).

---

## Roadmap

| Milestone | State |
| --- | --- |
| M0 – Documents and contracts | Done (ADRs, import/ledger contracts, 10 synthetic golden cases) |
| M1 – Ledger, imports, backup, hardened container | Done |
| M2 – Premium PWA, EUR valuation, performance engine | Done |
| M3 – Coinbase (read-only + CSV), consolidation, saved views | Done |
| M4 – Credit, collateral, risk centre, read-only simulation | Done |
| M5 – Owner authentication and secure NAS deployment | Done (empty-ledger operation accepted) |
| M6 – Comparison, calendar and MCP endpoint (`/mcp`) | Planned |

Details: [`docs/roadmap.md`](docs/roadmap.md) and the prioritised feature matrix in
[`docs/analysis/feature-inventory.md`](docs/analysis/feature-inventory.md).

---

## Development

```sh
# Go
go vet ./...
go test ./...
go test -race ./internal/valuation ./internal/credit ./internal/auth   # Linux + CGO

# Frontend
cd frontend
npm run typecheck
npm test
npx playwright test --workers=2 --retries=0   # requires a built binary via OP_BINARY_PATH
```

Verification scripts (PowerShell, isolated Docker environments, synthetic data only):

| Script | Purpose |
| --- | --- |
| [`scripts/verify-docker-m1.ps1`](scripts/verify-docker-m1.ps1) | M1 container, ledger and backup smoke test |
| [`scripts/verify-docker-m2.ps1`](scripts/verify-docker-m2.ps1) | Valuation and performance verification |
| [`scripts/verify-docker-m3.ps1`](scripts/verify-docker-m3.ps1) | Coinbase CSV/sync and views |
| [`scripts/verify-docker-m4.ps1`](scripts/verify-docker-m4.ps1) | Credit, stress and trade simulation |
| [`scripts/verify-docker-m5.ps1`](scripts/verify-docker-m5.ps1) | Hardened production profile, auth, CSRF, backup token scope, offline restore drill |
| [`scripts/verify-docker-backup-restore-m41e.ps1`](scripts/verify-docker-backup-restore-m41e.ps1) | Crash-recovery and offline restore drill |
| [`scripts/verify-fresh-checkout-m41f.ps1`](scripts/verify-fresh-checkout-m41f.ps1) | Reproducible build from a clean checkout (two copies, no local artifacts) |

Conventions for contributors: [`AGENTS.md`](AGENTS.md) (project rules), architecture decisions in
[`docs/adr/`](docs/adr/), UI acceptance in [`docs/testing/ui-acceptance.md`](docs/testing/ui-acceptance.md).
Never add real financial data, receipts or credentials to the repository or to test fixtures.

---

## Documentation

| Document | Content |
| --- | --- |
| [`docs/roadmap.md`](docs/roadmap.md) | Milestones, acceptance criteria, release blockers |
| [`docs/release-backlog.md`](docs/release-backlog.md) | Known non-blocking topics for v0.2.0+ |
| [`docs/architecture/domain-model.md`](docs/architecture/domain-model.md) | Domain model and invariants |
| [`docs/architecture/api-requirements.md`](docs/architecture/api-requirements.md) | REST contracts, error semantics, MCP target picture |
| [`docs/adr/`](docs/adr/) | Architecture decision records 0001–0006 |
| [`docs/contracts/`](docs/contracts/) | Import/ledger contracts, golden cases, open integration proofs |
| [`docs/operations/nas-deployment.md`](docs/operations/nas-deployment.md) | Deployment, reverse proxy, backup, restore, update, rollback |
| [`docs/testing/ui-acceptance.md`](docs/testing/ui-acceptance.md) | UI acceptance paths |
| [`docs/reviews/`](docs/reviews/) | Independent review and qualification reports |
| [`docs/reviews/m5-public-release-readiness.md`](docs/reviews/m5-public-release-readiness.md) | Public-release readiness: Git/privacy/secret/license audit, history cleanup plan and recommendation |
| [`docs/analysis/`](docs/analysis/) | Feature inventory, navigation map, UI analysis |
| [`docs/design/`](docs/design/) | Design system, tokens, responsive layout, interaction spec |

Most technical documents are written in German; the code, API contracts, commit history and this README use English
or language-neutral notation.

---

## License

OpenPortfolio is released under the MIT License — see [`LICENSE`](LICENSE). Third-party components and their
licenses are listed in [`THIRD-PARTY-NOTICES.md`](THIRD-PARTY-NOTICES.md).

The MIT license of this repository applies to the source code in this repository. It does not replace the license
terms of bundled third-party components (for example the Alpine base image, poppler-utils, Go modules, npm packages
and fonts), which keep their own licenses.

---

## Disclaimer

OpenPortfolio is a personal bookkeeping and analysis tool, not an investment, tax or legal advisory service. The
credit and stress models are simulations based on configured rules and can deviate from a broker's actual margin
calculation. Always reconcile against your broker's statements.
