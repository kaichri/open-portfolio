# Übergabe · OpenPortfolio

Stand: 2026-12-11

## Arbeitsstand

- **Phase 1 & 1.5:** Abgeschlossen und als lokaler Git-Checkpoint mit Tag `phase-1.5-complete` (`923dd2f`) gesichert.
- **M0 · Belege und Verträge:** Abgeschlossen (`efd7032`) und nach Architekturreview konsistent auf **Go + SQLite** aktualisiert. Vorhanden sind `ADR-0001`–`ADR-0006`, Import-/Buchungsverträge ([m0-import-and-ledger-contracts.md](docs/contracts/m0-import-and-ledger-contracts.md)), 10 maschinenlesbare synthetische Golden Cases ([m0-golden-cases.json](docs/contracts/m0-golden-cases.json)) und offene Integrationsnachweise ([m0-open-integration-proofs.md](docs/contracts/m0-open-integration-proofs.md)).
- **M1 · Ledger und Flatex (Go + SQLite Single-Container):** Abgenommen und mit Tag `m1-complete` (`281e01f`) gesichert. Vorbereitende Härtung umgesetzt: `go.mod` auf `go 1.25.0` vereinheitlicht (passend zu `golang:1.25-alpine`), Fail-Closed-Auth-Guard für Produktionsbetrieb (`OPENPORTFOLIO_ENV=production` ohne `OPENPORTFOLIO_AUTH_TOKEN` verweigert Start, per Test verifiziert).
- **M2a · Premium UI Foundation (freigegeben, Tag `m2a-complete` `4f0b0d1`):** Visuell abgenommen (11/11 Playwright-Tests, `axe-core` sauber, Live-Browser-QA-Feinschliff abgeschlossen).
- **M2b · Bewertungs- und Marktdaten-Engine (2026-12-11, abgeschlossen, `a9450f4`):**
  - Versionierte SQLite-Migration [0002_market_data_and_valuation.sql](internal/db/migrations/0002_market_data_and_valuation.sql) (`instrument_listings`, `price_quotes`, `fx_quotes`, `valuation_snapshots`, alle `STRICT` mit kanonischen Dezimalstrings).
  - Marktdaten-Service ([internal/marketdata/service.go](internal/marketdata/service.go)) mit EUR-Handelsplatz-Priorisierung (`XETRA` > Börse Stuttgart `XSTU` > sonstige EUR-Plätze > Fremdwährung + `ECB_FX`; `COINBASE_SPOT` 24/7), expliziter `CURRENT`/`STALE`/`MISSING`-Klassifikation (niemals stille Nullsetzung) und Snapshot-Invalidierung.
  - Bewertungs- & Performance-Engine ([internal/valuation/engine.go](internal/valuation/engine.go), [performance.go](internal/valuation/performance.go)): exakte EUR-Bewertung, TWR, IZF/XIRR, Drawdown, Dividendenmatrix, Kreditstatus (strikt Flatex-Sicherheiten ohne Coinbase) und atomare Snapshot-Invalidierung bei historischen Korrekturen (`ReverseAndReplace`).
  - WAL-Checkpoint-I/O optimiert ([internal/db/sqlite.go](internal/db/sqlite.go)): `CheckpointIfWALExceeds` (4 MiB Schwelle) vermeidet unnötige `TRUNCATE`-fsync-Last bei kleinen Schreibvorgängen.
  - Lesende Prüfung OpenClaw Market Monitor dokumentiert in [docs/contracts/m2b-market-monitor-evaluation.md](docs/contracts/m2b-market-monitor-evaluation.md) (kein lokaler Endpunkt/Code auf Dev-Host; NAS/OpenClaw unverändert; OpenPortfolio bleibt 100 % eigenständig).
  - Alle unabhängig berechneten Referenzfälle (`TestIndependentTWRDrawdownAndXIRRGoldenCases`, `TestVenuePriorityStaleMissingQuotesAndSnapshotInvalidation`) und M1-Regressionstests bestanden.
- **M2c · Backend-Frontend-Integration (2026-12-11, abgeschlossen, `1897820`):**
  - Statische Frontend-Beispieldatei (`syntheticPortfolio.ts`) vollständig entfernt; sämtliche 8 Ansichten (`Overview`, `Positions`, `PositionDetail`, `Allocation`, `Activities`, `Income`, `Imports`, `Financing`) sowie `AppShell` konsumieren die echten deterministischen Go-REST-Endpunkte (`/api/v1/{summary,positions,positions/{id},performance,allocation,income,credit,activities,imports/*}`) via TanStack Query ([frontend/src/lib/api.ts](frontend/src/lib/api.ts)).
  - Opt-in deterministischer synthetischer Testbestand ([internal/seed/synthetic.go](internal/seed/synthetic.go), ausschließlich bei `OPENPORTFOLIO_ENV=development` + `OPENPORTFOLIO_SEED_SYNTHETIC=true`) mit kanonischen EUR-Werten, 8-stelligen BTC-Stückzahlen, `XETRA` & Börse Stuttgart (`XSTU`), 1 fehlendem Kurs (ETC), 1 geschlossener Position, Storno+Ersatz-Revision, internem Transfer sowie 2 echten offenen Importbatches.
  - Vollständiger Go-API-Integrationstest ([internal/api/m2c_api_test.go](internal/api/m2c_api_test.go)) und alle **13/13 Playwright-Abnahmetests (`UI01`–`UI13`)** inkl. simulierter `503`-Retry-Wiederherstellung, realem SQLite-Parqet-Konflikt-Commit (`Idempotency-Key`), Spaltenpersistenz und `axe-core` (0 Critical/Serious) gegen das laufende Go-Binary bestanden.
- **M2d · Qualität, 20k/10y-Benchmark, WAL-I/O & Voll-Docker-Abnahme (2026-12-11, abgeschlossen):**
  - **20.000-Buchungen / 10-Jahres-Benchmark** ([internal/valuation/benchmark_20k_test.go](internal/valuation/benchmark_20k_test.go)): Deckte zwei echte Skalierungs-Hotspots auf (`EvaluatePositions` las noch keinen Snapshot-Cache; `GetPerformance` scannte 120× das komplette Ledger). Nach Optimierung auf **Snapshot-Cache-Read + Single-Pass-Chronologie-Sweep (O(N), 0 DB-Writes)** sinkt die gesamte Benchmark-Laufzeit von >120 s (Timeout) auf **9,82 s (Linux)** bei `0,11 ms` p95 (`EvaluatePositions`/`Summary`), `0,18 ms` p95 (`Allocation`), `0,42 ms` p95 (`Credit`), `35,0 ms` p95 (`Income`) und `350,2 ms` p95 (`10Y-Performance` inkl. TWR/IZF/Drawdown).
  - **WAL-Checkpoint-I/O verifiziert:** Bulk-Import (`42.789 KiB` WAL) löst `CheckpointIfWALExceeds(4 MiB)` zuverlässig aus (`→ 0 KiB`); kleine Schreibvorgänge (`48 KiB` WAL) lösen **keinen** unnötigen `TRUNCATE`-fsync aus.
  - **Live-Browser-QA** über alle 8 integrierten Routen (Dark & Light Mode): `0` Konsolenfehler, `0` fehlgeschlagene API-Aufrufe; 3 visuelle/UX-Feinschliffe umgesetzt (`skipWaiting`/`clientsClaim` im PWA-Service-Worker, Treemap-Root-Header ausgeblendet, `<select>`-Zentrierung in `/imports`).
  - **Vollständige 3-Stage-Docker-Verifikation** ([scripts/verify-docker-m2.ps1](scripts/verify-docker-m2.ps1)): Linux `CGO_ENABLED=1 go test -race -short` + `pdftotext 25.12.0` + 20k/10y-Linux-Benchmark + Fail-Closed-Production-Check (`EXIT=1` ohne Auth-Token) + Non-Root-Container (`openportfolio:local-m2`, `67,3 MB`, `18,34 MiB` Idle-RAM, `28,68 MiB` Post-Load-RAM, `0,00 %` CPU, `1,39 ms` Summary-p95) + atomares Backup & CLI `verify-backup` bestanden.
  - Go-Backend (`cmd/openportfolio`, `internal/{money,domain,db,account,costbasis,ledger,imports,backup,api}`) mit `modernc.org/sqlite` (WAL, `STRICT`, verbindungsbezogene PRAGMAs, `BEGIN IMMEDIATE`, kontrolliertes `WAL`-Checkpointing, versionierte eingebettete SQL-Migrationen mit Prüfsummenkontrolle).
  - Exakte Dezimalarithmetik via `cockroachdb/apd/v3` (`Precision=34`, `RoundHalfUp`), kanonische Dezimal-`TEXT`-Speicherung ohne Floating-Point- oder SQLite-`SUM()`-Konvertierung, keine lexikografische Sortierung numerischer Werte.
  - Konten, Portfolios, deduplizierte Ansichten, Instrumente und Flatex-Kreditfazilitäten mit doppelter Sicherheiten-Isolation (**Domain-Service + SQLite `CHECK`-Constraints + `BEFORE INSERT/UPDATE`-Trigger** schließen Coinbase-Bestände und Coinbase-Cash zwingend aus Flatex-Sicherheiten aus).
  - Unveränderliches Append-only Multi-Leg-Ledger (`BUY`, `SELL`, `DIVIDEND`, `DEPOSIT`, `WITHDRAWAL`, `TRANSFER_IN/OUT`, `FEE`, `TAX`, `INTEREST`, `CREDIT_DRAW/REPAY`, `REVERSAL`), Storno+Ersatz-Korrekturen mit deterministischem FIFO-Wiederaufbau in derselben Transaktion.
  - Zweistufige lokale Import-Pipeline (Preview ohne Ledger-Änderung → atomarer Commit mit `Idempotency-Key`, Optimistic-Locking-Version, 3-stufiger Dubletten-/Konfliktprüfung, partiellem Unique-Index für aktive externe Referenzen). Synthetischer Flatex-AT-PDF-Adapter (`flatex-at-synthetic-v1`, On-Demand `pdftotext -layout` mit Timeout & Größenlimit) sowie ausdrücklich als unverifiziert markierter historischer Beispieladapter (`parqet-synthetic-example-v0` mit Cutover- und Überlappungsprüfung).
  - Atomare Backup-/Restore-Engine (`VACUUM INTO` in temporäre Datei → `PRAGMA integrity_check` + `PRAGMA foreign_key_check` + SHA-256 + optionale Belege/Konfiguration → atomares `os.Rename`; verifiziertes Restore).
  - Gehärteter Non-Root-Docker-Container (`uid/gid 10001`, `read_only: true`, `cap_drop: [ALL]`, `no-new-privileges`, `tmpfs` `/tmp`, `go:embed`-UI-Hülle, `Cache-Control: no-store` auf `/api/*`, `application/problem+json`).

## Dateien und Einstieg

| Zweck | Pfade |
| --- | --- |
| Arbeitsregeln und Einstieg | [AGENTS.md](AGENTS.md), [GEMINI.md](GEMINI.md), diese Übergabe |
| Architekturentscheidungen | [ADR-0001](docs/adr/ADR-0001-backend-stack-and-modular-monolith.md) bis [ADR-0006](docs/adr/ADR-0006-sqlite-financial-integrity-wal-and-atomic-backup.md) |
| Fachlicher Umfang & M0-Verträge | [Parqet-Analyse](docs/analysis/parqet-ui-analysis.md), [Feature-Matrix](docs/analysis/feature-inventory.md), [Routen](docs/analysis/navigation-map.md), [Roadmap](docs/roadmap.md), [M0-Verträge](docs/contracts/m0-import-and-ledger-contracts.md), [Golden Cases](docs/contracts/m0-golden-cases.json), [Offene Nachweise](docs/contracts/m0-open-integration-proofs.md) |
| Facharchitektur | [Domänenmodell](docs/architecture/domain-model.md), [API-Verträge](docs/architecture/api-requirements.md) |
| Beobachtete UI und Entwurf | [Referenzen R01–R10](docs/references/parqet/README.md), [Designsystem](docs/design/design-system.md), [Design-Tokens](docs/design/design-tokens.json), [Layout](docs/design/responsive-layout.md), [Interaktionen](docs/design/interaction-spec.md), [Komponentenkatalog](docs/design/component-catalog.md) |
| Implementierung M1 & Prüfung | [go.mod](go.mod), [cmd/openportfolio](cmd/openportfolio/main.go), [internal/db](internal/db/sqlite.go), [internal/ledger](internal/ledger/service.go), [internal/imports](internal/imports/service.go), [internal/backup](internal/backup/service.go), [Dockerfile](Dockerfile), [docker-compose.yml](docker-compose.yml), [scripts/verify-docker-m1.ps1](scripts/verify-docker-m1.ps1), [UI-Abnahme](docs/testing/ui-acceptance.md) |

## Bestätigte Architektur

- **Backend & Datenbank:** Modularer **Go**-Monolith + eingebettetes **SQLite** (`modernc.org/sqlite`, WAL, `STRICT`, `cockroachdb/apd/v3`), versionierte SQL-Migrationen, atomare `VACUUM INTO`-Backups, On-Demand-`pdftotext`, `go:embed` für statische Frontend-Assets. Ein einziger gehärteter Non-Root-Docker-Container (`read_only: true`) für lokale Entwicklung und die gemeinsam genutzte Synology DS423+ (neben weiteren selbst gehosteten Diensten).
- **Premium-Frontend (ab M2):** React, TypeScript, Vite, Tailwind CSS, shadcn/ui, Motion, Apache ECharts, TanStack Table/Query/Router, Lucide Icons, PWA und Playwright.
- **Unabhängigkeit von KI-Workern & M6-MCP-Zielbild:** OpenPortfolio rechnet zu 100 % deterministisch ohne LLM und funktioniert jederzeit vollständig ohne externe KI-Dienste. In M6 stellt dasselbe Go-Binary/Single-Container unter `/mcp` (Streamable HTTP) getrennt autorisierte lesende und schreibende Portfolio-Tools (inkl. optionalem CK-MCP-Adapter für ChatGPT/Gemini/OpenClaw, Bestätigungs-Gate für manuelle KI-Schreibaktionen, Idempotenz, Dublettenerkennung, Audit-Log, kontrollierte Sync-Jobs; kein direkter DB-Zugriff, keine Originalbelege/Secrets) auf denselben Domain-Services wie UI und REST bereit.

## Gemessene Ressourcen- und Benchmark-Werte (M2 abgeschlossen, 2026-12-11)

### 1. Vollständiger 3-Stage-Docker-Container (`openportfolio:local-m2`, Linux Alpine 3.21 + Go 1.25 + React/ECharts/Motion PWA + `poppler-utils`)

| Metrik | Zielbudget (DS423+) | M1 (Shell) | **M2 (Voll-PWA + Bewertungs-Engine)** |
| --- | --- | --- | --- |
| Container-Image-Größe | schlank (1 Container) | 64,4 MB | **67,3 MB** (inkl. eingebetteter PWA + Fonts + `pdftotext 25.12.0`) |
| Frontend-Bundle (JS + CSS gzipped) | optimiert, Tree-Shaking | — | **404,32 kB gzip** (`echarts` 181,58 kB, `index` 112,65 kB, `tanstack` 56,88 kB, `motion` 32,02 kB, `css` 21,19 kB; PWA-Precache 26 Einträge / 1.400 KiB) |
| Idle-RAM (`docker stats`) | **< 100 MB** | 7,25 MiB | **18,34 MiB** (5,5× unter Budget) |
| Post-Load-RAM (150 API-Calls + `VACUUM INTO` Backup + Verify) | **< 200 MB** | 10,22 MiB | **28,68 MiB** (7× unter Budget) |
| Idle- & Post-Load-CPU / Prozesse | **nahe 0 % / 1 Prozess** | 0,00 % | **0,00 %** (`PIDs = 8`, 1 Go-Binary, 0 Node-Prozesse) |
| Container Disk-I/O (Idle → Post-Load + Backup) | minimal | — | `13,7 MB` Read / `2,34 MB → 3,13 MB` Write |
| Kaltstart bis `/healthz` ok | schnell (< 1 s App) | 1,07 s | **862,2 ms** (inkl. `docker compose up -d` + Migration + Seed) |
| Container API p50 / p95 (`/summary`) | **p95 < 100 ms** | 0,86 / 0,99 ms | **1,17 ms / 1,39 ms** |
| Container API p50 / p95 (`/positions`) | **p95 < 100 ms** | — | **1,53 ms / 1,78 ms** |
| Container API p50 / p95 (`/performance`) | **< 1 s** | — | **5,64 ms / 11,26 ms** |
| Fail-Closed Production Check (ohne Auth-Token) | zwingend | — | **Bestanden (`EXIT=1`)** |

### 2. 20.000-Buchungen / 10-Jahres-Historien-Benchmark (Linux Container, `TestBenchmark20kBookings10Years`)

- **Datensatz:** `20.000 ledger_events`, `59.995 ledger_legs`, `36.530 price_quotes` (10 Jahre täglich × 10 Instrumente), `3.653 fx_quotes` → SQLite-Dateigröße **`48,12 MiB`**.
- **Ingest & FIFO:** Bulk-Ingest **`2,474 s`**, kompletter 10-Instrumente-FIFO-Rebuild **`519 ms`**.
- **WAL-I/O-Strategie:** Nach 20k-Bulk-Write (`42.789 KiB` WAL) löst `CheckpointIfWALExceeds(4 MiB)` aus und kürzt WAL auf **`0 KiB`**. Nach kleinem Einzel-Write (`48 KiB` WAL) wird **kein** `TRUNCATE`-Checkpoint ausgelöst (`triggered=false`, keine unnötige NAS-Disk-I/O).
- **Latenzen bei 20.000 Buchungen:**
  - `EvaluatePositions + Summary`: Kalt `313,7 ms` · **p50 `0,083 ms` · p95 `0,110 ms`** (Budget `< 100 ms`)
  - `GetAllocation`: **p50 `0,092 ms` · p95 `0,181 ms`** (Budget `< 100 ms`)
  - `GetCreditDetail`: Kalt `213,3 ms` · **p50 `0,146 ms` · p95 `0,419 ms`** (Budget `< 100 ms`)
  - `GetIncome`: Kalt `32,4 ms` · **p50 `31,4 ms` · p95 `35,0 ms`** (Budget `< 100 ms`)
  - `GetPerformance (1Y, 120 Punkte, TWR/IZF/Drawdown)`: **p50 `328,0 ms` · p95 `333,6 ms`**
  - `GetPerformance (10Y/MAX, 120 Punkte, TWR/IZF/Drawdown)`: **p50 `349,8 ms` · p95 `350,2 ms`** (Budget `< 1 s`)

*(Hinweis: Validierung direkt auf der produktiven Synology DS423+ folgt nach Freigabe in M5.)*

## Reproduktionsbefehle (M2 komplett)

```powershell
# 1. Frontend bauen (web/dist für go:embed)
Set-Location frontend; npm run build; Set-Location ..

# 2. Lokale Go-Prüfung (go vet + alle M0/M1/M2 Golden Cases + 20k/10y-Benchmark)
$env:Path = "$env:LOCALAPPDATA\Programs\Go\bin;" + $env:Path
go vet ./...
go test -v -count=1 ./...

# 3. Vollständige Linux-Docker-Prüfung (CGO_ENABLED=1 go test -race + echtes pdftotext + 20k-Benchmark + 3-Stage-Build + Fail-Closed-Check + docker stats + CLI verify-backup)
powershell -ExecutionPolicy Bypass -File scripts/verify-docker-m2.ps1

# 4. Playwright UI01-UI13 Abnahme gegen laufendes Go-Binary (http://127.0.0.1:8080)
Set-Location frontend; $env:OP_BASE_URL = "http://127.0.0.1:8080"; npx playwright test --reporter=list
```

## Offene Integrationsnachweise & technische Schulden

Vollständige Checkliste in [docs/contracts/m0-open-integration-proofs.md](docs/contracts/m0-open-integration-proofs.md):

| ID | Offener Punkt / technische Schuld | Status / Ziel |
| --- | --- | --- |
| IN-01 | Reale österreichische Flatex-PDF-Layouts (Kauf, Verkauf, Sparplan, Fondsausschüttung mit Agio/KESt/Quellensteuer, Storno, Zins-/Kreditbeleg) | Noch nicht mit privaten Belegen abgeglichen; unbekannte PDFs werden deterministisch als `UNSUPPORTED_FORMAT` abgewiesen |
| IN-02 | Reales historisches Parqet-Exportformat | **Unverifiziert** (im Basistarif gesperrt). Nur synthetisches Beispielformat `parqet-synthetic-example-v0` für Mechanik-Tests aktiv |
| IN-03 | Produktentscheidung Kostenbasis: `FIFO_V1` vs. optionales gleitendes Durchschnittskostenverfahren | `FIFO_V1` aktiv; vor M2 bestätigen |
| IN-04 | Reale Flatex-Kreditvertragsregeln (Limit, Beleihungssätze, Kappungen, Zinsen, Schwellen) | DB-Isolation aktiv; Vertragsregeln folgen in M4 |
| IN-05 | Coinbase API-Leseabdeckung (App Track vs. Advanced Trade Fills, Rewards, Transfers, CSV-Fallback) | M3 |
| IN-06 | Market Monitor & historische EUR-Kurs-/FX-Quellen (Abdeckung, Zeitstempel, Corporate Actions, Lizenz) | Lesende Vorprüfung dokumentiert ([m2b-market-monitor-evaluation.md](docs/contracts/m2b-market-monitor-evaluation.md)); konkreter Feed-Abgleich auf DS423+ noch offen |
| IN-07 | Synology DS423+ Hostprüfung (DSM, Container Manager, realer RAM, Tailscale Serve, verschlüsseltes Off-NAS-Backup) | M5 |
| IN-08 | OpenClaw / Worker-MCP Streamable-HTTP-Kompatibilität | M6 |
| TD-01 | Single-User-Authentifizierung aktuell als optionaler Bearer-Token-Guard (`OPENPORTFOLIO_AUTH_TOKEN`); vollständige Cookie-Session (`Secure`, `HttpOnly`, `SameSite=Strict`) + CSRF-Schutz folgt in M5 vor Tailnet-Betrieb | M5 |
| TD-02 | Windows-lokale `-race`-Ausführung erfordert `gcc`; Linux-`-race` läuft reproduzierbar per `scripts/verify-docker-m1.ps1` | Dokumentiert |

## Konkreter Plan für den nächsten Meilenstein (M3 · Coinbase und Konsolidierung)

1. **Coinbase Read-Only-Adapter (`internal/coinbase/`):**
   - Serverseitiger, rein lesender API-Client (CDP JWT / Read-Only-Scope, konfigurierbare Timeouts/Backoff, keine Geheimnisse in Logs oder Git) plus optionaler CSV-Fallback für historische App-Track-Lücken (`IN-05`).
   - Synchronisationsstatus (`sync_runs`, Abdeckungsgrenzen, idempotenter Backfill + inkrementeller Sync, 8-stellige Dezimalpräzision).
2. **Krypto-Vorgänge & Konsolidierung:**
   - Modellierung von `BUY`, `SELL`, `CRYPTO_SWAP`, Staking-/Reward-Erträgen, Netzwerkgebühren sowie internen EUR-/Krypto-Transfers (`transfer_group_id`) ohne künstliche Gesamtrendite (`TWR`-Invarianz).
   - Abstimmungsbericht (Ledger-Bestand vs. Coinbase-Account-Balance je Asset mit expliziter Differenzanzeige bei offenen Transfers/Verzögerungen).
3. **Depotansichten & gespeicherte Kontenauswahl:**
   - Benutzerdefinierte Portfolios/Views neben `Gesamt`, `Flatex AT` und `Coinbase` inkl. UI-Abnahme und Golden Cases.
