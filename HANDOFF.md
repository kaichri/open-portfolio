# Übergabe · OpenPortfolio

Stand: 2026-12-14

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
- **M2d · Qualität, 20k/10y-Benchmark, WAL-I/O & Voll-Docker-Abnahme (2026-12-11, abgeschlossen & freigegeben, Tag `m2-complete` `82cafa2`):**
  - 20.000-Buchungen-/10-Jahres-Benchmark mit Snapshot-Cache-Read + Single-Pass-Sweep, WAL-I/O-Prüfung, Playwright 13/13, Live-Browser-QA und 3-Stage-Docker-Verifikation bestanden und vom Betreiber freigegeben.
- **M3 · Coinbase und Konsolidierung (2026-12-14, abgeschlossen, Tag `m3-complete`):**
  - Versionierte SQLite-Migration [0003_coinbase_sync_and_migration.sql](internal/db/migrations/0003_coinbase_sync_and_migration.sql) (`sync_runs`, `pending_external_transfers`, `balance_reconciliation_snapshots`, `source_cutover_policies`, alle `STRICT`).
  - **Lesender Coinbase-Adapter & CSV-Fallback** ([internal/coinbase/](internal/coinbase/service.go)): Strikte Read-Only-Grenze (`ReadOnlyClient`, HTTP-`GET`-only, Fail-Closed ohne Credentials), synthetischer Fixture-Client für Tests/Demo, Coinbase-CSV-Fallback-Parser ([csv_parser.go](internal/coinbase/csv_parser.go)). Unterstützt Krypto-Käufe, Sparpläne (`RECURRING_BUY`), Verkäufe (FIFO), Swaps (`CRYPTO_SWAP`, atomarer FIFO-Abgang + neuer Lot-Zugang ohne externen Cashflow/TWR-Verzerrung), Staking-Rewards (`DIVIDEND` mit `POSITION`-Leg + Ertragszählung in `/api/v1/income`), Gebühren & interne Transfers (`TWR = 0,00 %`).
  - **Idempotenz, Cursor-Watermark & Bestandsabgleich pro Asset:** Quellenübergreifende Dublettenprüfung (`COINBASE_API ↔ COINBASE_CSV`), Watermark-Schutz für noch offene Transfers (rücken erst nach Finalisierung vor), deterministischer Bestandsabgleich (`MATCHED`, `PENDING_TRANSFER`, `DISCREPANCY`) in `apd/v3` bis 8 Nachkommastellen.
  - **Getrennte, konsolidierte & benutzerdefinierte Portfolioansichten:** Vollständiges CRUD (`/api/v1/views`), nahtlos als `scope=view:<id>` auf allen Bewertungs-, Performance-, Allokations-, Ertrags- und Aktivitätsendpunkten; strikte Flatex-Kreditsicherheiten-Isolation in sämtlichen Ansichten (Coinbase stets `0,00 €` Sicherheit).
  - **Historische Parqet-Migrationsvorbereitung:** Konfigurierbare Cutover-Policies (`PARQET_TO_FLATEX`, `PARQET_TO_COINBASE`), automatische Cutover-Durchsetzung in der Importvorschau, `GET /api/v1/imports/migration/plan` & `PUT /api/v1/imports/migration/policies`, explizite `IN-02`-Kennzeichnung (reales Parqet-Format bleibt unverifiziert).
  - **Premium M3 UI:** Neue Route `/integrations` ([IntegrationsPage.tsx](frontend/src/pages/IntegrationsPage.tsx)) für Coinbase-Sync, CSV-Fallback, Bestandsabgleich, Sync-Verlauf und Parqet-Cutover-Planer; „Eigene Ansichten“ inkl. Erstellen-/Löschen-Dialog direkt in [AppShell.tsx](frontend/src/components/layout/AppShell.tsx); `SWAP`- und `STAKING`-Badges in [ActivityPage.tsx](frontend/src/pages/ActivityPage.tsx).
  - **Verifikation:** Alle M0–M3 Go-Tests + Linux `CGO_ENABLED=1 go test -race -short` + 20k/10y-Benchmark + **15/15 Playwright-Tests** (`UI01`–`UI13` + M3 Views/Sync/Reconciliation/A11y) + Live-Browser-QA (0 Konsolenfehler) + 3-Stage-Docker-Verifikation ([scripts/verify-docker-m3.ps1](scripts/verify-docker-m3.ps1)) bestanden. Verträge in [docs/contracts/m3-coinbase-and-migration-contracts.md](docs/contracts/m3-coinbase-and-migration-contracts.md).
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

## Gemessene Ressourcen- und Benchmark-Werte (M3 abgeschlossen, 2026-12-14)

### 1. Vollständiger 3-Stage-Docker-Container (`openportfolio:local-m3`, Linux Alpine 3.21 + Go 1.25 + React/ECharts/Motion PWA + `poppler-utils`)

| Metrik | Zielbudget (DS423+) | M1 (Shell) | M2 (PWA + Engine) | **M3 (+ Coinbase, Views & Migration)** |
| --- | --- | --- | --- | --- |
| Container-Image-Größe | schlank (1 Container) | 64,4 MB | 67,3 MB | **68,4 MB** (inkl. PWA + Fonts + `pdftotext 25.12.0`) |
| Frontend-Bundle (JS + CSS gzipped) | optimiert, Tree-Shaking | — | 404,32 kB | **411,00 kB gzip** (`echarts` 181,58 kB, `index` 118,84 kB, `tanstack` 56,88 kB, `motion` 32,02 kB, `css` 21,68 kB; PWA-Precache 26 Einträge / 1.435 KiB) |
| Idle-RAM (`docker stats`) | **< 100 MB** | 7,25 MiB | 18,34 MiB | **18,47 MiB** (5,4× unter Budget) |
| Post-Load-RAM (200 API-Calls + 2 Coinbase-Syncs + `VACUUM INTO` Backup + Verify) | **< 200 MB** | 10,22 MiB | 28,68 MiB | **29,94 MiB** (6,7× unter Budget) |
| Idle- & Post-Load-CPU / Prozesse | **nahe 0 % / 1 Prozess** | 0,00 % | 0,00 % | **0,00 % / 0,02 %** (`PIDs = 8`, 1 Go-Binary, 0 Node-Prozesse) |
| Container Disk-I/O (Idle → Post-Load + Backup) | minimal | — | `13,7 / 3,13 MB` | `13,7 MB` Read / `2,51 MB → 3,93 MB` Write |
| Kaltstart bis `/healthz` ok (`milestone: M3`) | schnell (< 1 s App) | 1,07 s | 862,2 ms | **944,8 ms** (inkl. `docker compose up -d` + Migration + Seed) |
| Container API p50 / p95 (`/summary`) | **p95 < 100 ms** | 0,86 / 0,99 ms | 1,17 / 1,39 ms | **1,27 ms / 1,66 ms** |
| Container API p50 / p95 (`/positions`) | **p95 < 100 ms** | — | 1,53 / 1,78 ms | **1,63 ms / 2,35 ms** |
| Container API p50 / p95 (`/performance`) | **< 1 s** | — | 5,64 / 11,26 ms | **5,80 ms / 6,74 ms** |
| Container API p50 / p95 (`/integrations/coinbase`) | **p95 < 100 ms** | — | — | **1,12 ms / 1,22 ms** |
| Fail-Closed Production Check (ohne Auth-Token) | zwingend | — | Bestanden | **Bestanden (`EXIT=1`)** |

### 2. 20.000-Buchungen / 10-Jahres-Historien-Benchmark (Linux Container, M3-Stand)

- **Datensatz:** `20.000 ledger_events`, `59.995 ledger_legs`, `36.530 price_quotes`, `3.653 fx_quotes` → SQLite-Dateigröße **`48,28 MiB`**, Bulk-Ingest **`2,499 s`**, kompletter 10-Instrumente-FIFO-Rebuild **`546 ms`**.
- **WAL-I/O-Strategie:** Nach 20k-Bulk-Write (`42.986 KiB` WAL) löst `CheckpointIfWALExceeds(4 MiB)` aus (`→ 0 KiB`). Nach kleinem Einzel-Write (`48 KiB` WAL) wird **kein** `TRUNCATE`-Checkpoint ausgelöst (`triggered=false`).
- **Latenzen bei 20.000 Buchungen:** `EvaluatePositions + Summary` **p95 `0,131 ms`**, `GetAllocation` **p95 `0,163 ms`**, `GetCreditDetail` **p95 `0,617 ms`**, `GetIncome` **p95 `32,5 ms`**, `GetPerformance (1Y)` **p95 `335,6 ms`**, `GetPerformance (10Y)` **p95 `357,7 ms`** (Gesamtlauf `9,91 s`).

*(Hinweis: Validierung direkt auf der produktiven Synology DS423+ folgt nach Freigabe in M5.)*

## Reproduktionsbefehle (M3 komplett)

```powershell
# 1. Frontend bauen (web/dist für go:embed)
Set-Location frontend; npm run build; Set-Location ..

# 2. Lokale Go-Prüfung (go vet + alle M0/M1/M2/M3 Golden Cases + 20k/10y-Benchmark)
$env:Path = "$env:LOCALAPPDATA\Programs\Go\bin;" + $env:Path
go vet ./...
go test -v -count=1 ./...

# 3. Vollständige Linux-Docker-Prüfung (CGO_ENABLED=1 go test -race + echtes pdftotext + 20k-Benchmark + 3-Stage-Build + Fail-Closed-Check + M3 Sync/Views + docker stats + CLI verify-backup)
powershell -ExecutionPolicy Bypass -File scripts/verify-docker-m3.ps1

# 4. Playwright UI01-UI13 + M3 Abnahme (15 Tests) gegen laufendes Go-Binary
Set-Location frontend; $env:OP_BASE_URL = "http://127.0.0.1:18080"; npx playwright test --workers=1 --reporter=list
```

## Offene Integrationsnachweise & technische Schulden

Vollständige Checkliste in [docs/contracts/m0-open-integration-proofs.md](docs/contracts/m0-open-integration-proofs.md):

| ID | Offener Punkt / technische Schuld | Status / Ziel |
| --- | --- | --- |
| IN-01 | Reale österreichische Flatex-PDF-Layouts (Kauf, Verkauf, Sparplan, Fondsausschüttung mit Agio/KESt/Quellensteuer, Storno, Zins-/Kreditbeleg) | Noch nicht mit privaten Belegen abgeglichen; unbekannte PDFs werden deterministisch als `UNSUPPORTED_FORMAT` abgewiesen |
| IN-02 | Reales historisches Parqet-Exportformat | **Unverifiziert** (im Basistarif gesperrt). Nur synthetisches Beispielformat `parqet-synthetic-example-v0` für Mechanik-Tests aktiv |
| IN-03 | Produktentscheidung Kostenbasis: `FIFO_V1` vs. optionales gleitendes Durchschnittskostenverfahren | `FIFO_V1` aktiv; vor M2 bestätigen |
| IN-04 | Reale Flatex-Kreditvertragsregeln (Limit, Beleihungssätze, Kappungen, Zinsen, Schwellen) | DB-Isolation aktiv; Vertragsregeln folgen in M4 |
| IN-05 | Coinbase API-Leseabdeckung (App Track vs. Advanced Trade Fills, Rewards, Transfers, CSV-Fallback) | Read-Only-Adapter, CSV-Fallback, Sync & Abgleich auf synthetischen Fixtures in M3 umgesetzt ([m3-coinbase-and-migration-contracts.md](docs/contracts/m3-coinbase-and-migration-contracts.md)); realer Live-API-Scope-Abgleich mit privaten Read-Only-Credentials noch offen |
| IN-06 | Market Monitor & historische EUR-Kurs-/FX-Quellen (Abdeckung, Zeitstempel, Corporate Actions, Lizenz) | Lesende Vorprüfung dokumentiert ([m2b-market-monitor-evaluation.md](docs/contracts/m2b-market-monitor-evaluation.md)); konkreter Feed-Abgleich auf DS423+ noch offen |
| IN-07 | Synology DS423+ Hostprüfung (DSM, Container Manager, realer RAM, Tailscale Serve, verschlüsseltes Off-NAS-Backup) | M5 |
| IN-08 | OpenClaw / Worker-MCP Streamable-HTTP-Kompatibilität | M6 |
| TD-01 | Single-User-Authentifizierung aktuell als optionaler Bearer-Token-Guard (`OPENPORTFOLIO_AUTH_TOKEN`); vollständige Cookie-Session (`Secure`, `HttpOnly`, `SameSite=Strict`) + CSRF-Schutz folgt in M5 vor Tailnet-Betrieb | M5 |
| TD-02 | Windows-lokale `-race`-Ausführung erfordert `gcc`; Linux-`-race` läuft reproduzierbar per `scripts/verify-docker-m1.ps1` | Dokumentiert |

## Konkreter Plan für den nächsten Meilenstein (M4 · Kredit und Stress)

1. **Versionierte Kredit- und Beleihungsregeln (`0004_credit_rules_and_stress.sql`):**
   - Konfigurierbare Flatex-Kreditverträge (Limit, Beleihungssätze pro Anlageklasse/Instrument, Kappungen, Zinssätze, Warn-/Grenzwertschwellen, Regelversionen) bei unverändert strikter Coinbase-Isolation.
2. **Deterministische Stress-Engine (`internal/credit/`):**
   - Server-seitige Preis-, FX- und Beleihungsschocks (Basis- vs. Stresszustand, negative Deckung, veraltete/fehlende Kurse, Kappungen, Aufteilung und exakter Grenzwert `0,00 €`).
   - UI und API liefern beim Basisszenario und bei jedem Stresstest bit-identische Puffer- und Auslastungswerte.
3. **Finanzierungs-UI (Ablösung des Vorschau-Status in `/financing`):**
   - Anbindung aller Stress-Szenarien und Regelkonfigurationen an echte M4-REST-Endpunkte inkl. Golden Cases, Playwright-Tests und Live-Browser-QA.
