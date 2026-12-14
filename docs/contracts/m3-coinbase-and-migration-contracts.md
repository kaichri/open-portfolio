# M3 · Coinbase-Synchronisierung, Konsolidierung & Parqet-Migrationsverträge

Stand: 2026-12-14 · Status: Implementiert & synthetisch verifiziert (`m3-complete`)

## 1. Lesender Coinbase-Adapter & CSV-Fallback (`internal/coinbase/`)

- **Strikte Lesegrenze:** `ReadOnlyClient` enthält ausschließlich Leseoperationen (`FetchTransactions`, `FetchBalances`). `ReadOnlyHTTPClient` verwendet ausschließlich HTTP `GET` mit 15 s Timeout und verweigert Aufrufe deterministisch (`COINBASE_NOT_CONFIGURED`), solange keine lokalen Betreiber-Zugangsdaten konfiguriert sind. Keine Schreib-, Handels- oder Auszahlungsberechtigungen.
- **Unterstützte Vorgangsarten (exakte `cockroachdb/apd/v3`-Dezimalarithmetik, 8 Nachkommastellen für Krypto):**
  - `BUY` & `RECURRING_BUY` (Sparplan, `subtype="RECURRING_BUY"`): Positiver `POSITION`-Leg + `FEE`-Leg + negativer `CASH`-Leg; FIFO-Anschaffungskosten inkl. Kaufgebühren.
  - `SELL`: Negativer `POSITION`-Leg + `FEE`-Leg + positiver `CASH`-Leg; chronologischer FIFO-Lot-Verbrauch mit realisiertem PnL.
  - `CRYPTO_SWAP` (`Convert` / `Swap`): Genau 1 negativer Abgangs-`POSITION`-Leg (Asset A → FIFO-Verbrauch & realisierter PnL zum EUR-Tageswert minus Swap-Gebühr) + 1 positiver Zugangs-`POSITION`-Leg (Asset B → neuer FIFO-Lot zum Netto-EUR-Gegenwert) + `FEE`-Leg. **Kein externer Cashflow → keine künstliche TWR-/XIRR-/Nettovermögens-Verzerrung.**
  - `STAKING_REWARD` (`DIVIDEND` mit `subtype="STAKING_REWARD"`): `GROSS_INCOME`-Leg + positiver `POSITION`-Leg (Krypto-Zufluss zum EUR-Tageswert); eröffnet einen neuen FIFO-Lot und erscheint im Ertragsbericht (`GET /api/v1/income`) ohne Verfälschung der EUR-Cash-Salden.
  - `DEPOSIT`, `WITHDRAWAL`, `TRANSFER_IN`, `TRANSFER_OUT`: Interne Transfers zwischen eigenen Konten (z. B. Flatex Cash → Coinbase EUR Cash) teilen eine `transfer_group_id` und neutralisieren sich im konsolidierten Scope exakt (`TWR = 0,00 %`).
- **Idempotenz & Inkrementeller Cursor:**
  - Doppelte Übernahmen werden über `(primary_account_id, external_reference)` und quellenübergreifenden `semantic_fingerprint` (insbesondere zwischen `COINBASE_API` und `COINBASE_CSV`) zuverlässig verhindert.
  - **Watermark-Schutz für offene Transfers:** Der inkrementelle Sync-Cursor (`cursor_to`) wird niemals über einen noch offenen `PENDING`-Transfer hinaus vorgeschoben, sodass ein späterer Statuswechsel `PENDING → COMPLETED` beim nächsten inkrementellen Lauf garantiert gebucht und in `pending_external_transfers` als `SETTLED` markiert wird.
- **CSV-Fallback (`ParseCoinbaseCSV`):** Unterstützt Standard-Coinbase-CSV-Exporte (mit optionalen Kopfzeilen, `,` oder `;`, UTF-8-BOM) inkl. `Buy`, `Advance Trade Buy`, `Recurring Buy`, `Sell`, `Convert`, `Staking Income`/`Rewards Income`, `Deposit`, `Withdrawal`, `Receive` und `Send`.

## 2. Bestandsabgleich pro Asset (`balance_reconciliation_snapshots`)

- Vergleicht pro Asset (`BTC`, `ETH`, `SOL`, …, `EUR`) den exakten SQLite-Ledger-Bestand (summiert in `apd/v3`, niemals SQLite `SUM()`) gegen den extern gemeldeten Coinbase-Bestand unter Berücksichtigung aktiver `pending_external_transfers`:
  - **`MATCHED`:** `external == ledger` und `pending == 0`.
  - **`PENDING_TRANSFER`:** `(external - ledger) == pending` (Differenz vollständig durch offene Transfers erklärt).
  - **`DISCREPANCY`:** Ungeklärte Abweichung mit exakt ausgewiesenem `delta_quantity`.

## 3. Getrennte, konsolidierte & benutzerdefinierte Portfolioansichten

- System-Scopes: `all` (konsolidiert), `flatex`, `coinbase`.
- Benutzerdefinierte gespeicherte Ansichten (`saved_views` / `saved_view_accounts`): CRUD unter `/api/v1/views`, adressierbar als `scope=view:<id>` auf allen Bewertungs-, Performance-, Allokations-, Ertrags- und Aktivitätsendpunkten. Kontolisten werden strikt dedupliziert.
- **Flatex-Kreditsicherheiten-Isolation:** Unverändert doppelt geschützt durch Domain-Logik und SQLite-Trigger (`chk_coinbase_never_collateral`, `trg_enforce_flatex_collateral_only_insert/update`). Enthält eine benutzerdefinierte Ansicht kein Flatex-Kreditkonto, meldet `credit.creditIncluded = false`; enthält sie Flatex + Coinbase, gehen ausschließlich vertraglich qualifizierte Flatex-Konten in die Beleihung ein.

## 4. Historische Parqet-Datenmigration & Cutover-Strategie (`IN-02`)

- **Offener Nachweis `IN-02` bleibt transparent:** Das reale Parqet-Exportformat ist im Basistarif weiterhin **unverifiziert** (`parqetFormatVerified = false`). Unbekannte CSV-Dateien werden deterministisch mit `UNVERIFIED_PARQET_EXPORT_FORMAT` abgewiesen.
- **Cutover-Policies (`source_cutover_policies`):** Pro Primärquelle (`PARQET_TO_FLATEX`, `PARQET_TO_COINBASE`) konfigurierbar über `GET /api/v1/imports/migration/plan` und `PUT /api/v1/imports/migration/policies`. Bei Parqet-Importvorschauen wird die hinterlegte Cutover-Grenze automatisch angewendet: Buchungen nach dem Cutover-Datum sowie semantische Treffer gegen bereits gebuchte Flatex- oder Coinbase-Vorgänge werden zwingend als `CONFLICT_REVIEW` gestoppt.
