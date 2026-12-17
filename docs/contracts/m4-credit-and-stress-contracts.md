# M4-Vertrag: Kreditmodell, Beleihungswerte, Stresssimulation & MCP-Vorbereitung

Stand: 2026-12-14 · Meilenstein **M4** (`internal/credit`, Migration `0004_credit_collateral_and_stress.sql`, `/api/v1/credit/*`)

## 1. Grundsätze und Abgrenzung

- **Alleinige deterministische Berechnung im Go-Backend:** Sämtliche Beleihungswerte, Kreditrahmen, Sicherheitspuffer, Auslastungsquoten, Zinsprojektionen, kritischen Kursrückgänge sowie Stress- und Trade-Simulationen werden ausschließlich serverseitig mit `cockroachdb/apd/v3` (`Precision=34`, `RoundHalfUp`) berechnet. Das Frontend rechnet keine Finanzwerte selbst.
- **Kanonische Dezimalstrings:** Alle Geldbeträge (Skala 2), Stückzahlen (Skala 8) und Prozentquoten (Skala 2) werden verlustfrei als `TEXT` in `STRICT`-SQLite-Tabellen gespeichert und über REST serialisiert.
- **Keine erfundenen Flatex-Vertragsregeln (`IN-04`):** Nicht vertraglich bestätigte Beleihungsfaktoren und Zinssätze tragen ausdrücklich `ruleSource = "UNCONFIRMED_MODEL"`. Fehlende Kurse oder fehlende Beleihungsfaktoren werden niemals stillschweigend geschätzt, sondern explizit als `MISSING` gekennzeichnet und konservativ mit **`0.00` EUR** Beleihungswert angesetzt.
- **Dreischichtige Transparenz-Trennung:**
  1. **Berechnetes Modell (`calculatedModel`):** Deterministische Rechnung aus Ledger-Kreditsaldo, qualifizierten Flatex-Positionen, historisierten Beleihungsfaktoren und konfigurierter vertraglicher Kreditlinie (`effectiveCreditLine = min(contractCreditLimit, totalCollateralValue)`).
  2. **Von Flatex gemeldeter Betrag (`brokerReported`):** Separat erfasster externer Schnappschuss (z. B. aus Flatex-Oberfläche) inklusive ausgewiesener Abweichung (`deltaToCalculatedEur = reportedAvailableEur - calculatedAvailableEur`), offenen Orders/Reserven und sonstigen Einschränkungen.
  3. **Unverbindliche Stress- & Tradesimulation (`POST /api/v1/credit/stress`, `POST /api/v1/credit/simulate-trade`):** Garantiert rein lesend (`ReadDB()`), erzeugt niemals Buchungen, Bestands- oder Zustandsänderungen.
- **Strikte Coinbase-Isolation:** Coinbase-Wertpapiere/-Coins und Coinbase-EUR-Cash sind auf Domain-Ebene (`internal/credit/service.go`), Datenbank-Ebene (SQLite `CHECK`-Constraints & `BEFORE INSERT/UPDATE`-Trigger aus `0001_initial_m1_schema.sql`) sowie API-Ebene (`excludedPositions` mit stets `0.00` EUR Sicherheit) vollständig von Flatex-Kreditsicherheiten ausgeschlossen.
- **Keine Performance-Verzerrung:** Kreditziehungen (`CREDIT_DRAW`) und Rückzahlungen (`CREDIT_REPAY`) sind Finanzierungsvorgänge und verzerren die zeitgewichtete Portfoliorendite (`TWR`) nicht (`TWR = 0.00 %` bei reiner Kreditbewegung, verifiziert in `MC-04`).

## 2. Datenmodell (Migration `0004_credit_collateral_and_stress.sql`)

| Tabelle (`STRICT`) | Zweck & Integrität |
| --- | --- |
| `instrument_lending_factors` | Versionierte und zeitlich befristete Beleihungsfaktoren pro `instrument_id` und optionalem `venue` (`valid_from` bis optional `valid_to`, `lending_factor` `0.0000`–`1.0000`, `rule_source` ∈ `CONTRACT_CONFIRMED` / `USER_CONFIGURED` / `UNCONFIRMED_MODEL`). Bei Abfrage zum Stichtag `asOf` gilt: handelsplatzspezifische Regel vor allgemeiner Instrumentenregel (`venue = ''`); keine stille Standardannahme bei Lücken (`0.00` EUR). |
| `credit_facility_rates` | Historisierte Kreditzinssätze (`annual_rate_pct`, `valid_from`/`valid_to`, `rate_source` ∈ `CONTRACT_CONFIRMED` / `USER_CONFIGURED` / `UNCONFIRMED_MODEL`) für optionale Zinskostenprojektion auf Jahres- und Monatsbasis. |
| `credit_facility_external_snapshots` | Extern von Flatex gemeldete Verfügungsbeträge (`reported_available_eur`, `open_orders_reserved_eur`, `other_restrictions_eur`, `as_of`, `source_label`, `notes`) — strikt getrennt vom berechneten Modell. |
| `credit_stress_scenarios` | Gespeicherte Preset- und benutzerdefinierte Stressszenarien (`config_json`, `is_preset`) für reproduzierbare Szenariovergleiche. |

## 3. REST-Endpunkte (M4)

Alle Endpunkte liefern `Cache-Control: no-store` und Fehler als `application/problem+json`.

| Methode & Pfad | Beschreibung | Read/Write |
| --- | --- | --- |
| `GET /api/v1/credit/risk?asOf=YYYY-MM-DD` | Vollständiger Kreditrisikobericht mit 3-Schichten-Struktur (`calculatedModel`, `brokerReported`, `interestAndCosts`, `unconfirmedRuleNotices`, `limitingFactor`, `criticalDropPct`, `warnings`). | Read-Only |
| `GET /api/v1/credit/collateral?asOf=YYYY-MM-DD` | Positionsgenaue Flatex-Beleihungswerte (Kursstatus, Handelsplatz, gültiger Beleihungsfaktor inkl. Herkunft/Gültigkeitsdatum) sowie explizit ausgeschlossene Coinbase-Positionen (`excludedPositions`, `0.00` EUR Sicherheit). | Read-Only |
| `GET /api/v1/credit/history?from=YYYY-MM-DD&to=YYYY-MM-DD` | Zeitreihe über Marktwert, Beleihungswert (mit jeweils historisch gültigen Beleihungsfaktoren!), effektivem Rahmen, Kreditsaldo, verfügbarem Rahmen, Auslastung sowie gebuchten Kreditzinsen und -gebühren. | Read-Only |
| `POST /api/v1/credit/stress` | Rein lesende Stresssimulation: globaler Kursrückgang `0–70 %`, anlageklassenspezifische Rückgänge (`EQUITY`, `ETF`, `ETC`/Gold), individuelle Instrumenten-Overrides, globaler & einzelner Beleihungsabschlag, zusätzliche Kreditziehung/-rückzahlung (`creditDeltaEur`), Zinsänderung (`interestRateDeltaPct`). Berechnet verbleibenden Puffer, Unterdeckung (`shortfallEur`), Rest-Puffer bis Margin (`remainingCriticalDropPct`) und Zinswirkung. | **Strict Read-Only** |
| `POST /api/v1/credit/simulate-trade` | Rein lesende Kauf-/Verkaufssimulation (`BUY`/`SELL`) eines Flatex-Wertpapiers inkl. Gebühr (`feeEur`) und Finanzierungsquelle (`CREDIT` oder `CASH`) mit Vorher-/Nachher-Vergleich, Machbarkeitsflag (`feasible`) und Zinsänderung. Lehnt Coinbase-/Krypto-Instrumente als Flatex-Kreditsicherheit ab. | **Strict Read-Only** |
| `GET/POST /api/v1/credit/lending-factors` | Lesen und Anlegen versionierter/befristeter Beleihungsfaktoren (automatisches Schließen der Vorgängerversion ohne Überschreiben historischer Zeiträume). | Read / Config |
| `GET/POST /api/v1/credit/rates` | Lesen und Konfigurieren historisierter Kreditzinssätze. | Read / Config |
| `GET/POST /api/v1/credit/reported-snapshots` | Lesen und Erfassen extern von Flatex gemeldeter Verfügungsbeträge. | Read / Config |
| `GET/POST /api/v1/credit/scenarios`, `DELETE /api/v1/credit/scenarios/{id}` | Gespeicherte Stressszenarien verwalten (Presets gegen Löschung geschützt). | Read / Config |

## 4. Vorbereitung für MCP und CK MCP (Ziel-Mapping für M6, geplant)

In M4 erfolgt **bewusst noch keine MCP-Implementierung** (diese startet erst in M6 im selben Go-Binary unter `/mcp`). Die folgenden fünf rein lesenden M6-MCP-Tools rufen direkt die in M4 implementierten und getesteten deterministischen Domain-Services und REST-Verträge auf:

| Künftiges MCP-Tool (M6, `mcp:read`) | Zugrunde liegender M4-REST-/Domain-Vertrag | Kern-Eingaben | Kern-Ausgaben |
| --- | --- | --- | --- |
| `portfolio_get_credit_risk` | `GET /api/v1/credit/risk` (`credit.Service.GetCreditRisk`) | `asOf` (optional, Default aktuelles Datum) | `calculatedModel`, `brokerReported`, `interestAndCosts`, `unconfirmedRuleNotices`, `warnings`, `excludedCoinbaseTotalEur` |
| `portfolio_get_collateral` | `GET /api/v1/credit/collateral` (`credit.Service.GetCollateral`) | `asOf` (optional) | `eligiblePositions[]` (inkl. Kursstatus, Faktor, Gültigkeit, Beleihungswert), `excludedPositions[]` (Coinbase = `0.00` EUR), `totalCollateralValueEur` |
| `portfolio_stress_test` | `POST /api/v1/credit/stress` (`credit.Service.SimulateStress`) | `asOf`, `globalDropPct`, `assetClassDrops`, `instrumentDrops`, `globalLendingReductionPct`, `instrumentLendingFactorsPct`, `creditDeltaEur`, `interestRateDeltaPct` | `baseline`, `stressed` (inkl. `availableCreditEur`, `shortfallEur`, `remainingCriticalDropPct`, `projectedAnnualInterestEur`, `riskStatus`), `positions[]`, `nonBindingNotice` |
| `portfolio_simulate_trade` | `POST /api/v1/credit/simulate-trade` (`credit.Service.SimulateTrade`) | `asOf`, `instrumentId`, `side` (`BUY`/`SELL`), `grossAmountEur`, `feeEur`, `fundingSource` (`CREDIT`/`CASH`) | `feasible`, `before`, `after`, `collateralDeltaEur`, `creditBalanceDeltaEur`, `availableCreditDeltaEur`, `safetyBufferDeltaEur`, `annualInterestDeltaEur`, `excessCashProceedsEur`, `simulationOnly`, `nonBinding` |
| `portfolio_get_credit_history` | `GET /api/v1/credit/history` (`credit.Service.GetCreditHistory`) | `from`, `to` | `series[]` (Datum, Marktwert, Beleihungswert, effektiver Rahmen, Kreditsaldo, verfügbarer Rahmen, Auslastung), `totalBookedInterestEur`, `totalBookedFeesEur`, `interestAndFeeEvents[]` |

Alle fünf künftigen MCP-Tools geben ausschließlich kompakte, deterministische Strukturen mit Dezimalstrings und Metadaten zurück — niemals Originalbelege, Raw-Broker-Payloads oder Secrets — und besitzen keinerlei Schreibberechtigung auf das Ledger.

## 5. Golden Cases (`internal/credit/credit_test.go`)

| Case | Nachweis |
| --- | --- |
| `MC-01a` | Beleihungswert-begrenzter Kreditrahmen (`COLLATERAL_BOUND`): Seed-Referenz (`60.000,00 €` Beleihung < `70.000,00 €` Linie, `30.000,00 €` Schuld → `30.000,00 €` frei, `d* = 50,00 %`) sowie Testvektor `credit_test.go` (`39.000,00 €` Beleihung < `50.000,00 €` Linie, `20.000,00 €` Schuld + `1.000,00 €` Reserve → `18.000,00 €` frei, `d* = 46,15 %`, Meldung `17.500,00 €` → Delta `-500,00 €`). |
| `MC-01b` | Kreditlinien-begrenzter Kreditrahmen (`CONTRACT_LIMIT_BOUND`): `60.000,00 €` Beleihung > `50.000,00 €` Linie (`20.000,00 €` Schuld + `1.000,00 €` Reserve → effektiver Rahmen `50.000,00 €`, verfügbar `29.000,00 €`, Sicherheitspuffer `39.000,00 €`). |
| `MC-02` | Fehlender Kurs & fehlender Beleihungsfaktor (`MISSING`): konservative Bewertung mit `0,00 €` Beleihungswert, transparente Warnungen, keine stille Null-Schätzung. |
| `MC-03` | Historisierte Beleihungsfaktor-Änderung (`70 %` → `60 %` ab Stichtag) wird in `GetCreditHistory` exakt am jeweiligen Gültigkeitsdatum reflektiert. |
| `MC-04` | Kreditaufnahme (`CREDIT_DRAW`) und Rückzahlung (`CREDIT_REPAY`) erzeugen `0,00 %` TWR-Verzerrung. |
| `MC-05` | Kombinierter Kurs-, Beleihungs-, Ziehungs- und Zinsstress liefert exakte Unterdeckung (`shortfallEur`) und Zinsprojektion. |
| `MC-06` | Trade-Simulation (`BUY`/`SELL` über `CREDIT`/`CASH` inkl. Gebühr) rechnet deterministisch Vorher/Nachher und lässt DB-/Ledger-Zustand 100 % unverändert. |
| `MC-07` | Strikte Coinbase-Isolation: Krypto-Bestände und Coinbase-Cash erscheinen ausschließlich in `excludedPositions` mit `0,00 €` Sicherheit; Trade-Simulation mit Coinbase-Asset wird mit Fehler abgewiesen. |
