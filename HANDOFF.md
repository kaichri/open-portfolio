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
- **M2c · Backend-Frontend-Integration (2026-12-11, abgeschlossen):**
  - Statische Frontend-Beispieldatei (`syntheticPortfolio.ts`) vollständig entfernt; sämtliche 8 Ansichten (`Overview`, `Positions`, `PositionDetail`, `Allocation`, `Activities`, `Income`, `Imports`, `Financing`) sowie `AppShell` konsumieren die echten deterministischen Go-REST-Endpunkte (`/api/v1/{summary,positions,positions/{id},performance,allocation,income,credit,activities,imports/*}`) via TanStack Query ([frontend/src/lib/api.ts](frontend/src/lib/api.ts)).
  - Opt-in deterministischer synthetischer Testbestand ([internal/seed/synthetic.go](internal/seed/synthetic.go), ausschließlich bei `OPENPORTFOLIO_ENV=development` + `OPENPORTFOLIO_SEED_SYNTHETIC=true`) mit kanonischen EUR-Werten, 8-stelligen BTC-Stückzahlen, `XETRA` & Börse Stuttgart (`XSTU`), 1 fehlendem Kurs (ETC), 1 geschlossener Position, Storno+Ersatz-Revision, internem Transfer sowie 2 echten offenen Importbatches.
  - Vollständiger Go-API-Integrationstest ([internal/api/m2c_api_test.go](internal/api/m2c_api_test.go)) und alle **13/13 Playwright-Abnahmetests (`UI01`–`UI13`)** inkl. simulierter `503`-Retry-Wiederherstellung, realem SQLite-Parqet-Konflikt-Commit (`Idempotency-Key`), Spaltenpersistenz und `axe-core` (0 Critical/Serious) gegen das laufende Go-Binary bestanden.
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

## Erste gemessene Ressourcenwerte (M1, 2026-12-11)

| Metrik | Zielbudget (DS423+) | Gemessen lokal (Docker Linux Container `openportfolio:local-m1`) | Gemessen nativ (Windows `openportfolio.exe`) |
| --- | --- | --- | --- |
| Container-Image-Größe | schlank (1 Container) | **64,4 MB** (Alpine + `poppler-utils` + Go-Binary + UI) | Binary: **11,21 MB** |
| Idle-RAM | **< 100 MB** | **7,25 MiB** (`docker stats`) | 48,34 MB Private / 52,41 MB WS |
| RAM nach Last (50 API-Calls + Write + `VACUUM INTO` Backup) | **< 200 MB** | **10,22 MiB** (`docker stats`) | 49,36 MB Private / 53,23 MB WS |
| Idle-CPU | **nahe 0 %** | **0,00 %** | 0,00 ms über 2 s |
| Lokale API-Latenz p50 / p95 | **p95 < 100 ms** | **0,86 ms / 0,99 ms** | 0,29 ms / 0,41 ms |
| Kaltstart bis `/healthz` ok | schnell (< 1 s App) | 1,07 s inkl. `docker compose up -d` | 1,19 s inkl. Prozessstart |
| PDF-Extraktor aktiv | On-Demand `pdftotext` | `poppler-pdftotext` (`25.12.0` / `24.02.0`) | `pure-go-pdf-stream` (Dev-Fallback) |

*(Hinweis: Validierung mit 20.000 Buchungen / 10 Jahren Tageshistorie sowie Messung direkt auf der DS423+ erfolgen in M2/M5.)*

## Reproduktionsbefehle (M1)

```powershell
# 1. Lokale Go-Prüfung (go vet + alle 10 Golden Cases, Parallelität, Backup/Restore)
$env:Path = "$env:LOCALAPPDATA\Programs\Go\bin;" + $env:Path
go vet ./...
go test -v -count=1 ./...

# 2. Vollständige Linux-Docker-Prüfung (CGO_ENABLED=1 go test -race + echtes pdftotext + Non-Root-Container + docker stats + CLI verify-backup)
powershell -ExecutionPolicy Bypass -File scripts/verify-docker-m1.ps1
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
| IN-06 | Market Monitor & historische EUR-Kurs-/FX-Quellen (Abdeckung, Zeitstempel, Corporate Actions, Lizenz) | Vor M2-Adapter klären |
| IN-07 | Synology DS423+ Hostprüfung (DSM, Container Manager, realer RAM, Tailscale Serve, verschlüsseltes Off-NAS-Backup) | M5 |
| IN-08 | OpenClaw / Worker-MCP Streamable-HTTP-Kompatibilität | M6 |
| TD-01 | Single-User-Authentifizierung aktuell als optionaler Bearer-Token-Guard (`OPENPORTFOLIO_AUTH_TOKEN`); vollständige Cookie-Session (`Secure`, `HttpOnly`, `SameSite=Strict`) + CSRF-Schutz folgt in M5 vor Tailnet-Betrieb | M5 |
| TD-02 | Windows-lokale `-race`-Ausführung erfordert `gcc`; Linux-`-race` läuft reproduzierbar per `scripts/verify-docker-m1.ps1` | Dokumentiert |

## Konkreter Plan für die nächsten Teilmeilensteine (M2b – M2d)

1. **M2b · Bewertungs- und Marktdaten-Engine (nach visueller M2a-Abnahme):**
   - Versionierte SQLite-Migration `0002_market_data_and_valuation.sql` (`price_quotes`, `fx_quotes`, `valuation_snapshots`, Provenienz, Handelsplatz, Währung, Zeitstempel).
   - Deterministische EUR-Bewertung, TWR, XIRR/IZF und Drawdown in `cockroachdb/apd/v3` mit unabhängig berechneten Referenzfällen, expliziter Kennzeichnung fehlender/veralteter Kurse (niemals stillschweigend `0`) und zuverlässiger Invalidierung bei historischen Korrekturen.
   - Prüfung des bestehenden OpenClaw Market Monitors (nur lesend, keine produktiven Änderungen) bei voller Eigenständigkeit von OpenPortfolio.
2. **M2c · Backend-Frontend-Integration:**
   - Anbindung aller M2a-Views an echte `/api/v1/*`-Endpunkte über TanStack Query (0 Mock-Werte als echt ausgegeben; alle Finanzkennzahlen deterministisch serverseitig).
3. **M2d · Qualität, 20k-Benchmark & Docker-Abnahme:**
   - Vollständige UI01–UI13-Playwright-Abnahme gegen echtes Go-Backend + 20.000 Buchungen / 10 Jahre synthetische Historie, Bundle-Größenmessung, Docker-Rebuild und erneute RAM-/CPU-/I/O-/Latenzmessung inkl. Prüfung der WAL-Checkpoint-I/O-Auswirkungen.
