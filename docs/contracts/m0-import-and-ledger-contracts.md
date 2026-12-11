# M0 · Import-, Buchungs- und Rechenverträge

Stand: 2026-12-11 · Meilenstein M0 (synthetische Referenzspezifikation)

> **Wichtiger Hinweis zu ungeprüften Fremdformaten:** Weder reale österreichische Flatex-PDF-Vorlagen noch ein realer Parqet-CSV/JSON-Export liegen im Repository vor. Die untenstehenden Parser-Profile `flatex-at-synthetic-v1` und `parqet-synthetic-example-v0` sind ausdrücklich als **synthetische Referenzformate** für deterministische Entwicklung und Integrationstests gekennzeichnet (siehe [ADR-0005](../adr/ADR-0005-unverified-external-formats-and-synthetic-adapters.md)).

## 1. Gemeinsames Buchungsmodell & exakte Dezimalregeln

Alle Rechenoperationen im Backend verwenden `cockroachdb/apd/v3` mit explizitem Rundungs-`Context` (`Precision: 34`, `Rounding: apd.RoundHalfUp`) ohne binäre Gleitkomma-Zwischenschritte (`float32`/`float64` sind im Finanzkern verboten). Details stehen in [ADR-0002](../adr/ADR-0002-immutable-multi-leg-ledger-and-bigdecimal.md) und [ADR-0006](../adr/ADR-0006-sqlite-financial-integrity-wal-and-atomic-backup.md).

| Werttyp | DB-Typ (SQLite `STRICT`) | Kanonische Skala | Rundung | REST-Format |
| --- | --- | --- | --- | --- |
| Menge (`quantity`) | `TEXT` (kanonischer Dezimalstring) | bis 12 Stellen | keine Kürzung | Dezimalstring (z. B. `"10.000000000000"`) |
| Stückpreis (`unit_price`) | `TEXT` (kanonischer Dezimalstring) | 8 Stellen | `HALF_UP` | Dezimalstring |
| FX-Kurs (`fx_rate`) | `TEXT` (kanonischer Dezimalstring) | 10 Stellen | `HALF_UP` | Dezimalstring, Konvention explizit (`EUR_PER_QUOTE` oder `QUOTE_PER_EUR`) |
| Geldbetrag (`amount`) | `TEXT` (kanonischer Dezimalstring) | Skala 2 auf Abrechnung, 4 in Speicher | `HALF_UP` | Dezimalstring + ISO-4217-Währung |
| Rendite / Quote | `TEXT` (kanonischer Dezimalstring) | 8 Stellen | `HALF_UP` | Dezimalstring + Einheit (`ratio` / `percentagePoints`) |

### FX-Umrechnungskonvention (Abrechnung)
- Wird ein FX-Kurs als **Fremdwährung je 1 EUR** (`QUOTE_PER_EUR`, z. B. `1.1000 USD/EUR`) angegeben, gilt: `amountEur = amountForeign.divide(fxRate, 2, RoundingMode.HALF_UP)`.
- Wird ein FX-Kurs als **EUR je 1 Fremdwährungseinheit** (`EUR_PER_QUOTE`) angegeben, gilt: `amountEur = amountForeign.multiply(fxRate).setScale(2, RoundingMode.HALF_UP)`.
- Transaktions-FX verwendet immer den tatsächlich abgerechneten Belegkurs.

### Buchungsinvarianten je Ereignistyp

| EventType | Pflicht-Legs | Fachinvariante (Abrechnungswährung) |
| --- | --- | --- |
| `BUY` | `POSITION (+qty)`, `CASH (-net)`, optional `FEE (+fee)`, `TAX (+tax)` | `cash == -(grossInCashCcy + fees + taxes)` |
| `SELL` | `POSITION (-qty)`, `CASH (+net)`, optional `FEE (+fee)`, `TAX (+tax)` | `cash == +(grossInCashCcy - fees - taxes)` |
| `DIVIDEND` | `GROSS_INCOME (+gross)`, `CASH (+net)`, optional `TAX (+tax)`, `FEE (+fee)` | `cash == +(grossInCashCcy - taxes - fees)` |
| `DEPOSIT` / `WITHDRAWAL` | `CASH (+amount)` / `CASH (-amount)` | `amount > 0` |
| `FEE` / `TAX` / `INTEREST` | `CASH (-amount)`, `FEE`/`TAX`/`INTEREST` (`+amount`) | `cash == -cost` |
| `TAX_REFUND` | `CASH (+amount)`, `TAX (-amount)` | `cash == +refund` |
| `TRANSFER` | Partner-Events mit gemeinsamer `transfer_group_id` | Konsolidierter externer Cashflow = `0` |
| `CREDIT_DRAW` | `CASH (+amount)` auf Cash-Konto, `CASH (-amount)` auf `CREDIT_FACILITY` | Nettovermögensänderung = `0` |
| `CREDIT_REPAY` | `CASH (-amount)` auf Cash-Konto, `CASH (+amount)` auf `CREDIT_FACILITY` | Nettovermögensänderung = `0` |
| `REVERSAL` | Exakt negierte Legs des stornierten Originals | `reverses_event_id` verweist auf Original |

## 2. Kostenbasis-Vertrag (V1 Startvorschlag FIFO)

- **Methode:** FIFO (`FIFO_V1`) je `(depot_or_crypto_account_id, instrument_id)` über alle aktiven (`status = POSTED`) Ereignisse in deterministischer Ordnung `(trade_date ASC, created_at ASC, id ASC)`.
- **Kauf (`BUY`):** Erzeugt ein Lot mit `remaining_qty = quantity`, `total_cost_eur = gross_eur + acquisition_fees_eur`. Stückeinstand = `total_cost_eur / quantity` (Skala 8 `HALF_UP`).
- **Teilverkauf / Verkauf (`SELL`):** Verbraucht offene Lots streng in FIFO-Reihenfolge.
  - Anteilige Kostenbasis je verbrauchtem Lot: `consumed_cost = lot.total_cost * (consumed_qty / lot.initial_qty)` (Skala 4 `HALF_UP`; beim vollständigen Verbrauch eines Lots wird exakt der Restbetrag `lot.remaining_cost` ausgebucht, um Rundungsdrift zu verhindern).
  - Nettoerlös vor persönlicher Steuer: `net_proceeds = gross_eur - disposal_fees_eur`.
  - Realisiertes Ergebnis: `realized_pnl = net_proceeds - consumed_cost`.
- **Storno / Korrektur:** Löst einen deterministischen FIFO-Wiederaufbau für das betroffene `(account_id, instrument_id)`-Paar ab dem frühesten betroffenen Buchungstag aus.
- **Offene Produktentscheidung:** Prüfen, ob für AT-Depots zusätzlich das gleitende Durchschnittskostenverfahren als optionale Bewertungsmethode benötigt wird (steuerliche Berechnung bleibt außerhalb von V1).

## 3. Synthetisches Flatex-AT-PDF-Format (`flatex-at-synthetic-v1`)

> **Status:** `SYNTHETIC_REFERENCE_ONLY` — reale österreichische Flatex-Belege sind vor produktiver Aktivierung abzugleichen.

Der lokale PDF-Parser (gekapselt hinter `PdfTextExtractor` mit On-Demand `pdftotext -layout` im Container) erkennt strukturierte Textzeilen im synthetischen Referenzformat:
- Kopfzeile enthält `FLATEX-AT-SYNTHETIC-V1` sowie Belegtyp `WERTPAPIERABRECHNUNG KAUF`, `WERTPAPIERABRECHNUNG VERKAUF` oder `ERTRAGSMITTEILUNG DIVIDENDE`.
- Pflichtfelder für Kauf/Verkauf: `Belegnummer`, `Handelstag` (`YYYY-MM-DD`), `Valutatag` (`YYYY-MM-DD`), `ISIN`, `Bezeichnung`, `Menge`, `Kurs`, `Handelswaehrung`, optional `Devisenkurs` (`QUOTE_PER_EUR`), `Kurswert`, `Provision`, `Fremdspesen`, `Steuer`, `Endbetrag`, `Abrechnungswaehrung`.
- Pflichtfelder für Dividende: `Belegnummer`, `Ex-Tag`, `Zahltag`, `ISIN`, `Bezeichnung`, `Bestand`, `Ausschüttung je Stück`, `Bruttobetrag`, `Originalwaehrung`, optional `Devisenkurs` (`QUOTE_PER_EUR`), `Quellensteuer`, `KESt`, `Gebuehren`, `Endbetrag`, `Abrechnungswaehrung`.
- **Fehlerverhalten:**
  - Defekte/unlesbare Datei, kein gültiges PDF oder leere Textextraktion -> `PARSE_FAILED` (`PDF_UNREADABLE`).
  - Gültiges PDF ohne bekannte Formatkennung -> `UNSUPPORTED_FORMAT` (`UNKNOWN_FLATEX_LAYOUT`).
  - Rechnerische Abweichung zwischen Einzelkomponenten und `Endbetrag` -> `VALIDATION_FAILED` (`SETTLEMENT_MISMATCH`).

## 4. Synthetisches Beispielformat für historischen Parqet-Export (`parqet-synthetic-example-v0`)

> **Status:** `UNVERIFIED_SYNTHETIC_EXAMPLE` — das tatsächliche Parqet-Exportformat ist unbekannt und NICHT bestätigt!

Zweck in M0/M1: Vollständiger technischer Nachweis der historischen Import-Pipeline, des Cutover-Datums, der Überlappungsprüfung gegen Flatex-PDFs und der Saldenkontrolle — ohne ein reales Parqet-Format zu erfinden.

- Spaltenkopf der synthetischen Beispiel-CSV (Semikolon-getrennt, UTF-8):
  `format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency`
- Erste Datenzeile bzw. Feld `format_marker` muss `PARQET_SYNTHETIC_EXAMPLE_V0` sein. Jede andere CSV-Struktur liefert deterministisch `UNSUPPORTED_FORMAT` (`UNVERIFIED_PARQET_EXPORT_FORMAT`) mit Verweis auf den offenen Integrationsnachweis.
- **Cutover-Regel:** Wird ein optionales `cutoverDate` am Import-Batch angegeben, markiert die Vorschau Einträge nach dem Cutover-Datum (`trade_date > cutoverDate`) explizit als `CONFLICT_REVIEW` (`AFTER_CUTOVER_DATE`), damit Überlappungen mit der primären Folgequelle (z. B. Flatex-PDF) bewusst geprüft werden.

## 5. Maschinenlesbare Golden Cases

Alle verbindlichen Referenzfälle inklusive Eingaben, erwarteter Ledger-Legs, FIFO-Ergebnissen und Fehler-/Konfliktstatus liegen in [m0-golden-cases.json](m0-golden-cases.json) und werden in M1 direkt durch automatisierte Go-Tests verifiziert.
