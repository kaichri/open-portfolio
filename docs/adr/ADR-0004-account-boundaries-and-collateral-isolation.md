# ADR-0004: Kontogrenzen, Konsolidierung und Ausschluss von Coinbase aus Flatex-Sicherheiten

- **Status:** Angenommen (aktualisiert für SQLite-Constraints und -Trigger am 2026-12-11)
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

Flatex und Coinbase müssen sowohl getrennt als auch konsolidiert im Gesamtvermögen auswertbar sein. Gleichzeitig dürfen Coinbase-Bestände und Coinbase-Cash unter keinen Umständen als Sicherheiten für einen Flatex-Wertpapierkredit herangezogen werden.

## Entscheidung

1. **Explizite Konto-Metadaten:**
   - Jedes Konto (`accounts`) trägt `provider` (`FLATEX`, `COINBASE`, `MANUAL`), `account_type` (`DEPOT`, `CRYPTO`, `CASH`, `CREDIT_FACILITY`), `currency` und `collateral_eligible` (`INTEGER` 0/1, Standard `0`).
   - Portfolios gruppieren Konten über `portfolio_accounts` (n:m mit Gültigkeit). Gespeicherte Ansichten (`saved_views`) vereinigen Konto-IDs als Menge (Deduplizierung bei Überschneidungen).
2. **Mehrschichtige Durchsetzung der Sicherheiten-Isolation:**
   - **SQLite-Check-Constraints (`accounts`):** `CHECK (NOT (provider = 'COINBASE' AND collateral_eligible = 1))` sowie `CHECK (NOT (account_type IN ('CRYPTO', 'CREDIT_FACILITY') AND collateral_eligible = 1))`.
   - **SQLite-Trigger (`credit_facility_collateral_accounts`):** `BEFORE INSERT` und `BEFORE UPDATE` Trigger lehnen jede Zuordnung eines Kontos mit `provider <> 'FLATEX'`, `collateral_eligible <> 1` oder `account_type NOT IN ('DEPOT', 'CASH')` über `RAISE(ABORT, ...)` unmittelbar in der Datenbank ab.
   - **Anwendungslogik:** Zusätzlich prüft der Domain-Service dieselbe Invariante und liefert einen stabilen `application/problem+json`-Fehler (`422 Unprocessable Entity`).
   - **Gesamtvermögen vs. Sicherheiten:** Konsolidierte Vermögensabfragen summieren Flatex und Coinbase gemeinsam; Kredit- und Beleihungsabfragen filtern strikt auf die vertraglich zugeordneten Flatex-Sicherheitenkonten.

## Konsequenzen

- **Positiv:** Die fachliche Sicherheitsgrenze ist doppelt (Domain-Service + SQLite-Constraint/Trigger) abgesichert und durch automatisierte Tests bewiesen.
- **Negativ:** Keine.
