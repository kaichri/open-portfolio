# ADR-0003: Zweistufiger Importvertrag, Dublettenprüfung, Idempotenz und Nebenläufigkeit

- **Status:** Angenommen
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
   - **Ebene 1 — Dokument-Hash:** Identischer SHA-256-Hash eines bereits erfolgreich übernommenen Dokuments kennzeichnet das Dokument als `DUPLICATE_EXACT`.
   - **Ebene 2 — Exakte Quellenreferenz:** Übereinstimmung auf `(source_type, target_account_id, external_reference)` gegen ein aktives (`POSTED`) Ledger-Ereignis kennzeichnet das Item als `DUPLICATE_EXACT` und schützt zusätzlich per partiellem PostgreSQL-`UNIQUE`-Index.
   - **Ebene 3 — Semantischer Buchungsfingerabdruck:** Kanonischer SHA-256-Hash über `(target_account_id, event_type, trade_date, instrument_key, quantity, gross_amount, trade_currency, net_cash_amount, cash_currency)` erkennt quellenübergreifende Überlappungen (z. B. historischer Export vs. Flatex-PDF) sowie fehlende Referenzen. Treffer ohne identische Quellenreferenz erhalten den Status `CONFLICT_REVIEW` und werden erst nach expliziter Nutzerentscheidung (`SKIP_AS_DUPLICATE` oder `IMPORT_AS_DISTINCT`) übernommen.
3. **Atomare Übernahme und Schutz bei Parallelität:**
   - Der Commit läuft in einer einzelnen PostgreSQL-Transaktion.
   - Zuerst wird der `Idempotency-Key` geprüft bzw. unter einem Unique-Constraint (`scope_key, idempotency_key`) reserviert. Eine Wiederholung mit identischem Key und identischem Payload-Hash liefert das gespeicherte Ergebnis deterministisch zurück (keine erneute Buchung). Identischer Key mit abweichendem Payload-Hash liefert `409 Conflict` (`application/problem+json`).
   - Der `ImportBatch`-Datensatz wird mit `SELECT ... FOR UPDATE` gesperrt. Ist der Batch bereits `COMMITTED`, schlägt ein konkurrierender Commit mit anderem Idempotency-Key sofort mit `409 Conflict` (`BATCH_ALREADY_COMMITTED`) fehl. Stimmt `expectedVersion` nicht überein, erfolgt `412 Precondition Failed`.
   - Zusätzlich schützt der partielle Unique-Index `ux_ledger_events_active_source_ref` auf `ledger_events` selbst dann vor Doppelbuchungen, wenn zwei verschiedene Batches dieselbe externe Referenz parallel committen wollen (zweiter Commit scheitert atomar mit `409 Conflict` und Rollback).

## Konsequenzen

- **Positiv:** Vollständiger Schutz gegen Doppelklicks, Netzwerk-Retries, Wiederholungsimporte und Race Conditions — bewiesen durch nebenläufige PostgreSQL-Integrationstests.
- **Negativ:** Erfordert explizite Idempotency-Key-Verwaltung am Client (für UI- und API-Aufrufe klar spezifiziert).
