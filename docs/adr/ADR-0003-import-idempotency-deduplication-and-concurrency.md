# ADR-0003: Zweistufiger Importvertrag, Dublettenprüfung, Idempotenz und Nebenläufigkeit

- **Status:** Angenommen (aktualisiert auf SQLite WAL + `BEGIN IMMEDIATE` am 2026-12-11)
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

Importe aus Flatex-PDFs und späteren historischen Exporten müssen wiederholbar, prüfbar und gegen Doppelklicks, Retries sowie parallele Commit-Anfragen geschützt sein. Überlappende Dateien oder Mehrfachimporte dürfen niemals doppelte Ledger-Buchungen erzeugen.

## Entscheidung

1. **Zweistufiges Protokoll (Preview -> Atomic Commit):**
   - `POST /api/v1/imports` nimmt eine oder mehrere Dateien entgegen, validiert Dateigröße und Typ, berechnet SHA-256-Hashes, parst lokal über den gewählten Quelladapter und erzeugt einen `ImportBatch` mit `ImportItem`-Vorschauzeilen (`READY`, `DUPLICATE_EXACT`, `CONFLICT_REVIEW`, `UNSUPPORTED_FORMAT`, `PARSE_FAILED`, `VALIDATION_FAILED`). Das Ledger wird dabei **nicht** verändert.
   - `GET /api/v1/imports/{batchId}` liefert den vollständigen Prüfstatus inkl. erkannter Dubletten, Konflikte, Summen, Zielkonto, `version` und Fundstellen.
   - `POST /api/v1/imports/{batchId}/commit` erfordert `Idempotency-Key` (Header) sowie `expectedVersion` (Optimistic Concurrency Check) und optionale Konfliktentscheidungen.
2. **Dreistufige Dubletten- und Konflikterkennung:**
   - **Ebene 1 — Dokument-Hash:** Identischer SHA-256-Hash eines bereits erfolgreich übernommenen Dokuments kennzeichnet den Eintrag als `DUPLICATE_EXACT`.
   - **Ebene 2 — Exakte Quellenreferenz:** Übereinstimmung auf `(source_type, target_account_id, external_reference)` gegen ein aktives (`POSTED`) Ledger-Ereignis kennzeichnet das Item als `DUPLICATE_EXACT` und wird zusätzlich durch einen partiellen SQLite-`UNIQUE`-Index abgesichert.
   - **Ebene 3 — Semantischer Buchungsfingerabdruck:** Kanonischer SHA-256-Hash über `(target_account_id, event_type, trade_date, instrument_key, quantity, gross_amount, trade_currency, net_cash_amount, cash_currency)` erkennt quellenübergreifende Überlappungen (z. B. historischer Export vs. Flatex-PDF) sowie fehlende Referenzen. Treffer ohne identische Quellenreferenz erhalten `CONFLICT_REVIEW` und verlangen vor Commit eine explizite Entscheidung (`SKIP_AS_DUPLICATE` oder `IMPORT_AS_DISTINCT`).
3. **Atomare Übernahme und Nebenläufigkeitsschutz in SQLite:**
   - Alle Schreibvorgänge nutzen einen dedizierten Single-Writer-Verbindungspool (`MaxOpenConns(1)`) mit expliziter **`BEGIN IMMEDIATE`**-Transaktion und kontrollierter Retry-Strategie bei transientem `SQLITE_BUSY` / `SQLITE_LOCKED`.
   - Innerhalb derselben atomaren Transaktion:
     1. Prüfung/Reservierung des `Idempotency-Key` in `idempotency_keys(scope_key, idempotency_key)`. Identischer Key + identischer Request-Hash → deterministische Wiedergabe der gespeicherten Antwort ohne erneute Buchung. Identischer Key + abweichender Request-Hash → `409 Conflict` (`application/problem+json`).
     2. Prüfung von `import_batches.status` und `version`: Bereits `COMMITTED` → `409 Conflict` (`BATCH_ALREADY_COMMITTED`); veraltete Version → `412 Precondition Failed`.
     3. Einfügen der `ledger_events`/`ledger_legs`, Aktualisieren von `import_items`/`import_batches` und deterministischer FIFO-Rebuild für betroffene `(account_id, instrument_id)`-Paare.
     4. Der partielle Unique-Index `ux_ledger_events_active_source_ref` verhindert auch batchübergreifend jede doppelte Buchung derselben externen Referenz (atomarer Rollback + `409 Conflict`).

## Konsequenzen

- **Positiv:** Vollständiger Schutz gegen Doppelklicks, Retries, Wiederholungsimporte und konkurrierende Commit-Threads — bewiesen durch parallele Go-Race- und Integrationstests gegen echtes SQLite.
- **Negativ:** Schreibzugriffe sind bewusst serialisiert — bei einer Single-User-Anwendung kein Engpass, aber maximal vorhersagbar und frei von Deadlocks.
