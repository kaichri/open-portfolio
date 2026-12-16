# API-Anforderungen

## Anwendungsgrenzen

React, TypeScript und Vite liefern eine Premium-PWA. Tailwind CSS, shadcn/ui, Motion und Lucide Icons bilden die UI, Apache ECharts die Visualisierung, TanStack Table, Query und Router Tabellenzustand, Datenabrufe und Navigation. Ein schlankes **Go**-Backend liefert das gebaute Frontend via `go:embed`, stellt REST unter `/api/v1` und einen separaten lesenden MCP-Endpunkt unter `/mcp` bereit. Eingebettetes **SQLite** (WAL, `STRICT`, versionierte SQL-Migrationen, kanonische Dezimalstrings) speichert Domäne, Import- und Bewertungsrevisionen auf dem lokalen Dateisystem. Docker Compose bündelt den Non-Root-Single-Container. Same-Origin HTTPS für UI und REST über Tailscale, serverseitige Single-User-Anmeldung trotz privatem Tailnet, Cookie mit Secure, HttpOnly und SameSite sowie CSRF-Schutz für Browser-Schreiboperationen. Eingehende UI- und MCP-Zugänge werden getrennt autorisiert; OpenPortfolio bleibt vollständig unabhängig von OpenClaw oder Worker MCP.

## REST-Verträge

| Pfad | Methode | Vertrag |
| --- | --- | --- |
| `/api/v1/portfolios`, `/api/v1/views` | GET, POST | Listen, Kontenzuordnung oder Ansichtsdefinition prüfen und erstellen |
| `/api/v1/portfolios/{id}`, `/api/v1/views/{id}` | GET, PATCH | Lesen und versionsgeprüfte Änderung mit If-Match |
| `/api/v1/summary` | GET | Scope, Stichtag, Brutto/Cash/Schulden/Netto, Kreditstatus und Abdeckung |
| `/api/v1/positions`, `/api/v1/positions/{instrumentId}` | GET | Bewertete Holdings, Status, Buchungsbezug, Kurse und Einstand |
| `/api/v1/activities`, `/api/v1/activities/{id}` | GET | Konto, Typ, Instrument, Zeitraum, Quelle, Gruppen und Buchungsdetails |
| `/api/v1/activities`, `/api/v1/activities/{id}/revisions` | POST | Manuelle Buchung oder Korrektur als versioniertes Ledgerereignis mit Idempotenz |
| `/api/v1/performance`, `/api/v1/allocation` | GET | Kennzahlen, Serien, Methodenrevision, Benchmark-Vergleich, Exposure-Gruppen |
| `/api/v1/income`, `/api/v1/dividend-events`, `/api/v1/costs` | GET | Brutto/Netto, Zeitraster, Ankündigungen, Gebühren, Steuern, Zinsen und separate Schätzwerte |
| `/api/v1/accounts`, `/api/v1/credit-facilities/{id}` | GET | Kontosalden und Kreditstatus je Vertrag, Ursprungsbuchungen, Sicherheitendetails |
| `/api/v1/credit-facilities/{id}/rules` | GET, POST | Regeln je Vertrag, neue befristete Version mit Prüfung auf Konflikte |
| `/api/v1/credit-facilities/{id}/stress` | POST | Szenarioberechnung auf einer Basisrevision, ohne Ledgeränderung |
| `/api/v1/imports` | POST, GET | Lokalen PDF-Batch oder explizit gewählten historischen Export als Multipart annehmen und Auftrag mit 202 zurückgeben; Läufe listen |
| `/api/v1/imports/{batchId}` | GET | Zustand, Dokument-/Zeilenfehler, Dubletten, Summen, Zielkonto und Vorschau |
| `/api/v1/imports/{batchId}/commit` | POST | Prüfversion und bestätigte Dokumente, atomare Buchung mit Idempotency-Key |
| `/api/v1/integrations/coinbase/sync` | POST | Lesenden Sync oder Backfill anstoßen, als 202 mit Lauf-ID quittieren |
| `/api/v1/integrations/coinbase/runs/{id}` | GET | Fortschritt, Datumsabdeckung, Abweichungen, Typverteilung und letzter Erfolg |
| `/api/v1/settings`, `/api/v1/data-status` | GET, PATCH / GET | UI-Präferenzen und Fachregeln mit Revision; getrennte lesende Übersicht für Datenquellen |

Schreiboperationen für Kontostammdaten und fachliche Regelsätze werden beim Spezifizieren des OpenAPI-Vertrags ergänzt. Sie teilen dieselben Validierungs- und Versionsregeln. Normalisierung, Risikorechnung und Vergleiche laufen einheitlich serverseitig.

### Gemeinsame Formate

- Geld als Dezimalstring und ISO-Währung, Mengen als Dezimalstrings mit Instrument-ID und Einheit. Prozentquoten als Dezimalstrings mit expliziter Einheitskonvention `ratio` oder `percentagePoints`. Zeitpunkte in ISO 8601 UTC, Bewertungstage als `YYYY-MM-DD` mit Bewertungszeitzone.
- Lesende Endpunkte akzeptieren `scope`, `asOf` oder `from`/`to`; die effektiven Grenzen kommen zurück. Sorten/Felder stehen auf einer Positivliste. Cursor-Paginierung mit stabiler Tie-breaker-ID und nachvollziehbarem Snapshot. Serien erhalten Granularität und maximale Punktzahl. Aggregation respektiert Datenlücken.
- Metadaten enthalten u. a. `valuationRevision`, `methodVersion`, `asOf`, `status`, `missingCount` und effektiven Scope. Einzelreihen nennen Quelle und `observedAt` oder verweisen auf eine maschinenlesbare Quellenauflistung. Unbekannte Werte bleiben null mit Grundcode, auch der MCP-Ausgabe.
- Fehler als `application/problem+json` mit stabilen Codes und Request-ID, ohne Brokerbelege oder Geheimnisse. 422 für nicht validierbare Buchung/Regel, 409 für konkurrierenden Import-Commit oder abweichende Wiederholung desselben Idempotency-Keys, 412 für veraltete Bearbeitungsrevision, 429/503 für vorübergehende Begrenzungen. Finanzantworten `Cache-Control: no-store`. TanStack Query kann während einer aktiven Sitzung im Speicher zwischenspeichern.

## Quellenadapter

**Flatex PDF.** Datei lokal empfangen und auf Typ und akzeptable Größe prüfen. Begrenzte lokale Extraktion ohne externe Konvertierung. Dokumenttypen und Layoutvarianten über synthetische, freigegebene Testbelege versionieren. Hash erkennt identische Dateien, Referenz und Buchungsfingerabdruck verhindern erneute Übernahme alternativer Exporte. Ähnliche gleichzeitige Trades gehen bei fehlender eindeutiger Referenz in eine Prüfliste. Vorschau erhält Positions- und Cash-Legs, Brutto, Netto, Gebühren, Steuern und Fundstellen. Unbekannte Formatvarianten und unlesbare Seiten werden mit Dokumentgrund ausgewiesen. Rohbelege in privaten Speicher, Speicherung und Aufbewahrung explizit konfigurieren. Die Parqet-Hilfe belegt die Referenzfunktion für Kauf, Verkauf und Dividende. Österreichische Varianten sind für den eigenen Parser separat nachzuweisen. [flatex PDF-Import bei Parqet](https://faq.parqet.com/de/articles/871917-flatex-pdf-import)

**Historische Parqet-Daten.** Nur vom Eigentümer freigegebene lokale Exportdateien verwenden. M0 belegt Format und eindeutige Feldzuordnung. Ein passender Adapter liefert Vorschau, Konfliktliste, Cutover-Datum und Saldenabgleich im vorhandenen Importvertrag. Keine Abhängigkeit von einer Parqet-Anmeldung oder automatischem Abruf. Nicht verfügbare oder unbekannte Formate führen zu einem klaren Prüfbefund. Die Exportaktion war im beobachteten Basistarif gesperrt.

**Coinbase.** Coinbase App Track APIs für Accounts und Transaktionen als Ausgangspunkt. Genaue Abdeckung von Advanced-Trade-Fills, Konvertierungen, Transfers, Rewards und historischen Zeiträumen mit dem eigenen Konto in M3 überprüfen. Private Zugriffsdaten ausschließlich serverseitig, minimaler Leseumfang. Statusänderungen durch Lookback-Fenster nachführen, Limits und Cursor respektieren. Ein Checkpoint gilt erst nach konsistenter Persistenz der Seite bzw. des Intervalls. Quell-ID pro Event eindeutig speichern, Überschneidungen zwischen Track und Fills fachlich abgleichen. Coinbase-Saldo je Asset als Kontrollgröße verwenden. Differenzen führen zu Befunden mit Ursachenhinweis. Bei nachgewiesenen Lücken ist ein lokaler CSV-Backfill als gezielter Fallback vorgesehen. [Coinbase Accounts](https://docs.cdp.coinbase.com/coinbase-app/track-apis/accounts) · [Coinbase Transactions](https://docs.cdp.coinbase.com/coinbase-app/track-apis/transactions)

**Marktdaten.** Adapter für Wertpapierkurse, Krypto und Fiat-FX. Vertrag über Instrument-/Notierungsidentität, Preiswährung, Zeit-/Handelskalender, native oder adjustierte Serie, Granularität, Backfill und Kursrevision. EUR-Notierung mit passendem Handelsplatz bevorzugen, sonst Handelspreis plus historische FX. EZB-Referenzkurse sind ein Kandidat für gedeckte Fiat-Paare und keine Intraday-Quelle. Vor einer produktiven Wahl Nutzungsrechte, Wiederverwendung, Lizenzen und Grenzfälle validieren. [EZB-Referenzkurse](https://www.ecb.europa.eu/stats/policy_and_exchange_rates/euro_reference_exchange_rates/html/index.en.html)

**OpenClaw Market Monitor.** Im Projektordner lag kein Code des bestehenden Monitors vor. Wiederverwendung bleibt eine Entscheidung nach Vertragsprüfung. Vorzugsweise liest ein Adapter dessen dokumentierte API oder Exporte. Ein Testuniversum aus EUR-ETF, Fremdwährungsaktie, ETC und Krypto prüft ID-Mapping, EUR-Historie, FX, Zeitstempel, Lücken, Aktualität und Nutzungsrechte. Bei funktionierender Teilabdeckung Monitor nur dafür nutzen. Ansonsten entsprechendes Quellmodul separat betreiben. OpenPortfolio speichert die zur Reproduktion verwendeten Marktdatensätze und führt keine doppelten Abrufe für denselben Feed ein.

- **M3 Endpunkte (implementiert):**
  - Benutzerdefinierte Ansichten: `GET/POST /api/v1/views`, `PUT/DELETE /api/v1/views/{id}` (adressierbar als `scope=view:<id>` auf allen Bewertungs-, Performance-, Allokations-, Ertrags- und Aktivitätsendpunkten).
  - Coinbase Read-Only Integration & Bestandsabgleich: `GET /api/v1/integrations/coinbase`, `POST /api/v1/integrations/coinbase/sync`, `POST /api/v1/integrations/coinbase/reconcile`, `POST /api/v1/integrations/coinbase/csv-import`.
  - Historische Parqet-Migrationsvorbereitung: `GET /api/v1/imports/migration/plan`, `PUT /api/v1/imports/migration/policies`.
- **M4 Endpunkte (implementiert, Detailvertrag in [m4-credit-and-stress-contracts.md](../contracts/m4-credit-and-stress-contracts.md)):**
  - Kreditrisiko, Sicherheiten & Historie (Read-Only): `GET /api/v1/credit/risk`, `GET /api/v1/credit/collateral`, `GET /api/v1/credit/history`.
  - Interaktive Stress- & Trade-Simulation (strikt Read-Only, unverbindlich, ohne Ledger-Änderung): `POST /api/v1/credit/stress`, `POST /api/v1/credit/simulate-trade`.
  - Regel-, Zins-, Meldungs- & Szenarioverwaltung: `GET/POST /api/v1/credit/lending-factors`, `GET/POST /api/v1/credit/rates`, `GET/POST /api/v1/credit/reported-snapshots`, `GET/POST /api/v1/credit/scenarios`, `DELETE /api/v1/credit/scenarios/{id}`.

## MCP-Endpunkt & optionale CK-MCP-Integration (M6)

Privater **Streamable-HTTP-Endpunkt `/mcp`** als integraler Bestandteil desselben OpenPortfolio-Go-Binarys und Single-Containers (kein zusätzlicher OpenPortfolio-Container). Direkte MCP-Anbindung sowie optionaler **CK-MCP-Adapter**, damit externe KI-Clients (z. B. ChatGPT, Gemini, OpenClaw) das Portfolio abfragen, abgleichen und nach entsprechender Autorisierung aktualisieren können. OpenPortfolio bleibt jederzeit vollständig unabhängig von externen KI-Diensten funktionsfähig.

- **Gemeinsamer deterministischer Kern:** UI, REST (`/api/v1/*`) und `/mcp` rufen exakt dieselben deterministischen Go-Domain-Services auf. Keine LLM-Rechenlogik, kein direkter Datenbankzugriff durch externe Agents.
- **Getrennte Lese- und Schreibberechtigungen:**
  - **Lesende Tools (`mcp:read`):** Portfolio-Bilanz (`get_portfolio_summary`), Positionen (`list_positions`, `get_position_detail`), Transaktionen/Ledger (`list_activities`), Performance (`get_performance`, TWR/IZF/Drawdown), Bestands- und Kontosaldenabgleich (`reconcile_balances`) sowie die in M4 vertraglich vorbereiteten Kredit- und Simulationstools (`portfolio_get_credit_risk` → `GET /api/v1/credit/risk`, `portfolio_get_collateral` → `GET /api/v1/credit/collateral`, `portfolio_stress_test` → `POST /api/v1/credit/stress`, `portfolio_simulate_trade` → `POST /api/v1/credit/simulate-trade`, `portfolio_get_credit_history` → `GET /api/v1/credit/history`).
  - **Schreibende Tools (`mcp:write`, separat autorisiert):** Importvorschau & atomare Übernahme (`preview_import`, `commit_import`), Erfassung fehlender Transaktionen (`record_transaction`), unveränderliche Korrekturbuchungen per Storno/Ersatz (`revise_transaction`), Coinbase-Sync-Trigger (`trigger_coinbase_sync`) und Marktdaten-Aktualisierung (`refresh_market_data`).
- **Sicherheits- und Integritätsregeln:**
  - Explizite Bestätigungspflicht für manuelle KI-initiierte Schreiboperationen (zweistufiges Vorschau-/Bestätigungs-Token); kontrollierte automatische Synchronisierungen nur über ausdrücklich autorisierte Jobs.
  - Durchgängige Idempotenz (`Idempotency-Key`), Dublettenerkennung und vollständiges Audit-Log für alle MCP-Schreibvorgänge.
  - Ausgaben sind kompakte, versionierte Strukturen mit `methodVersion`, `valuationRevision`, `asOf` und Datenqualität — **niemals** Originalbelege, Raw-Broker-Payloads oder Geheimnisse. [OpenClaw-MCP-Konfiguration](https://docs.openclaw.ai/tools/mcp)

- **M4.3a / M4.3a.1 / M4.3a.2 Admin Backup, Verify & Offline Restore Vertrag (Option C′ / Manifest 2.1):**
  - `POST /api/v1/admin/backups`: Server-Standard ist **strict** (`OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS` leer oder `true`; `api.Config.AllowIncompleteReceipts == false`). Fehlende Originalbelege liefern `422 MISSING_ORIGINAL_RECEIPT` (0 Staging/Bundles). Einziger erlaubter Query-Parameter ist `requireAllReceipts=true|false` (strenge Validierung: ungültige/doppelte/unbekannte Parameter → `422` **vor** `403`). Versucht HTTP, eine strikte Server-Policy per `?requireAllReceipts=false` abzuschwächen → **`403 BACKUP_POLICY_STRICT_ENFORCED`** (Vorrang vor fehlenden Originalbelegen, 0 Staging/Bundles). Nur bei ausdrücklichem Server-Opt-out (`OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS=false`) erzeugt der Standardaufruf ein transparent markiertes unvollständiges Manifest-2.1-Bundle (`bundleComplete: false`, `missingReceiptCount`, `missingReceiptDocuments`). Konfigurierte Backup-Wurzeln mit reservierten Namen/Präfixen im Target-Layout, Überschneidungen oder Symlink-/Junction-Vorfahren werden vor jeder Verzeichnisanlage mit `422` abgelehnt.
  - `POST /api/v1/admin/backups/verify`: `{"bundleId":"..."}` prüft ausschließlich über validierte Vorfahrenketten + `os.OpenRoot` (kein Traversal, keine Symlink-/Junction-Vorfahren) und Scratch-only-SQLite gegen **Manifest `2.1`** (`manifest.json` verpflichtend in `SHA256SUMS`, Hash-Prüfung vor JSON-Parsing, Bindung des verifizierten Scratch-DB-Hashes an `manifest.databaseSha256`, Bundle-Config-Secret-Revalidierung, Ablehnung von WAL-Header/Sidecars im Bundle). Ältere Formate `1.0`/`2.0` werden unverändert abgelehnt (`LEGACY_MANIFEST_V1_UNSUPPORTED` / `LEGACY_MANIFEST_V2_0_UNSUPPORTED`).
  - **CLI (`cmd/openportfolio`, `stdout` = reines JSON, `stderr` = `slog`/Diagnose; Flag-Parsing-Fehler oder falsche Positionsargument-Anzahl → Exit `2` über alle 5 Subkommandos, laufzeit-/pfad-/integritätsinvalide Werte → Exit `1`):**
    - `serve` (keine Positionsargumente; validiert Layout, `OPENPORTFOLIO_BACKUP_DIR`, `OPENPORTFOLIO_VERIFY_SCRATCH_DIR` und `OPENPORTFOLIO_CONFIG_FILES` vollständig vor Lock/Cleanup)
    - `backup` (keine Positionsargumente; dieselbe vollständige Vorabvalidierung vor Lock/Cleanup/Staging)
    - `verify-backup [--scratch-dir <dir>] <bundle>` (ohne `--scratch-dir`/`OPENPORTFOLIO_VERIFY_SCRATCH_DIR` wird Scratch im Bundle-Elternverzeichnis angelegt; für `:ro`-Mounts `--scratch-dir` angeben; explizite Scratch-Pfade innerhalb von `<bundle>` oder über Symlink-/Junction-Vorfahren werden vor Verzeichnisanlage fail-closed abgewiesen)
    - `restore [--dry-run] [--scratch-dir <dir>] [--confirm-plan <sha256>] [--allow-incomplete-bundle] [--allow-remove-target-receipts] [--allow-replace-target-receipts] [--allow-remove-target-config] [--allow-replace-target-config] [--repair-install-marker] <bundle> <target-db> [receipts-dir] [config-dir]` (`--dry-run` Exit `0` erlaubt / `3` blockiert mit `planDigest` / `1` Fehler; ohne `--scratch-dir` bevorzugt `PlanRestore` `os.TempDir()` bei ≥ 32 MiB frei mit Fallback auf das Bundle-Elternverzeichnis bei knappem `/tmp`)
    - `recover-restore [--legacy] [--repair-install-marker] [--db-file <name>] [--receipts-dir <name>] [--config-dir <name>] [--scratch-dir <dir>] <target-dir>` (`--repair-install-marker` lehnt Rotation eines bereits gültigen Markers mit `INSTALLATION_MARKER_ALREADY_VALID` ab; `--legacy` respektiert benutzerdefinierte Layout-Flags und bleibt zerstörungsfrei fail-closed).
