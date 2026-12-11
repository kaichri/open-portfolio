# ADR-0004: Kontogrenzen, Konsolidierung und Ausschluss von Coinbase aus Flatex-Sicherheiten

- **Status:** Angenommen
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

Flatex und Coinbase müssen sowohl getrennt als auch konsolidiert im Gesamtvermögen auswertbar sein. Gleichzeitig dürfen Coinbase-Bestände und Coinbase-Cash unter keinen Umständen als Sicherheiten für einen Flatex-Wertpapierkredit herangezogen werden.

## Entscheidung

1. **Explizite Konto-Metadaten:**
   - Jedes Konto (`accounts`) trägt `provider` (`FLATEX`, `COINBASE`, `MANUAL`), `account_type` (`DEPOT`, `CRYPTO`, `CASH`, `CREDIT_FACILITY`), `currency` und `collateral_eligible` (`BOOLEAN`, Standard `false`).
   - Portfolios gruppieren Konten über `portfolio_accounts` (n:m mit Gültigkeit). Gespeicherte Ansichten (`saved_views`) vereinigen Konto-IDs als Menge (Deduplizierung bei Überschneidungen).
2. **Mehrschichtige Durchsetzung der Sicherheiten-Isolation:**
   - **Datenbank-Check-Constraint (`accounts`):** `CHECK (NOT (provider = 'COINBASE' AND collateral_eligible = TRUE))` sowie `CHECK (NOT (account_type IN ('CRYPTO', 'CREDIT_FACILITY') AND collateral_eligible = TRUE))`.
   - **Kreditvertrag-Zuordnung (`credit_facility_collateral_accounts`):** Nur Konten mit `collateral_eligible = TRUE` und demselben Anbieter (`FLATEX`) dürfen einer Flatex-`CreditFacility` zugeordnet werden. Dies wird sowohl im Domain-Service als auch per PostgreSQL-Trigger erzwungen.
   - **Gesamtvermögen vs. Sicherheiten:** Konsolidierte Vermögensabfragen summieren Flatex und Coinbase gemeinsam; Kredit- und Beleihungsabfragen filtern strikt auf die vertraglich zugeordneten Flatex-Sicherheitenkonten.

## Konsequenzen

- **Positiv:** Die fachliche Sicherheitsgrenze ist nicht nur Konvention, sondern technisch durch Datenbank-Constraints und Integrationstests abgesichert.
- **Negativ:** Keine; spätere weitere Broker können bei Bedarf gezielt über eigene Vertragsregeln freigegeben werden.
