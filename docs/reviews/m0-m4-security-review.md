# OpenPortfolio — Security & Data-Integrity Review M0–M4 (Sitzungs-Review)

| | |
|---|---|
| **Referenz** | Branch `main`, Commit `97da8e2` (`feat(m4): credit collateral engine, read-only stress & trade simulator, Risk Center UI and MCP contracts`) |
| **Datum** | 2026-12-14 |
| **Umfang** | Ledger-Kern, exakte Dezimalarithmetik, FIFO-Cost-Basis, Bewertung/TWR/XIRR, Kredit/Beleihung/Stress-Simulation (M4), Coinbase-Sync/CSV (M3), Backup/Restore, REST-API, Auth/Headers, SQLite-Konfiguration, Docker/Compose, PWA/Service-Worker, Test- und Benchmark-Läufe |
| **Methode** | Vollständige Code-Durchsicht der Kernpfade, `go vet`, `go test ./... -count=1`, 20k/10y-Benchmark-Lauf, Playwright-E2E gegen live gestarteten Go-Server mit Synthetik-Seed, `tsc -b`, Vite-Produktionsbuild, manuelle Root-Cause-Analysen (u. a. Test-Isolation mit frischer DB) |
| **Arbeitsweise** | Ausschließlich Review. Keine Änderungen am produktiven Quellcode, keine Commits, kein Push, keine produktiven Finanzdaten, keine NAS-/Produktivsystem-Aktionen. Einzige Repository-Änderung ist dieser Bericht. |
| **Gesamteurteil** | **CONDITIONAL GO** — Begründung und Bedingungen in Abschnitt 9 |

## 0. Abgrenzung zu `m0-m4-independent-review.md`

Im selben Verzeichnis existiert mit `docs/reviews/m0-m4-independent-review.md` ein unabhängiger Review zum identischen Commit (`97da8e2`), der mit vier kritischen Befunden (C-01 bis C-04, u. a. historische Bewertung nach Verkäufen, halber Transfer-Storno, Import-Dubletten nur im Preview, Coinbase-Fingerprint-Dedup) auf **NO-GO** für die M5-/Produktivfreigabe abschließt.

Dieser Bericht ist das **separate, eigene Sitzungs-Review** mit eigenen Messungen und Testläufen. Er übernimmt die Ergebnisse des unabhängigen Reviews **nicht** als eigene Befunde; Überschneidungsthemen werden als offene Verdachtsfälle (Abschnitt 6) mit eigenem Verifikationsrezept geführt und im Fazit (Abschnitt 9) berücksichtigt.

## 1. Zusammenfassung

Die Kernarchitektur ist im geprüften Umfang korrekt und sorgfältig umgesetzt: Ledger-Invarianten serverseitig erzwungen, exakte apd/v3-Dezimalarithmetik ohne binäre Gleitkommabeträge für Geld/Stücke, deterministisches FIFO mit driftfreien Teilmengen, atomare verifizierte Backups, gehärteter Non-Root-Read-Only-Container, PWA-Caching ohne Finanzdaten, Fail-closed-Auth im Production-Modus. Alle verfügbaren Tests sind grün, der 20k/10y-Benchmark wurde in dieser Sitzung gemessen.

**Bestätigte Mängel:** (F-01) Test-Isolation der E2E-Suite verletzt — die M3-Coinbase-Suite mutiert geteilten Server-Zustand und macht die M2-Dashboard-Asserts flaky (bewiesen durch reproduzierten Fehlschlag und Beweis des Gegenteils auf frischer DB); (F-02) `GetPerformance` überschreitet das p95<100 ms-Budget messbar (443 ms bei 1Y, 460 ms bei 10Y) und ist im Benchmark **nicht** budget-assertiert; (F-03) der Compose-Default `OPENPORTFOLIO_ENV=development` ohne Token startet standardmäßig unauthentifiziert; (F-04) kein CSP-Header und kein Rate-Limiting (statisch bestätigt abwesend); (F-05) Nicht-EUR-Cash fließt nicht in Kredit-Gross/Net ein, CASH-Sicherheitenkonten zählen nur POSITION-Legs (Verhalten bestätigt, Fachintention offen); (F-06) `docs/testing/ui-acceptance.md` fordert eine `webServer`-Konfiguration, die `playwright.config.ts` nicht enthält.

**Offene Verdachtsfälle (nicht abschließend verifiziert):** einseitiger Transfer-Reversal, fehlende Währungskonsistenzprüfung, PDF-Extraktion innerhalb der Schreibtransaktion, frei übergebbarer Backup-Pfad, fehlende Datumsvalidierung, Coinbase-Fingerprint-Dedup und Cursor-Semantik (Abschnitt 6). Drei dieser Verdachtsfälle wären im Bestätigungsfall kritisch bzw. hoch.

**Nicht ausführbar in dieser Umgebung:** `go test -race` (kein gcc unter Windows/CGO), Docker-Runtime-Prüfung, NAS-nahe Nachweise (Abschnitt 7).

## 2. Testumgebung und ausgeführte Nachweise

| Nachweis | Ergebnis |
|---|---|
| `go vet ./...` | clean |
| `go test ./... -count=1` | grün: api 1.385 s, coinbase 0.247 s, credit 0.632 s, money 0.178 s, valuation 13.456 s |
| `go test -race` | **NICHT AUSGEFÜHRT** (cgo: C-Compiler `gcc` nicht gefunden; agents.md fordert `-race`) |
| 20k/10y-Benchmark (`TestBenchmark20kBookings10Years`, [internal/valuation/benchmark_20k_test.go:25](../../internal/valuation/benchmark_20k_test.go#L25)) | gelaufen, Messwerte in Abschnitt 4 |
| Playwright `m2a-ui.spec.ts` gegen frisch geseedeten Server | **13/13 PASS** (13.7 s) |
| Playwright Gesamtsuite (M2+M3+M4) gegen denselben Server | 10 Fails in M2-Views (Root Cause F-01); M3/M4-Flows 6/6 PASS |
| `npx tsc -b` | clean |
| `vite build` | clean, PWA 26 Precache-Einträge |
| Docker-Build/Run dieser Sitzung | **NICHT AUSGEFÜHRT** (nur statische Prüfung Dockerfile/Compose) |
| NAS-/Produktivnachweise | außerhalb des Auftrags (agents.md: nur lesende Diagnose ohne Freigabe) |

Maschinenvorbehalt: Alle Messwerte stammen von der lokalen Windows-Entwicklungsmaschine, **nicht** von der Synology DS423+; Übertragbarkeit auf NAS-Hardware ist nicht belegt.

## 3. Bestätigt grün geprüfte Bereiche

### 3.1 Dezimalarithmetik und Ledger-Kern

- Finanzarithmetik durchgängig `cockroachdb/apd/v3` mit expliziter Skala; SQLite speichert Finanzwerte als kanonische Dezimalstrings in `STRICT`-Tabellen; REST/MCP übertragen Dezimalstrings. Kein binärer Gleitkommabetrag für Saldi/Stücke gefunden.
- Einzige dokumentierte float64-Ausnahme: XIRR-Iterierer ([internal/valuation/performance.go:239](../../internal/valuation/performance.go#L239)) — bracketed Bisection+Newton (Grid [-0.99..100], 120 Iterationen, 1e-10), Ergebnis wird via apd requantisiert. Abweichung ist dokumentierenswert, aber vertretbar: Ausgabe ist eine Quote, kein Saldo.
- Settlement-Invarianten je Event-Typ (BUY/SELL/DIVIDEND/CRYPTO_SWAP/CREDIT_DRAW/REPAY) serverseitig in `normalizeAndValidateLegs` erzwungen ([internal/ledger/service.go:980](../../internal/ledger/service.go#L980), Mismatch-Fehler an :1112, :1134, :1154, :1163, :1205); striktes apd-Parsing und kanonische Formatierung.
- Dubletten: `DUPLICATE_EXTERNAL_REFERENCE`-Konflikt plus Event-Fingerprint; Buchung invalidiert Bewertungssnapshots `valid = 0 WHERE as_of_date >= trade_date` ([internal/ledger/service.go:341](../../internal/ledger/service.go#L341)).
- Storno: append-only REVERSAL mit exakt negierten Legs, `EVENT_ALREADY_REVERSED`/`CANNOT_REVERSE_REVERSAL`-Schutz ([internal/ledger/service.go:461](../../internal/ledger/service.go#L461) ff., :483-485, :492 ff.).

### 3.2 FIFO-Cost-Basis

- `RebuildAccountInstrumentTx` ([internal/costbasis/fifo.go:88](../../internal/costbasis/fifo.go#L88)): deterministisches FIFO; Teilmengen proportional aus `initialCost` (Skala 2 quantisiert), Restdrift-frei, Endverbrauch nimmt exaktes Reststück; Zu-/Abgänge aus BUY/DIVIDEND(Staking)/SWAP_ACQUIRE/TRANSFER_IN bzw. SELL/SWAP_DISPOSE/TRANSFER_OUT; `REVERSED`-Events werden ausgeschlossen, Rebuild wird über die REVERSAL-Legs ausgelöst. Golden Cases der Testsuite decken u. a. Reversal ab.

### 3.3 Bewertung/Performance

- TWR in reiner apd-Arithmetik, tägliche verkettete Faktoren `(V_end+Outflows)/(V_start+Inflows)`, Start-des-Tages-Einfluss / Ende-des-Tages-Abfluss, GAP-Segmente ohne Interpolation ([internal/valuation/performance.go:40](../../internal/valuation/performance.go#L40)).

### 3.4 Kredit/Beleihung/Stress (M4)

- Dreischichtiges Modell (berechnet / Broker-gemeldet / Zinsprojektion) in `GetCreditRisk` ([internal/credit/service.go:724](../../internal/credit/service.go#L724)); `GetCollateral` (:421) aggregiert apd-Mengen, strikte Flatex-Eligibility (Provider + `collateral_eligible` + Facility-Zuordnung + Nicht-Krypto), fehlende Kurse → konservativ 0,00 mit Warning.
- Beleihungsfaktoren versioniert (valid_from/valid_to, Venue-Priorität), niemals erfundene Defaults; Upsert invalidiert ab `validFrom` betreffende Valuation-Snapshots.
- Simulator strikt read-only: `SimulateStress`/`SimulateTrade` ([internal/credit/simulator.go:17](../../internal/credit/simulator.go#L17), :245) verändern keinen SQLite-Zustand, Kennzeichnung `SimulationOnly`/`NonBinding`; Eingabebereiche erzwungen (Drops 0–70 % global/Asset-Class, 0–95 % pro Instrument, Faktor-Reduktion 0–100 %); Krypto/Coinbase durch `COINBASE_COLLATERAL_FORBIDDEN` ausgeschlossen (:261-264); fehlender Beleihungsfaktor → konservativ 0,00 % mit Warning statt Annahme.

### 3.5 SQLite-Konfiguration

- Serialisierter Einzel-Schreiber: Write-Pool `MaxOpenConns(1)` ([internal/db/sqlite.go:53](../../internal/db/sqlite.go#L53)), Read-Pool 4 (:78); `BEGIN IMMEDIATE` via `_txlock=immediate` + Go-seitigem Mutex und BUSY-Retries (`WithWriteTx`, sqlite.go:186).
- Verbindungs-PRAGMAs auf jeder Verbindung: `foreign_keys(1)`, `busy_timeout(5000)`, `synchronous(FULL)`, `wal_autocheckpoint(1000)`, `journal_mode(WAL)` (sqlite.go:110-116), Startup-Verifikation der effektiven PRAGMA-Werte (sqlite.go:125-139), `CheckpointIfWALExceeds` (Schwelle 4 MiB, im Benchmark nachgewiesen).

### 3.6 Backup/Restore

- `CreateBackup` ([internal/backup/service.go:49](../../internal/backup/service.go#L49)): `VACUUM INTO` in Staging-Datei, `PRAGMA integrity_check` + `foreign_key_check`, SHA-256-Prüfsummen, `SHA256SUMS` + `manifest.json`, atomare Veröffentlichung; Beleg-/Config-Mitnahme mit Hashes (:106, :124).
- `VerifyBackup` (:159) prüft Manifest+Hashes vor Nutzung; `RestoreBackup` (:196) verifiziert zuerst und tauscht atomar.

### 3.7 API-Sicherheit

- Fail-closed: Verweigerung des Starts im Nicht-Development-Modus ohne `OPENPORTFOLIO_AUTH_TOKEN` ([internal/api/server.go:61](../../internal/api/server.go#L61)); Bearer-Vergleich konstant-zeitlich `subtle.ConstantTimeCompare` (server.go:202).
- Security-Header im Middleware-Stack: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store` auf `/api/` (server.go:190-196); Request-ID.
- Body-Limits: JSON-Decoder mit `io.LimitReader(r.Body, 2<<20)` + `DisallowUnknownFields` (server.go:890); Multipart-Upload 10 MiB (handlers_m3.go); PDF-Bytes via `DefaultMaxPDFBytes` begrenzt (server.go:773).
- Statische Assets: `immutable`-Cache nur für gehashte Bundles, `no-cache` für HTML (server.go:870-878).
- MCP: `/mcp` fehlt — korrekt, agents.md ordnet MCP M6 zu; `handlers_m4.go` dokumentiert die kanonischen REST-Verträge als MCP-ready ([internal/api/handlers_m4.go:10](../../internal/api/handlers_m4.go#L10)).

### 3.8 Container und PWA

- Dockerfile: 3-Stage (node:22-alpine Build → golang:1.25-alpine, `CGO_ENABLED=0`, `-trimpath -ldflags "-s -w"` → alpine:3.21 Runtime mit `poppler-utils`, `USER 10001:10001`, HEALTHCHECK auf `/healthz`).
- Compose: `read_only: true`, `cap_drop: ALL`, `no-new-privileges`, tmpfs `/tmp` 64 MB, 127.0.0.1-Port-Binding, Memory-Limit 256 M ([docker-compose.yml](../../docker-compose.yml)); Volume zwingend lokales Dateisystem, dokumentiert.
- PWA: VitePWA precacht ausschließlich statische Assets, `runtimeCaching: []` ([frontend/vite.config.ts:40](../../frontend/vite.config.ts#L40)), Navigate-Fallback-Denylist für `/api/`, `/mcp`, `/healthz` — private Finanzdaten werden nie vom Service-Worker gecacht. `go:embed all:dist` ([web/embed.go](../../web/embed.go)).
- Synthetik-Disziplin: Seed-Datum fest `2026-12-11` ([internal/seed/synthetic.go:17](../../internal/seed/synthetic.go#L17)); Seed nur bei `OPENPORTFOLIO_ENV=development` **und** `SEED_SYNTHETIC=true` ([cmd/openportfolio/main.go:81](../../cmd/openportfolio/main.go#L81) ff.); im Repo ausschließlich synthetische Daten.

## 4. Gemessene Leistung (20k Events / 59.995 Legs / DB 48,38 MiB, Windows-Dev-Box)

| Operation | Messwert | Budget (agents.md) | Status |
|---|---|---|---|
| Bulk-Ingest 20k Buchungen | 2,66 s | — | — |
| FIFO-Rebuild 20k | 714 ms | — | — |
| EvaluatePositions+Sum | p95 500 µs | p95 < 100 ms | OK |
| GetAllocation | p95 501 µs | p95 < 100 ms | OK |
| GetIncome | p95 38,6 ms | p95 < 100 ms | OK |
| GetCreditDetail | p95 1,0 ms | p95 < 100 ms | OK |
| **GetPerformance (1Y)** | **p95 443 ms** | p95 < 100 ms | **Verletzung (F-02)** |
| **GetPerformance (10Y)** | **p95 460 ms** | p95 < 100 ms | **Verletzung (F-02)** |
| WAL-Kontrolle | Checkpoint greift nur ab 4 MiB; keine unnötigen fsyncs (Benchmark-Log) | — | OK |

Methodik: `measure()` im Benchmark ([internal/valuation/benchmark_20k_test.go:419](../../internal/valuation/benchmark_20k_test.go#L419)) mit 10 bzw. 5 Runs für 1Y/10Y (`GetPerformance(all, "2025-12-11"/"2016-12-11", asOf)`, :456-467). Root Cause der Verletzung: tägliche TWR-Punkte erfordern Neubewertung je Tag über den Zeitraum.

## 5. Bestätigte Befunde (Mängel)

### F-01 — Hoch: E2E-Test-Isolation verletzt (geteilter Server-Zustand)

Die M3-Suite synchronisiert Coinbase-Transaktionen in den **geteilten** E2E-Server und verändert damit permanent die kanonische Synthetik-Bilanz, gegen die die M2-Views asserten.

**Beweiskette (in dieser Sitzung reproduziert):**
1. Frischer Server mit Synthetik-Seed (127.0.0.1:18080): `GET /api/v1/summary?scope=all&asOf=2026-12-11` → exakt `assetsEur=125000.00`, `grossEur=140000.00`, `netEur=110000.00`, Status PARTIAL (bewusst, Gold-ETC ohne Kurs).
2. `npx playwright test m2a-ui.spec.ts` isoliert → **13/13 PASS**.
3. Gesamtsuite inkl. `m3-coinbase-views.spec.ts` → **10 Fails** in M2-Dashboards: angezeigt wird **109.965,83 €** statt `110.000,00 €`.
4. Root Cause: die M3-Sync-Pfade buchen die Transaktionen des `NewDefaultSyntheticClient` ([internal/coinbase/types.go:171](../../internal/coinbase/types.go#L171)) in den Ledger: `CB-SYN-2026-REC-001` BTC-Sparplan +0.005, `CB-SYN-2026-SWAP-001` 0,25 ETH → 4,29 SOL, `CB-SYN-2026-STAKE-001` ETH-Staking +0.0125, plus pending SOL-Transfer-in. Bestand danach: BTC 0.25001875, ETH 2.2625, SOL 4.29 → Netto 109.965,83 €.
5. `frontend/playwright.config.ts` hat **keinen** `webServer`-Abschnitt und keine DB-Isolation je Worker/Datei; parallele Worker treffen die Mutation in nichtdeterministischer Reihenfolge → flaky.

Erste Suite ohne laufenden Server: 16 × `ERR_CONNECTION_REFUSED` (ebenfalls Konsequenz der fehlenden `webServer`-Konfiguration).

**Auswirkung:** CI-Ergebnisse sind unzuverlässig; ein grüner Lauf kann an Testreihenfolge scheitern, ein roter an Zustandsverschmutzung statt echtem Defekt.

**Lösungsoptionen (Entscheidung offen):** je Spec isolierter Server+DB (Playwright-Projekt mit `webServer` und eigenem Port/Tempdir), Reset-/Reseed-Endpoint zwischen Spec-Dateien, oder serielle Ausführung mit fester Reihenfolge und aktualisierten Erwartungen.

### F-02 — Hoch: GetPerformance verletzt das p95<100 ms-Budget; Budget ist im Benchmark nicht assertiert

Gemessen (Abschnitt 4): **443 ms (1Y)** / **460 ms (10Y)** p95 gegen [internal/valuation/benchmark_20k_test.go](../../internal/valuation/benchmark_20k_test.go) — der Benchmark assertiert Budgets nur für `EvaluatePositions` (:497), `GetAllocation` (:500), `GetIncome` (:503) und `GetCreditDetail` (:506); für `GetPerformance` existiert **nur ein Logf** (:492-493), keine Assertion. Die Verletzung ist für CI daher unsichtbar.

**Optionen:** Snapshot-Revision-Cache auch für die Tagesreihe, inkrementelle TWR-Verkettung, oder dokumentierte Budgetausnahme mit eigener Budgetzeile im Benchmark. Bis dahin bleibt agents.md-Budget formal verletzt.

### F-03 — Mittel: Unsicherer Compose-Default (unauthentifizierter Start möglich)

[docker-compose.yml:19](../../docker-compose.yml#L19) defaultet `OPENPORTFOLIO_ENV: "development"` und :23 `OPENPORTFOLIO_AUTH_TOKEN: ""`. Das Binary selbst defaultet korrekt auf `production` ([cmd/openportfolio/main.go:81](../../cmd/openportfolio/main.go#L81)) und verweigert dann den Start ohne Token (server.go:61) — aber die Compose-Datei übersteuert das nach unten. Wird die Datei unverändert auf die NAS übernommen, startet eine **unauthentifizierte** Instanz. Empfehlung: Compose-Default auf `production` ändern bzw. Token ohne Default erzwingen; NAS-Runbook um Pflicht-Prüfpunkt ergänzen.

### F-04 — Mittel: CSP fehlt; Rate-Limiting fehlt (statisch bestätigt abwesend)

Der Middleware-Stack setzt nosniff/XFO/Referrer-Policy/no-store (server.go:190-196), aber **keinen `Content-Security-Policy`-Header** — bestätigt durch Header-Enumeration im Code. Ein CSP (z. B. `default-src 'self'` + Nicht-Prod-Nonce-Strategie für Vite-Bundles) fehlt damit als zweite Verteidigungslinie gegen Script-Injection. Ebenso existiert **kein Rate-Limiting** an `/api/` (kein Limiter im Routing/Middleware-Stack server.go:166 ff./183 ff.). Bei 127.0.0.1-/Tailscale-Binding ist die unmittelbare Exposition gering, als Verteidigungstiefe (Fehlkonfiguration, zukünftiges Binding) jedoch relevant. Prioritätsbewertung (Ausnutzungsszenarien) bleibt offen — siehe Abschnitt 6, V-07.

### F-05 — Mittel (Fachintention offen): Nicht-EUR-Cash und CASH-Sicherheitenkonten im Kreditpfad

`queryPortfolioGrossAndNet` ([internal/credit/service.go:1015](../../internal/credit/service.go#L1015)) zählt für Kredit-Gross/Net nur **EUR-Cash**; Nicht-EUR-Cash ist ausgeschlossen (mit Kennzeichnung). `GetCollateral` (:421) bildet Sicherheiten ausschließlich aus **POSITION-Legs** der qualifizierten Flatex-Konten; Guthaben auf als Sicherheitenkonto geführten CASH-Konten fließen nicht als Sicherheit ein. Das Verhalten im Code ist bestätigt; ob es der Vertragslage („Flatex-Sicherheiten werden ausschließlich aus den vertraglich qualifizierten Flatex-Konten bestimmt", agents.md) entspricht, ist eine Fachentscheidung und nicht abschließend verifiziert. Auswirkung: konservative (niedrigere) Kreditlinie — fehlsicher, aber potenziell zu restriktiv.

### F-06 — Niedrig: Doku-/Config-Diskrepanz bei Playwright `webServer`

[docs/testing/ui-acceptance.md:26](../../docs/testing/ui-acceptance.md#L26) fordert eine Playwright-Konfiguration mit lokalem `webServer` bzw. Compose-Testprofil; `frontend/playwright.config.ts` enthält keinen `webServer`-Abschnitt (bestätigt). Folge sind genau die Fehlerbilder aus F-01 (manueller Serverstart nötig, keine Isolation). Behebung zusammen mit F-01.

## 6. Offene Verdachtsfälle (erkannt, nicht abschließend verifiziert)

Zuordnung der im Analyseverlauf identifizierten Risiken:

| Risiko | Klassifikation | Ort in diesem Bericht |
|---|---|---|
| Unzureichende Testisolation | **bestätigt** (reproduziert) | F-01 |
| Performancebudget-Verletzung | **bestätigt** (gemessen) | F-02 |
| Unsicherer Compose-Default | **bestätigt** (Code-Inspektion) | F-03 |
| Fehlendes Rate-Limiting und CSP | Abwesenheit **bestätigt** (Code-Inspektion); Auswirkungsbewertung offen | F-04 |
| Einseitiger Transfer-Reversal | offen (unverifiziert) | V-01 |
| Fehlende Währungskonsistenzprüfung | offen (unverifiziert) | V-02 |
| PDF-Extraktion innerhalb der Schreibtransaktion | offen (unverifiziert) | V-03 |
| Frei übergebbarer Backup-Pfad | offen (unverifiziert) | V-04 |
| Fehlende Datumsvalidierung | offen (unverifiziert) | V-05 |
| Coinbase-Fingerprint-Dedup und Cursor-Semantik | offen (unverifiziert) | V-06 |

### V-01 — Einseitiger Transfer-Reversal (falls bestätigt: kritisch)

**Verdacht:** Ein Transfer zwischen zwei Konten wird als `TRANSFER_OUT`/`TRANSFER_IN` geführt ([internal/ledger/service.go:28-29](../../internal/ledger/service.go#L28)). `ReverseEvent` prüft Event-lokal nur `EVENT_ALREADY_REVERSED` und `CANNOT_REVERSE_REVERSAL` (ledger/service.go:480-485) und negiert die Legs **des einen** Events (:492 ff.); eine Gegenstück-/Paarungsprüfung über Konten ist im geprüften Ausschnitt nicht erkennbar. Werden gepaarte Transfers als zwei unabhängige Events gebucht, storniert das Stornieren nur einer Seite Geld ins Nichts bzw. erzeugt es (Muster „halber Transfer-Storno"): aus 1.000 € werden 1.100 €.
**Unverifiziert:** ob der Transfer-Booking-Pfad (`TransferResult`, ledger/service.go:379 ff.) ein Event mit Legs auf beiden Konten oder zwei Events erzeugt; ob eine Paar-/Link-ID im Schema existiert.
**Rezept:** Golden-Case: Transfer buchen → nur OUT-Seite stornieren → konsolidierten Bestand/Cash prüfen; Schema nach Paar-ID durchsuchen.

### V-02 — Fehlende Währungskonsistenzprüfung (falls bestätigt: hoch)

**Verdacht:** Leg-Validierung prüft Währungen nur als 3-Buchstaben-ISO-Format (`LEG_INVALID_CURRENCY` [internal/ledger/service.go:997](../../internal/ledger/service.go#L997), `LEG_INVALID_ORIGINAL_CURRENCY` :1054, Transfer :379). Ein Abgleich Leg-Währung ↔ Kontowährung ↔ Pflicht-FX-Leg ist im geprüften Ausschnitt nicht erkennbar. Gemischtwährige BUYs ohne FX-Leg würden akzeptiert und verfälschen EUR-Bewertung/Realized-PnL.
**Unverifiziert:** ob Valuation/FX-Schicht die Konvertierung erzwingt oder stillschweigend falsch rechnet.
**Rezept:** Golden-Case mit USD-Leg auf EUR-Konto ohne FX-Leg; Erwartung: Ablehnung oder zwangsläufige FX-Auflösung mit Herkunftsangabe.

### V-03 — PDF-Extraktion innerhalb der Schreibtransaktion (falls bestätigt: mittel)

**Verdacht:** `PopplerExtractor.ExtractText` läuft als Subprozess `pdftotext -layout` (ohne Shell, mit Timeout, begrenztem Output, [internal/imports/pdf.go:27](../../internal/imports/pdf.go#L27), :53). Schreibpfade laufen exklusiv über `WithWriteTx` (BEGIN IMMEDIATE, [internal/db/sqlite.go:186](../../internal/db/sqlite.go#L186), Write-Pool 1 Verbindung). Wird `ExtractText` **innerhalb** dieser Transaktion gerufen, blockiert der Subprozess für seine Laufzeit den einzigen Schreiber (Queue-Bildung, `busy_timeout`-Erschöpfung unter Last).
**Unverifiziert:** Call-Site-Reihenfolge im Flatex-Import-Handler (Extraktion vor vs. innerhalb `WithWriteTx`).
**Rezept:** Call-Graph vom PDF-Upload-Handler bis zur Write-Tx prüfen; Test mit langsamem Extractor-Mock und parallelem Schreibversuch.

### V-04 — Frei übergebbarer Backup-Pfad (falls bestätigt: mittel)

**Verdacht:** `handleVerifyBackup` nimmt `backupDir` direkt aus dem Request-Body ([internal/api/server.go:841](../../internal/api/server.go#L841) ff., Feld :843) und reicht es an `VerifyBackup(ctx, backupDir)` ([internal/backup/service.go:159](../../internal/backup/service.go#L159)) durch — ohne Beschränkung auf das konfigurierte Backup-Verzeichnis (`s.cfg.BackupDir`, wie bei `CreateBackup` :830-831 verwendet) und ohne erkennbare Symlink-/Prefix-Prüfung. Ein authentifizierter Aufrufer kann beliebige Verzeichnisse hashen/manifest-lesen lassen (Pfadexistenz- und Inhalts-Orakel, DoS über sehr große Verzeichnisse). `RestoreBackup(ctx, backupDir, targetDBPath)` (backup/service.go:196) nimmt ebenfalls freie Pfade — derzeit nur CLI-erreichbar (`runBackup`, [cmd/openportfolio/main.go:144](../../cmd/openportfolio/main.go#L144), :158); ein Restore-HTTP-Endpunkt ist nicht sichtbar (nur `POST /api/v1/admin/backups` und `/admin/backups/verify`, server.go:166-168).
**Unverifiziert:** ob Pfadnormalisierung/Guard an anderer Stelle greift; reale Ausnutzbarkeit hinter Bearer-Auth im Tailnet.
**Rezept:** Request mit `backupDir: "/data/../"` o. ä. gegen lokalen Server; Code-Prüfung auf `filepath.Clean`/Prefix-Guard; ggf. Verify auf konfiguriertes Root beschränken.

### V-05 — Fehlende Datumsvalidierung (falls bestätigt: mittel)

**Verdacht:** Handler reichen `asOf` roh aus dem Query-String in die Services durch (u. a. [internal/api/server.go:555](../../internal/api/server.go#L555) ff., :661-662, :682-683; [internal/api/handlers_m4.go:18](../../internal/api/handlers_m4.go#L18)); eine Format-/Plausibilitätsprüfung auf Handler-Ebene ist im geprüften Ausschnitt nicht erkennbar. Für `GetCreditHistory(fromDate, toDate)` ([internal/credit/service.go:832](../../internal/credit/service.go#L832)) ist unklar, ob Reihenfolge/Range/Format geprüft werden.
**Unverifiziert:** Verhalten bei `asOf=2026-13-45` / `asOf=<script>` je Service (möglicherweise validieren Services intern via `time.Parse`).
**Rezept:** Negative-Path-Tests je Endpoint mit ungültigen/zukünftigen/invertierten Datumsangaben; dokumentiertes Fehlerverhalten (4xx statt stiller Fehlverhalten).

### V-06 — Coinbase-Fingerprint-Dedup und Cursor-Semantik (falls bestätigt: hoch)

**Verdacht:** Dedup kombiniert `FingerprintOverride` und semantischen Fingerprint-Match gegen POSTED-Events des Primary-Accounts ([internal/coinbase/service.go:518](../../internal/coinbase/service.go#L518) ff., Match-SQL :537, Cross-Source-Fingerprint :874). Der semantische Match kann — ohne Vorrang der externen Coinbase-ID und ggf. außerhalb der Schreibtransaktion — zwei unterschiedliche Same-Day-Transaktionen mit eigenen IDs zu einer Buchung zusammenführen (**echte Trades würden verworfen**). Cursor-Logik: `cursor_to` aus letzten COMPLETED/PARTIAL-Läufen (service.go:107-113), Zurückhalten vor ältestem Pending (:155-161) mit Idempotenz-Verweis für Replays; Grenzfälle (`ObservedAt`-Vergleiche, Pending, das nach Cursor-Advance settled) könnten Transaktionen überspringen.
**Unverifiziert:** beide Teilhypothesen; Deckung mit C-04 des independent reviews ist thematisch, wurde aber von mir nicht nachgestellt.
**Rezept:** Golden-Case: zwei Same-Day-Buys gleicher Summe mit verschiedenen `externalId` → beide müssen buchen; Cursor-Advance während Pending → Replay muss die inzwischen POSTED-Transaktion liefern; prüfen, dass Fingerprint-Match und Insert in derselben Write-Tx erfolgen.

## 7. Nicht ausgeführte Tests / nicht erbrachte Nachweise

| Nachweis | Grund | Konsequenz |
|---|---|---|
| `go test -race` (agents.md-Pflicht) | kein gcc/CGO auf Windows-Dev-Box | Datenrennen nicht ausgeschlossen — auf NAS/CI nachholen |
| Docker-Build & Runtime-Verifikation dieser Sitzung | nur statische Prüfung von Dockerfile/Compose | Container-Verhalten (Healthcheck, Non-Root, WAL-Volume) nicht live nachgewiesen |
| NAS-nahe Nachweise (Restore-Drill, Tailscale/HTTPS, Ressourcenbudgets auf DS423+) | außerhalb des Auftrags (agents.md: nur lesende Diagnose ohne Freigabe) | Produktivfähigkeit auf Zielhardware unbelegt |
| Benchmark-Übertragbarkeit | Messung auf Windows-Dev-Box | p95-Werte nicht auf NAS-Hardware übertragbar |
| Firefox/WebKit-Smoke, Touch-Kontext, echte PWA-Installation | gemäß ui-acceptance.md offen (F-06-Kontext) | nur Chromium-Playwright nachgewiesen |
| MCP-Endpunkte (`/mcp`) | M6-Scope, noch nicht implementiert | REST-Verträge als MCP-ready dokumentiert (handlers_m4.go:10) |
| GetPerformance-Budget-Assertion | im Benchmark nicht vorhanden (F-02) | Verletzung wird von CI nicht gemeldet |
| V-01 bis V-06 | Verdachtsfälle bewusst nicht nachgestellt (Auftrag: kein Re-Analysis-Zyklus) | Verifikationsrezepte in Abschnitt 6 |

## 8. Empfehlungen (priorisiert, ohne Umsetzung)

1. **P0 — vor jeder Produktivsetzung:** V-01 und V-02 verifizieren (Golden Cases), V-06 verifizieren; F-03 beheben (Compose-Default `production`, Token ohne Default); `-race` auf NAS/CI erbringen.
2. **P1:** F-01/F-06 beheben (Playwright `webServer` je Projekt mit isolierter DB, F-02: GetPerformance-Caching oder Budgetausnahme **plus** Budget-Assertion im Benchmark nachholen, damit CI die Verletzung sieht); V-03 bis V-05 verifizieren.
3. **P2:** F-04 (CSP als `default-src 'self'`, Rate-Limit auf `/api/`); F-05 als Fachentscheidung dokumentieren (ADR), ggf. CASH-Sicherheiten ergänzen; V-04 durch Prefix-Guard beim Verify-Endpunkt schließen.
4. **Prozess:** Benchmark-Budgetzeilen vollständig machen (jeder gemessene Endpunkt geassertet), Maschinenvorbehalt der Messwerte in agents.md/Benchmark-Doku verankern.

## 9. Fazit: CONDITIONAL GO

**Urteil: CONDITIONAL GO.**

- **Begründung:** Der geprüfte Kern ist korrekt und den agents.md-Anforderungen entsprechend umgesetzt (Abschnitt 3): exakte Dezimalarithmetik, Ledger-Invarianten, driftfreies FIFO, atomare verifizierte Backups, gehärteter Container, PWA ohne Finanzdaten-Caching, Fail-closed-Auth. Alle verfügbaren Tests sind grün; die Benchmark-Budgets sind — bis auf GetPerformance — eingehalten.
- **Bedingungen für die Aufhebung (P0, vor M5-/Produktivfreigabe auf der NAS):**
  1. Verifikation bzw. Widerlegung von V-01 (einseitiger Transfer-Reversal) und V-02 (Währungskonsistenz) durch Golden Cases — im Bestätigungsfall sind beide freigabeblockierend.
  2. Verifikation von V-06 (Coinbase-Dedup darf keine echten Trades verwerfen; Cursor darf nichts überspringen).
  3. F-03: Compose-Default darf keine unauthentifizierte Instanz starten können.
  4. `go test -race` und Docker-Runtime-Verifikation auf NAS/CI nachholen; Restore-Drill tatsächlich testen (agents.md: „Restore tatsächlich testen").
- **Kein unbedingtes GO**, weil (a) drei potenziell kritische/hoch eingestufte Verdachtsfälle ungeprüft sind, (b) die Test-Isolation (F-01) die Verlässlichkeit der E2E-Suite untergräbt und (c) das agents.md-Leistungsbudget für GetPerformance gemessen verletzt ist (F-02).
- **Kein NO-GO für die laufende Entwicklung:** Kein bestätigter Befund verletzt die Buchungsintegrität des Ledger-Kerns; lokale Entwicklungs- und Testarbeit kann fortgesetzt werden.

Querverweis: Die vier kritischen Befunde des unabhängigen Reviews (C-01 bis C-04 in `docs/reviews/m0-m4-independent-review.md`) sind mit den Bedingungen 1–3 konsistent; deren eigenständige Nachstellung bleibt erforderlich, da dieser Bericht sie nicht verifiziert hat.

