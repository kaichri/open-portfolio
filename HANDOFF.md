# Übergabe · OpenPortfolio

Stand: 2026-12-15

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
- **M3 · Coinbase und Konsolidierung (2026-12-14, abgeschlossen & abgenommen, Tag `m3-complete` `6bdf30c`):**
  - Migration `0003_coinbase_sync_and_migration.sql`, lesender Coinbase-Adapter (`internal/coinbase/`) inkl. CSV-Fallback, Krypto-Käufe/Sparpläne/Verkäufe/Swaps (`CRYPTO_SWAP`), Staking-Rewards, Gebühren & interne Transfers (`TWR = 0,00 %`), idempotenter Sync mit Watermark-Schutz, Bestandsabgleich pro Asset, benutzerdefinierte Portfolioansichten (`CRUD /api/v1/views`, `scope=view:<id>`), Parqet-Cutover-Planer (`IN-02` transparent unverifiziert) sowie `/integrations`-UI. Verträge in [docs/contracts/m3-coinbase-and-migration-contracts.md](docs/contracts/m3-coinbase-and-migration-contracts.md).
- **M4.1 · Financial Integrity & Security Hardening (Phase 0 & M4.1a–f abgeschlossen — Zwischenabnahme M4.1f ausstehend, bereit für unabhängiges M4.1g-Audit durch DeepSeek & Astra):**
  - **Review-Berichte gesichert (`3a82057`):** Unabhängige Reviews unter [docs/reviews/](docs/reviews/m0-m4-consolidated-review.md) (`m0-m4-independent-review.md`, `m0-m4-security-review.md`, `m0-m4-consolidated-review.md`, `m4.1-remediation-plan.md`, `m4.1-acceptance-checklist.md`) unverändert im Repository dokumentiert.
  - **Phase 0 abgeschlossen & freigegeben (`3c70152`):** Isolierte Docker-Verifikationsskripte (`K44`), pro-Test-isolierte Playwright-Fixtures ohne Reset-Route (`K38/R16`), Fail-Closed-Produktionsstart (`K08`), Coinbase-Live-Sperre vor jeder DB-Mutation (`K14`), `os.OpenRoot`-gebundene Backup-Verifikation per `bundleId` (`K29`), strikte HTTP-/JSON-/Upload-Limits (`413`, `K30`), `modernc.org/sqlite v1.58.0` (`SQLite >= 3.51.3`, `CheckpointTruncateResult`, harter Crash-Recovery-Test `K43/R19`) sowie Trennung von Race-Detector-Lauf und Wanduhr-Latenzbudgets.
  - **M4.1a abgeschlossen & freigegeben (`970f7ae`):** Migration [0005_m41a_integrity_and_revisions.sql](internal/db/migrations/0005_m41a_integrity_and_revisions.sql) (`domain_state.input_revision`, `import_document_row_claims`, `lot_transfer_carryovers`), geschlossene Ledger-Validierungsmatrix & persistierte 4-Nachkommastellen-Präzision (`K05/K46/R5`), strikter Dezimal-/Datumsparser (`K34/K41/R18`), atomare Transfergruppen-Stornos/Ersetzungen & Ablehnung einseitiger Transfer-Stornos (`K02/R2`), FIFO-Kostenbasis-Übertrag bei Wertpapiertransfers (`K20/R14`), zwingendes `If-Match` auf View-`PUT`/`DELETE`, Transfer-`Idempotency-Key` & SQL-Vorfilterung vor `LIMIT` (`K28`), PDF-Extraktion außerhalb der SQLite-Schreibtransaktion (`K40/R18`), strikte Parqet-/Coinbase-CSV-Adapter (`K31`), Commit-Time-Revalidierung gegen TOCTOU & Policy-Wechsel (`K03/K25/K26/R3`).
  - **M4.1b abgeschlossen & freigegeben (`cf8f5af`):** Migration [0006_m41b_cache_and_fx_integrity.sql](internal/db/migrations/0006_m41b_cache_and_fx_integrity.sql) (`performance_snapshots`, `ix_fx_quotes_eur_lookup`), rein stichtagsbezogenes historisches FIFO (`K01/R1/R1b`), konsistente Lesetransaktion & revisionsgeprüfte Cache-Publikation (`K11/R9`), strikte EUR-FX-Paarbindung & Vollkandidaten-Rang (`K18/K19/R13`), ereignisbezogene Netto-Dividenden (`K45/R14`), vollständige tägliche Kalenderauswertung vor Extremwert-Downsampling (`K06/R6`), strikte `GAP`/Peak-Reset-/Stale-Sperre (`K07/R7`), 50-stelliger `apd/v3`-XIRR-Solver (`K10/R8`).
  - **M4.1c abgeschlossen & freigegeben (`0353fcc`):** Migration [0007_m41c_coinbase_identities_and_checkpoints.sql](internal/db/migrations/0007_m41c_coinbase_identities_and_checkpoints.sql) (`external_tx_identities`, `sync_checkpoints`, `sync_conflicts`), autoritative Coinbase-IDs & Konflikterhaltung (`K04/R4`: `1,0 ETH`, `2.008,00 €`), dauerhafte Checkpoints mit Pending-Rewind & Mehrseiten-Atomizität (`K42/R4`), strikte Stablecoin-/Fiat-/12-Stellen-Trennung (`K15/R12`), exakte Bestandsabgleich-Wahrheitstabelle (`K17/R12`), atomare Vorabvalidierung ohne Trade-zu-Spot-Überschreibung (`K48/R12`) und Endprüfung der Coinbase-Live-Sperre (`K14`).
  - **M4.1d abgeschlossen & freigegeben (`b62e3db`):** Entfernung pauschaler `60 %`-Beleihungs-Fallbacks (`K12/R10`: ohne Regel exakt `0,00 €` Sicherheit und `-300,00 €` Spielraum), konsistente Kredithistorie mit Reserven & aktiven Nicht-Storno-Zinsen (`K16/R10`), stabile Upsert-IDs & Intervallvalidierung (`K22/R10`), eindeutige Fazilitätsauflösung & Fremdwährungs-FX (`K23`), Trade-Simulator-Machbarkeit & Nebenwirkungsfreiheit (`K24/R15`), Herkunftstrennung (`CONTRACT_CONFIRMED` / `USER_CONFIGURED` / `UNCONFIRMED`, `K47`).
  - **M4.1e abgeschlossen & freigegeben (`5b5337c`):** Vollständiges Backup, Offline-Restore & Crash-Recovery (`K13/R11`) sowie Abschlussprüfung `K08`, `K29`, `K30`, `K43` (inhaltsadressierte Originalbelege unter `receipts/by-hash/`, Manifest `v2.0`, Secret-Ausschluss, `os.OpenRoot`/`fs.WalkDir`-Vollständigkeitsprüfung, exklusives OS-Dateilocking `flock`/`LockFileEx`, Same-FS-Staging, vollständige Vorgänger-Sicherung inkl. WAL/SHM, `fsync`-Recovery-Journal `.restore-journal.json`, 12 Crash-/Rollback-Tests und isolierter Docker-Backup-/Restore-Drill).
  - **M4.1f abgeschlossen (Zwischenabnahme ausstehend — M4.1g startet erst nach Freigabe):**
    - **UI-Bewertungsstichtag & Zeitzone (`K09`, `K41`):** Fest verdrahtetes `DEFAULT_AS_OF` (`2026-12-11`) entfernt; `/healthz` liefert reale `Europe/Vienna`-`serverDate` (via `time/tzdata` & injizierbare Uhr) getrennt vom optionalen `syntheticMode`/`syntheticAsOf`; gemeinsamer `ValuationDateProvider` ([valuationDate.tsx](frontend/src/lib/valuationDate.tsx)) mit URL-Sync (`?asOf=YYYY-MM-DD`), kompaktem Stichtags-Picker in `AppShell`, schaltjahr-/jahresgrenzfesten Relativbereichen (`1M`, `3M`, `YTD`, `1J`, `MAX`), `asOf`-Propagierung über alle Ansichten (`Overview`, `Positions`, `PositionDetail`, `Allocation`, `Activity`, `Income`, `Financing`) und sauberer Empty-DB-Anzeige bei fehlender Kreditfazilität (`K36`).
    - **Scoped Positionsdetail, Vor-2020-Historie & Pagination (`K37`):** `GET /api/v1/positions/{instrumentId}` ohne Fallback auf `scope=all` (`404` bei fremdem Scope), Kursreihe ab `1900-01-01` bis `asOf`, SQL-Filterung nach Scope/Instrument/Datum vor `LIMIT`/`OFFSET` inkl. `totalActivities` & `hasMore`; `GET /api/v1/activities` liefert ebenfalls `total`/`hasMore`.
    - **Browser-/Header-Schutz & SPA-Fallback (`K32`, `K33`-M4.1f-Anteil, `K36`):** Fehlende statische Assets (`/assets/*.js`) liefern `404` statt `200 text/html`; strenge `Content-Security-Policy` (ohne `unsafe-eval`) & `Permissions-Policy`; falsche HTTP-Methode auf bekannten `/api/v1/*`-Routen liefert `405 Method Not Allowed` mit `Allow`-Header; PWA `navigateFallbackDenylist` sperrt zusätzlich `/^\/assets\//` (`runtimeCaching: []`); reservierte Stress-Preset-Namen gegen Nutzer-Überschreibung geschützt (`409 PRESET_NAME_RESERVED`).
    - **Testtiefe, Build-Reproduzierbarkeit & Isolation (`K21`, `K27`, `K35`, `K38`, `K44`):** JSON-getriebene Ausführung von [m0-golden-cases.json](docs/contracts/m0-golden-cases.json) + `K21`-Gegenprobe ([m41f_ui_security_detail_test.go](internal/api/m41f_ui_security_detail_test.go)); 6 isolierte React-/TypeScript-Unittests via `npm test` ([ui-states.test.tsx](frontend/src/__tests__/ui-states.test.tsx)); `frontend/tsconfig.tsbuildinfo` enttrackt & in `.gitignore` ignoriert, hermetisches `typeRoots` in [tsconfig.json](frontend/tsconfig.json); frischer 2-Kopien-Checkout-Build ([verify-fresh-checkout-m41f.ps1](scripts/verify-fresh-checkout-m41f.ps1)) grün; **18/18 Playwright-Tests** inkl. Reihenfolge-/Worker-Matrix (`M3→M2`, `M2→M3`, `M4`, 1 & 2 Worker, `--retries=0`, 0 Konsolen-/CSP-Fehler, `axe-core` sauber); vollständige `K01`–`K48` / `R1`–`R19`-Nachweismatrix für M4.1g unter [m4.1-remediation-evidence-matrix.md](docs/reviews/m4.1-remediation-evidence-matrix.md).
    - **Formales K39-Performance- & Ressourcenprotokoll (`K39/R17`):** Beschränkter `input_revision`-geprüfter Kredit-Cache in [internal/credit/service.go](internal/credit/service.go); Linux-amd64-HTTP-Benchmark ([m41f_k39_http_benchmark_test.go](internal/api/m41f_k39_http_benchmark_test.go), 20.000 Buchungen / 10 Jahre, 30 kalt / 100 warm, Nearest-Rank `ceil(0,95×n)`): alle warmen Budgets (`< 100 ms`) bei **`0,30–10,56 ms`** p95, `10Y`-Historie kalt **`324,8 ms`** (`< 1.000 ms`), Go-Heap `3,02 MiB` / Prozess-RSS `34,5 MB` (`VmHWM 102,1 MB`), Docker-Container `69,8 MB` Image / Idle **`20,86 MiB`** / `0,00 % CPU` / Post-Load **`25,80 MiB`**.
- **M4 · Kredit, Beleihungswerte und Stresssimulation (2026-12-14, abgeschlossen, Tag `m4-complete`):**
  - Versionierte SQLite-Migration [0004_credit_collateral_and_stress.sql](internal/db/migrations/0004_credit_collateral_and_stress.sql) (`instrument_lending_factors`, `credit_facility_rates`, `credit_facility_external_snapshots`, `credit_stress_scenarios`, alle `STRICT` mit kanonischen Dezimalstrings).
  - **Deterministisches Kredit- & Beleihungsmodell (`internal/credit/service.go`):** Vertragliche Kreditlinie, gebuchter Kreditsaldo, versionierte/historisierte Beleihungsfaktoren pro ISIN und optionalem Handelsplatz (ohne stille Standardannahmen), Beleihungswert pro Position & gesamt, effektiver Kreditrahmen (`min(contractLimit, totalCollateral)` mit explizitem `COLLATERAL_BOUND`/`CONTRACT_LIMIT_BOUND`), Sicherheitspuffer, kritischer Kursrückgang `d*`, gebuchte Zinsen/Gebühren + optionale Zinskostenprojektion, offene Orders/Reserven, explizite **3-Schichten-Trennung** (*Berechnetes Modell* vs. *extern von Flatex gemeldeter Verfügungsbetrag inkl. Abweichung* vs. *unverbindliches Stressszenario*), transparente `IN-04`-Hinweise auf unbestätigte Vertragsregeln sowie strikte Coinbase-Isolation (`excludedPositions` stets `0,00 €` Sicherheit). `/api/v1/summary` und `/api/v1/credit/risk` liefern bit-identische Basiswerte (`30.000,00 €`).
  - **Rein lesende Stress- & Tradesimulation (`internal/credit/simulator.go`):** Globaler Kursrückgang `0–70 %`, anlageklassenspezifische Rückgänge (Aktien/ETFs/Gold), individuelle Instrumenten-Overrides, globale & einzelne Beleihungsabschläge, Kreditziehung/-rückzahlung, Zinsänderung sowie Kauf-/Verkaufssimulation inkl. Gebühren & Finanzierungsquelle (`CREDIT`/`CASH`). Garantiert rein lesend (`ReadDB()`, 0 Ledger-/DB-Mutationen); Coinbase-/Krypto-Instrumente als Flatex-Sicherheit abgewiesen.
  - **Premium-UI Risk Center (`/financing`, [FinancingPage.tsx](frontend/src/pages/FinancingPage.tsx)):** KPI-Leiste, `IN-04`-Transparenzbanner, 3-Schichten-Vergleichskarte, interaktive Stress-Slider & Presets (`Referenzfall` → exakter Grenzwert `0,00 €`, `Extremstress` → Unterdeckungs-Alert), eigene Szenarien speichern/löschen, Side-by-Side-Szenariovergleich, Trade- & Finanzierungssimulator, historisches ECharts-Kredit-/Beleihungsdiagramm + zugängliche Tabellenalternative, Beleihungswerttabelle pro Position mit Stress-Overrides sowie Block „Ausgeschlossene Vermögenswerte (Coinbase · 0,00 € Sicherheit)“.
  - **Vorbereitung für MCP / CK MCP (M6):** REST-Verträge für `portfolio_get_credit_risk`, `portfolio_get_collateral`, `portfolio_stress_test`, `portfolio_simulate_trade` und `portfolio_get_credit_history` verbindlich in [docs/contracts/m4-credit-and-stress-contracts.md](docs/contracts/m4-credit-and-stress-contracts.md) und [docs/architecture/api-requirements.md](docs/architecture/api-requirements.md) dokumentiert (MCP-Endpunkt `/mcp` folgt erst in M6).
  - **Verifikation:** Alle M0–M4 Go-Tests inkl. 7 neuer M4-Golden-Cases (`MC-01a`–`MC-07`) + Linux `CGO_ENABLED=1 go test -race -short` + echtes `pdftotext 25.12.0` + 20k/10y-Benchmark + **16/16 Playwright-Tests** (`UI01`–`UI13`, M3 Views/Sync, M4 Risk Center inkl. `axe-core` = 0 Critical/Serious) + Live-Browser-QA (0 Konsolenfehler, alle Layout-Befunde behoben) + 3-Stage-Docker-Verifikation ([scripts/verify-docker-m4.ps1](scripts/verify-docker-m4.ps1)) + **vollständiger Build & Test aus frischem Git-Clone** bestanden.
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

## Gemessene Ressourcen- und Benchmark-Werte (M4 abgeschlossen, 2026-12-14)

### 1. Vollständiger 3-Stage-Docker-Container (`openportfolio:local-m4`, Linux Alpine 3.21 + Go 1.25 + React/ECharts/Motion PWA + `poppler-utils`)

| Metrik | Zielbudget (DS423+) | M2 (PWA + Engine) | M3 (+ Coinbase & Views) | **M4 (+ Risk Center, Kredit & Stress)** |
| --- | --- | --- | --- | --- |
| Container-Image-Größe | schlank (1 Container) | 67,3 MB | 68,4 MB | **68,7 MB** (inkl. PWA + Fonts + `pdftotext 25.12.0`) |
| Frontend-Bundle (JS + CSS gzipped) | optimiert, Tree-Shaking | 404,32 kB | 411,00 kB | **418,48 kB gzip** (`echarts` 181,58 kB, `index` 125,92 kB, `tanstack` 56,88 kB, `motion` 32,02 kB, `css` 22,08 kB; PWA-Precache 26 Einträge / 1.471 KiB) |
| Idle-RAM (`docker stats`) | **< 100 MB** | 18,34 MiB | 18,47 MiB | **12,09 MiB** (8,3× unter Budget) |
| Post-Load-RAM (250 API-Calls + Stress/Trade-Sims + 2 Coinbase-Syncs + `VACUUM INTO` Backup + Verify) | **< 200 MB** | 28,68 MiB | 29,94 MiB | **22,27 MiB** (9,0× unter Budget) |
| Idle- & Post-Load-CPU / Prozesse | **nahe 0 % / 1 Prozess** | 0,00 % | 0,00 % / 0,02 % | **0,00 % / 0,00 %** (`PIDs = 8`, 1 Go-Binary, 0 Node-Prozesse) |
| Container Disk-I/O (Idle → Post-Load + Backup) | minimal | `13,7 / 3,13 MB` | `13,7 / 3,93 MB` | `0 B` Read / `2,77 MB → 4,39 MB` Write |
| Kaltstart bis `/healthz` ok (`milestone: M4`) | schnell (< 1 s App) | 862,2 ms | 944,8 ms | **1.083,9 ms** (inkl. `docker compose up -d` + Migrationen `0001`–`0004` + Seed) |
| Container API p50 / p95 (`/summary`) | **p95 < 100 ms** | 1,17 / 1,39 ms | 1,27 / 1,66 ms | **1,04 ms / 1,18 ms** |
| Container API p50 / p95 (`/credit/risk`) | **p95 < 100 ms** | — | — | **1,91 ms / 2,14 ms** |
| Container API p50 / p95 (`/credit/collateral`) | **p95 < 100 ms** | — | — | **1,92 ms / 2,32 ms** |
| Container API p50 / p95 (`/credit/stress`) | **p95 < 100 ms** | — | — | **2,94 ms / 4,18 ms** |
| Container API p50 / p95 (`/credit/history`) | **p95 < 100 ms** | — | — | **21,85 ms / 31,86 ms** |
| Fail-Closed Production Check (ohne Auth-Token) | zwingend | Bestanden | Bestanden | **Bestanden (`EXIT=1`)** |

### 2. 20.000-Buchungen / 10-Jahres-Historien-Benchmark (Linux Container, M4-Stand)

- **Datensatz:** `20.000 ledger_events`, `59.995 ledger_legs`, `36.530 price_quotes`, `3.653 fx_quotes` → SQLite-Dateigröße **`48,31 MiB`**, Bulk-Ingest **`2,519 s`**, kompletter 10-Instrumente-FIFO-Rebuild **`545 ms`**.
- **WAL-I/O-Strategie:** Nach 20k-Bulk-Write (`43.030 KiB` WAL) löst `CheckpointIfWALExceeds(4 MiB)` aus (`→ 0 KiB`). Nach kleinem Einzel-Write (`48 KiB` WAL) wird **kein** `TRUNCATE`-Checkpoint ausgelöst (`triggered=false`).
- **Latenzen bei 20.000 Buchungen:** `EvaluatePositions + Summary` **p95 `0,147 ms`**, `GetAllocation` **p95 `0,179 ms`**, `GetCreditDetail` **p95 `0,274 ms`**, `GetIncome` **p95 `40,95 ms`**, `GetPerformance (1Y)` **p95 `334,08 ms`**, `GetPerformance (10Y)` **p95 `373,07 ms`** (Gesamtlauf `10,09 s`).

*(Hinweis: Validierung direkt auf der produktiven Synology DS423+ folgt nach Freigabe in M5.)*

## Reproduktionsbefehle (Frischer Checkout & M4.1f komplett)

```powershell
# 1. Frontend aus sauberem Checkout installieren, prüfen, testen und bauen (web/dist für go:embed)
Set-Location frontend
npm ci --no-audit --no-fund
npm run typecheck
npm test
npm run build
Set-Location ..

# 2. Go-Build in temporäres Ausgabeverzeichnis + vet + vollständige Go-Tests
$env:Path = "$env:LOCALAPPDATA\Programs\Go\bin;" + $env:Path
go build -o "$env:TEMP\openportfolio-verify.exe" ./cmd/openportfolio
go vet ./...
go test -count=1 ./...

# 3. Vollständige Linux-Docker-Prüfung (CGO_ENABLED=1 go test -race + echtes pdftotext + 20k-Benchmark + 3-Stage-Build + Fail-Closed + docker stats)
powershell -ExecutionPolicy Bypass -File scripts/verify-docker-m4.ps1

# 4. Isolierter Docker Backup-/Live-Lock-/Offline-Restore-Drill
powershell -ExecutionPolicy Bypass -File scripts/verify-docker-backup-restore-m41e.ps1

# 5. Frischer 2-Kopien-Checkout-Build (lokal + Docker ohne lokales web/dist)
powershell -ExecutionPolicy Bypass -File scripts/verify-fresh-checkout-m41f.ps1

# 6. Isolierte Playwright-E2E-Suite (18 Tests, je Test eigene DB & Serverinstanz, --retries=0)
Set-Location frontend; $env:OP_BINARY_PATH = "$env:TEMP\openportfolio-verify.exe"; npx playwright test --workers=2 --retries=0
```

## Offene Integrationsnachweise & technische Schulden

Vollständige Checkliste in [docs/contracts/m0-open-integration-proofs.md](docs/contracts/m0-open-integration-proofs.md):

| ID | Offener Punkt / technische Schuld | Status / Ziel |
| --- | --- | --- |
| IN-01 | Reale österreichische Flatex-PDF-Layouts (Kauf, Verkauf, Sparplan, Fondsausschüttung mit Agio/KESt/Quellensteuer, Storno, Zins-/Kreditbeleg) | Noch nicht mit privaten Belegen abgeglichen; unbekannte PDFs werden deterministisch als `UNSUPPORTED_FORMAT` abgewiesen |
| IN-02 | Reales historisches Parqet-Exportformat | **Unverifiziert** (im Basistarif gesperrt). Nur synthetisches Beispielformat `parqet-synthetic-example-v0` für Mechanik-Tests aktiv |
| IN-03 | Produktentscheidung Kostenbasis: `FIFO_V1` vs. optionales gleitendes Durchschnittskostenverfahren | `FIFO_V1` aktiv; vor M2 bestätigen |
| IN-04 | Reale Flatex-Kreditvertragsregeln (Limit, Beleihungssätze, Kappungen, Zinsen, Schwellen) | Vollständiges Kredit-, Beleihungs- und Stressmodell in M4 umgesetzt ([m4-credit-and-stress-contracts.md](docs/contracts/m4-credit-and-stress-contracts.md)); unbestätigte Modellregeln werden transparent als `UNCONFIRMED_MODEL / IN-04` ausgewiesen, bis echte Flatex-Vertragsparameter durch den Betreiber hinterlegt werden |
| IN-05 | Coinbase API-Leseabdeckung (App Track vs. Advanced Trade Fills, Rewards, Transfers, CSV-Fallback) | Read-Only-Adapter, CSV-Fallback, Sync & Abgleich auf synthetischen Fixtures in M3 umgesetzt ([m3-coinbase-and-migration-contracts.md](docs/contracts/m3-coinbase-and-migration-contracts.md)); realer Live-API-Scope-Abgleich mit privaten Read-Only-Credentials noch offen |
| IN-06 | Market Monitor & historische EUR-Kurs-/FX-Quellen (Abdeckung, Zeitstempel, Corporate Actions, Lizenz) | Lesende Vorprüfung dokumentiert ([m2b-market-monitor-evaluation.md](docs/contracts/m2b-market-monitor-evaluation.md)); konkreter Feed-Abgleich auf DS423+ noch offen |
| IN-07 | Synology DS423+ Hostprüfung (DSM, Container Manager, realer RAM, Tailscale Serve, verschlüsseltes Off-NAS-Backup) | M5 |
| IN-08 | OpenClaw / Worker-MCP Streamable-HTTP-Kompatibilität | M6 |
| TD-01 | Single-User-Authentifizierung aktuell als optionaler Bearer-Token-Guard (`OPENPORTFOLIO_AUTH_TOKEN`); vollständige Cookie-Session (`Secure`, `HttpOnly`, `SameSite=Strict`) + CSRF-Schutz folgt in M5 vor Tailnet-Betrieb | M5 |
| TD-02 | Windows-lokale `-race`-Ausführung erfordert `gcc`; Linux-`-race` läuft reproduzierbar per `scripts/verify-docker-m1.ps1` | Dokumentiert |

## Konkreter Plan für den nächsten Meilenstein (M5 · Privater Betrieb und PWA)

1. **Single-User-Authentifizierung & Browser-Sicherheit (`TD-01`):**
   - Vollständige serverseitige Eigentümeranmeldung mit Passwort-Hash (`argon2id`), signierten Session-Cookies (`Secure`, `HttpOnly`, `SameSite=Strict`), CSRF-Schutz für alle Browser-Schreiboperationen sowie getrennte technische Identitäten/Tokens für künftige Automations- und M6-MCP-Zugriffe.
2. **Gehärteter DS423+-Betrieb, Monitoring & verschlüsseltes Off-NAS-Backup (`IN-07`):**
   - Reproduzierbares Compose-Profil für Synology DS423+ (lokales Btrfs-/ext4-Volume, Tailscale Serve HTTPS, Health-/Data-Status-Endpunkt, automatisierte tägliche `VACUUM INTO`-Backups + verschlüsselter Off-NAS-Export mit verifiziertem Restore-Drill).
   - Nach Erstbereitstellung Aufnahme in eine bestehende Betriebsverwaltung.
3. **PWA-Offline-Hülle & DS423+-Benchmark:**
   - Überprüfung des Offline-Fallback-Zustands (Service Worker cacht ausschließlich statische Assets, niemals `/api/*`), PWA-Installation auf Zielgeräten sowie reproduzierbare Messung von RAM, CPU, I/O und API-Latenzen direkt auf der DS423+.
