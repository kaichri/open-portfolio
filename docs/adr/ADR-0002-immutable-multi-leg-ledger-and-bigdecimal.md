# ADR-0002: Unveränderliches Multi-Leg-Ledger, exakte Dezimalarithmetik und Korrekturmodell

- **Status:** Angenommen (aktualisiert auf Go + `cockroachdb/apd/v3` + SQLite am 2026-12-11)
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

Das Domänenmodell verlangt, dass das Ledger die alleinige Quelle für Bestand, Cash, Verbindlichkeiten und Kosten ist, alle Finanzberechnungen im Backend ohne binäre Gleitkommazahlen mit expliziter Skala/Rundung erfolgen und Korrekturen über Storno/Ersatz nachvollziehbar bleiben.

## Entscheidung

1. **Append-only `LedgerEvent` + typisierte `LedgerLeg`-Zeilen:**
   - Ein gebuchtes `LedgerEvent` wird niemals in-place überschrieben oder gelöscht.
   - Jeder Vorgang besitzt eine stabile `id`, `event_type`, `trade_date`, `booking_date`, `value_date`, `status` (`POSTED`, `REVERSED`), `revision_number`, `correction_group_id`, optionale `reverses_event_id`, `transfer_group_id`, `primary_account_id`, `source_type`, `external_reference` und `semantic_fingerprint`.
   - Jedes `LedgerEvent` enthält mindestens ein `LedgerLeg` mit expliziter Rolle (`leg_role`):
     - `POSITION`: Bestandsveränderung auf einem `DEPOT`- oder `CRYPTO`-Konto (`quantity` mit Vorzeichen, `unit_price`, `currency`, `amount`).
     - `CASH`: Effektive Geldbewegung auf einem `CASH`- oder `CREDIT_FACILITY`-Konto (Netto-Abrechnungsbetrag mit Vorzeichen; einzige Rolle, die Kontosalden verändert).
     - `GROSS_INCOME`: Ausgewiesener Bruttoertrag (z. B. Bruttodividende, Bruttozinsen) in Abrechnungswährung plus Originalbetrag/Währung/FX.
     - `FEE`: Ausgewiesene Gebührenkomponente (positiver Kostenbetrag; beeinflusst Einstand/Erlös, verändert Cash nicht doppelt).
     - `TAX`: Ausgewiesene Steuerkomponente (positiver Steuerbetrag, z. B. Quellensteuer/KESt; verändert Cash nicht doppelt).
     - `INTEREST`: Ausgewiesener Zinsaufwand bzw. -ertrag.
2. **Buchungsinvarianten (serverseitig vor Commit erzwungen):**
   - `BUY`: `cash == -(grossInCashCcy + fees + taxes)`.
   - `SELL`: `cash == +(grossInCashCcy - fees - taxes)`.
   - `DIVIDEND`: `cash == +(grossIncomeInCashCcy - taxes - fees)`.
   - `CREDIT_DRAW` / `CREDIT_REPAY`: Zweiseitig zwischen `CASH` und `CREDIT_FACILITY`, Nettovermögensänderung = `0`.
   - `TRANSFER`: Partnerereignisse über `transfer_group_id`; liegen beide Konten im Scope, saldiert der externe Cashflow auf `0`.
3. **Korrekturen (Storno & Ersatz):**
   - Eine Korrektur auf ein bestehendes `LedgerEvent` erzeugt atomar ein `REVERSAL`-Ereignis mit exakt negierten Legs (`reverses_event_id = original.id`), markiert das Original als `REVERSED` und legt bei Ersatzkorrektur ein neues Ereignis (`revision_number + 1`, gleiche `correction_group_id`) an.
   - Kontosalden und Bestände sind sowohl über die Summe aller Buchungen (inklusive Storno-Legs) als auch über alle nicht-stornierten aktiven Ereignisse identisch und jederzeit deterministisch reproduzierbar.
4. **Exakte Dezimalarithmetik (`cockroachdb/apd/v3`) und verlustfreie Speicherung:**
   - Sämtliche Backend-Berechnungen nutzen `cockroachdb/apd/v3` mit explizitem `apd.Context` (Präzision 34 Stellen, `apd.RoundHalfUp`, explizite Fehlerprüfung auf `Overflow`/`InvalidOperation`, keinerlei `float64`/`float32` im Finanzkern).
   - Kanonische Speicherung als normalisierter Dezimal-`TEXT` in SQLite `STRICT`-Tabellen: Mengen mit bis zu 12 Nachkommastellen, Geldbeträge mit fester Skala 4 (Abrechnungssummen Skala 2 `HALF_UP`), Stückpreise Skala 8, FX-Kurse Skala 10.
   - Keine lexikografische Sortierung numerischer Werte in SQL; numerische Sortierungen erfolgen über typisierte Dezimalvergleiche in Go (und ab M2 bei Bedarf mit numerischen Hilfsspalten ausschließlich für grobe Vorsortierung, niemals als Quelle für Beträge).
   - REST-API und MCP liefern alle Zahlenwerte als Dezimalstrings (keine JSON-Gleitkommazahlen).
5. **Kostenbasis (V1-Startvorschlag FIFO):**
   - FIFO-Lots (`FIFO_V1`) werden deterministisch aus den aktiven Ledger-Ereignissen (sortiert nach `trade_date`, `created_at`, `id`) je `(account_id, instrument_id)` berechnet und transaktional in `cost_basis_lots` / `realized_pnl_entries` materialisiert. Erwerbsgebühren erhöhen den Einstand; Veräußerungsgebühren mindern den Nettoerlös.
   - Storno/Ersatz löst innerhalb derselben Transaktion einen deterministischen Wiederaufbau für das betroffene `(account_id, instrument_id)`-Paar aus.

## Konsequenzen

- **Positiv:** Keine Doppelzählung von Gebühren/Steuern, 100 % nachvollziehbare Revisionsspur, verlustfreie Dezimalpräzision von Parser über SQLite bis zur REST-/MCP-Antwort.
- **Negativ:** Finanzaggregationen laufen in Go statt via SQL-`SUM()`; bei Single-User-Beständen (20.000+ Buchungen) liegt die Laufzeit im unteren Millisekundenbereich.
