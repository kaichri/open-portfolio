# Übergabe · OpenPortfolio

Stand: 2026-12-11

## Arbeitsstand

- **Phase 1 & 1.5:** Abgeschlossen und als lokaler Git-Checkpoint mit Tag `phase-1.5-complete` (`923dd2f`) gesichert.
- **M0 · Belege und Verträge:** Abgeschlossen (`efd7032`) und nach Architekturreview konsistent auf **Go + SQLite** aktualisiert. Vorhanden sind `ADR-0001`–`ADR-0006`, Import-/Buchungsverträge ([m0-import-and-ledger-contracts.md](docs/contracts/m0-import-and-ledger-contracts.md)), 10 maschinenlesbare synthetische Golden Cases ([m0-golden-cases.json](docs/contracts/m0-golden-cases.json)) und offene Integrationsnachweise ([m0-open-integration-proofs.md](docs/contracts/m0-open-integration-proofs.md)).
- **M1 · Ledger und Flatex (Go + SQLite Single-Container):** Vollständig implementiert, getestet und per Docker-Lauf gemessen:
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
- **Unabhängigkeit von KI-Workern:** OpenPortfolio rechnet zu 100 % deterministisch ohne LLM und funktioniert jederzeit vollständig ohne OpenClaw oder Worker MCP. Späteres lesendes `/mcp` (M6) teilt exakt dieselben Abfragepfade wie `/api/v1/*`.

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

## Konkreter Plan für den nächsten Meilenstein (M2 · Bewertete Oberfläche)

1. **M2.1 · Kurs-/FX-Schicht & Bewertungsengine (Go + SQLite):**
   - Migration `0002_market_data_and_valuation.sql`: `price_quotes`, `fx_quotes`, `valuation_snapshots` (alle Werte kanonische Dezimal-`TEXT`-Strings in `STRICT`-Tabellen).
   - Marktdaten-Adapter-Interface (inkl. synthetischem deterministischem Testfeed + EZB-FX-/Market-Monitor-Adapter nach Klärung `IN-06`), Handelskalender- und Stale-Status-Logik (inkl. Wochenende für Krypto).
   - Historische EUR-Bewertung (`GET /api/v1/summary`, `/api/v1/positions`, `/api/v1/positions/{instrumentId}`, `/api/v1/performance`, `/api/v1/allocation`, `/api/v1/income`) mit exakter `apd/v3`-Berechnung von Brutto/Cash/Schulden/Netto, TWR, XIRR/IZF und Drawdown (mit Qualitätsstatus bei Datenlücken).
2. **M2.2 · Premium-Frontend-Scaffold (`frontend/` → `web/dist` via `go:embed`):**
   - React + TypeScript + Vite + Tailwind CSS + shadcn/ui + Motion (`prefers-reduced-motion`) + Apache ECharts + TanStack Table/Query/Router + Lucide Icons + PWA-Hülle (Service Worker cacht strikt nur statische Assets).
   - Design-Tokens aus [design-tokens.json](docs/design/design-tokens.json), Light/Dark/System-Themes, responsive Layouts für 390 / 768 / 1.440 / 1.920 / 2.560 px.
3. **M2.3 · Zentrale Ansichten & visuelle Abnahme:**
   - Routen `/overview`, `/positions`, `/positions/{instrumentId}`, `/activity`, `/performance`, `/allocation`, `/income`, `/costs`, `/imports`, `/settings` gemäß [component-catalog.md](docs/design/component-catalog.md) und [interaction-spec.md](docs/design/interaction-spec.md).
   - Aktive visuelle Prüfung im integrierten Browser + reproduzierbare Playwright-Tests (`UI01`–`UI13`) für Desktop, Tablet, Smartphone, Light Mode und Dark Mode sowie Benchmark-Check mit 20.000 synthetischen Buchungen.
