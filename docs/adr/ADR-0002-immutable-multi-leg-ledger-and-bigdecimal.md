# ADR-0002: Unveränderliches Multi-Leg-Ledger, BigDecimal-Arithmetik und Korrekturmodell

- **Status:** Angenommen
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

Das Domänenmodell verlangt, dass das Ledger die alleinige Quelle für Bestand, Cash, Verbindlichkeiten und Kosten ist, alle Finanzberechnungen im Backend `BigDecimal` mit expliziter Skala/Rundung verwenden und Korrekturen über Storno/Ersatz nachvollziehbar bleiben. In einer Multi-Asset-/Multi-Währungs-Domäne reicht eine naive Einzelspalte pro Buchung nicht aus, während eine unklare Vermischung von Brutto-, Gebühren-, Steuer- und Netto-Cash-Legs zu Doppelzählungen führen würde.

## Entscheidung

1. **Append-only `LedgerEvent` + typisierte `LedgerLeg`-Zeilen:**
   - Ein gebuchtes `LedgerEvent` wird niemals in-place überschrieben oder gelöscht.
   - Jeder Vorgang besitzt eine stabile `id`, `event_type`, `trade_date`, `booking_date`, `value_date`, `status` (`POSTED`, `REVERSED`), `revision_number`, `correction_group_id`, optionale `reverses_event_id`, `transfer_group_id`, `source_type`, `external_reference` und `semantic_fingerprint`.
   - Jedes `LedgerEvent` enthält mindestens ein `LedgerLeg` mit expliziter Rolle (`leg_role`):
     - `POSITION`: Bestandsveränderung auf einem `DEPOT`- oder `CRYPTO`-Konto (`quantity` mit Vorzeichen, `unit_price`, `currency`, `gross_amount`).
     - `CASH`: Effektive Geldbewegung auf einem `CASH`- oder `CREDIT_FACILITY`-Konto (Netto-Abrechnungsbetrag mit Vorzeichen; einzige Rolle, die Kontosalden verändert).
     - `GROSS_INCOME`: Ausgewiesener Bruttoertrag (z. B. Bruttodividende, Bruttozinsen) in Originalwährung.
     - `FEE`: Ausgewiesene Gebührenkomponente (positiver Kostenbetrag; dient der Kostenüberleitung und Einstandsberechnung, verändert Cash nicht ein zweites Mal).
     - `TAX`: Ausgewiesene Steuerkomponente (positiver Steuerbetrag, z. B. Quellsteuer/KESt; verändert Cash nicht ein zweites Mal).
     - `INTEREST`: Ausgewiesener Zinsaufwand bzw. -ertrag.
2. **Buchungsinvarianten (serverseitig vor Commit erzwungen):**
   - `BUY`: `cash_leg == -(gross_in_cash_ccy + fees_in_cash_ccy + taxes_in_cash_ccy)` innerhalb einer dokumentierten Cent-Rundungstoleranz von `0.00` (bei Fremdwährung mit expliziter Transaktions-FX-Umrechnung auf Skala 2 `HALF_UP`, Toleranz nur bei explizit ausgewiesener Rundungsdifferenz als eigenes Feld — in M1 strikt exakt `0.00` gegen den abgerechneten FX-Betrag).
   - `SELL`: `cash_leg == +(gross_in_cash_ccy - fees_in_cash_ccy - taxes_in_cash_ccy)`.
   - `DIVIDEND`: `cash_leg == +(gross_income_in_cash_ccy - taxes_in_cash_ccy - fees_in_cash_ccy)`.
   - `CREDIT_DRAW` / `CREDIT_REPAY`: Zweiseitig zwischen `CASH` und `CREDIT_FACILITY`, Summe der Nettovermögensänderung = `0`.
   - `TRANSFER`: Partnerereignisse über `transfer_group_id`; liegen beide Konten im Scope, saldiert der externe Cashflow auf `0`.
3. **Korrekturen (Storno & Ersatz):**
   - Eine Korrektur auf ein bestehendes `LedgerEvent` erzeugt atomar ein `REVERSAL`-Ereignis mit exakt negierten Legs (`reverses_event_id = original.id`), markiert das Original als `REVERSED` und legt bei Ersatzkorrektur ein neues Ereignis (`revision_number + 1`, gleiche `correction_group_id`) an.
   - Kontosalden und Bestände sind sowohl über die Summe aller Buchungen (inklusive Storno-Legs) als auch über alle nicht-stornierten aktiven Ereignisse identisch und jederzeit deterministisch reproduzierbar.
4. **Explizite `BigDecimal`-Skalen und Rundungsregeln:**
   - Datenbankspalten: Mengen `NUMERIC(28, 12)`, Geldbeträge `NUMERIC(20, 4)`, Stückpreise `NUMERIC(20, 8)`, FX-Kurse `NUMERIC(20, 10)`.
   - Geldbeträge in Abrechnungen/EUR-Auswertung: Skala 2 (`HALF_UP`) am Abrechnungsergebnis, Zwischenberechnungen mit mindestens Skala 8–10 (`HALF_UP`), Krypto-Mengen bis zu 12 Nachkommastellen ohne vorzeitiges Abschneiden.
   - REST-API liefert alle Zahlenwerte als Dezimalstrings (keine JSON-Gleitkommazahlen).
5. **Kostenbasis (V1-Startvorschlag FIFO):**
   - FIFO-Lots werden deterministisch aus den effektiven aktiven Ledger-Ereignissen (sortiert nach `trade_date`, `created_at`, `id`) je `(account_id, instrument_id)` berechnet. Erwerbsgebühren erhöhen den Einstand; Veräußerungsgebühren mindern den Nettoerlös.
   - Die endgültige Produktentscheidung FIFO vs. gleitender Durchschnitt (wie in Österreich steuerlich üblich) bleibt als offener Entscheid in `HANDOFF.md` markiert; steuerliche Bewertung liegt außerhalb von V1.

## Konsequenzen

- **Positiv:** Keine Doppelzählung von Gebühren/Steuern, 100 % nachvollziehbare Revisionsspur, vollständige `BigDecimal`-Genauigkeit bis in die Datenbank und REST-Verträge.
- **Negativ:** Etwas mehr Tabellenstruktur als bei flachen Transaktionen; durch klare Service-Fassaden bleibt der Zugriff einfach.
