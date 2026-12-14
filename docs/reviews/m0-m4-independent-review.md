# OpenPortfolio – Unabhängiger M0–M4 Architecture, Security & Financial Integrity Review

| | |
|---|---|
| **Referenz** | Git-Tag `m4-complete`, Commit `97da8e2` |
| **Datum** | 2026-12-14 |
| **Umfang** | M0–M4 (Ledger, Bewertung/Performance, Coinbase/CSV, Importe/Parqet-Cutover, Kredit/Beleihung/Stress, Backup/Restore, REST-API, Docker/PWA, Reproduzierbarkeit) |
| **Methode** | Vollständige Codeprüfung, Abgleich mit AGENTS.md, HANDOFF.md, ADRs 0001–0006, Verträgen und Golden Cases; unabhängige Referenzrechnungen als isolierte Go-Tests in einer temporären `git archive`-Kopie (nicht im Repository, nach Ausführung entfernt) |
| **Arbeitsweise** | Ausschließlich Review. Keine Änderungen am produktiven Quellcode, keine Refactorings, keine Commits, kein Push, keine produktiven Finanzdaten, keine externen Systeme oder NAS-Aktionen. Einzige Repository-Änderung ist dieser Bericht. |
| **Architekturentscheidung** | Go-Monolith + SQLite + eingebettetes React wird als gegeben behandelt und nicht neu diskutiert. |

---

## 1. Executive Summary

Die Grundarchitektur ist tragfähig und an vielen Stellen mit erkennbarer Sorgfalt umgesetzt: exakte Dezimalarithmetik (`apd/v3`) im Ledger-Kern, unveränderliche Mehrbeinen-Buchungen mit Storno+Ersatz, serialisierte Schreibtransaktionen mit `BEGIN IMMEDIATE` und verifizierten PRAGMAs, versionsgebundene SQL-Migrationen mit Checksummenprüfung, strikte Coinbase-Isolation von Flatex-Sicherheiten auf Domain- und DB-Ebene (CHECK/Trigger), gehärteter Non-Root-Container sowie statisch-only PWA-Caching ohne Finanzdaten.

Trotzdem ist der Stand **nicht produktionsreif**. Die Prüfung hat **vier kritische und dreizehn hohe Befunde** bestätigt, überwiegend deterministisch durch ausführbare Tests reproduziert:

1. **Historische Bewertung ist nach Verkäufen falsch** – `EvaluatePositions` kombiniert den Bestand zum Stichtag mit dem *aktuellen* FIFO-Bestand und *aktuellem* realisierten PnL. Zukünftige Verkäufe fließen rückwirkend in vergangene Bewertungen ein (C-01).
2. **Geldentstehung durch halben Transfer-Storno** – das Stornieren nur eines Beins eines gepaarten Transfers lässt das Gegenbein aktiv; aus 1.000 € werden 1.100 € (C-02).
3. **Import-Dublettenprüfung nur im Preview** – zwei parallel erstellte Vorschauen derselben Datei ohne externe Referenz lassen sich beide committen und erzeugen doppelte Ledger-Buchungen (C-03).
4. **Coinbase-Dedup verwirft echte Trades** – der semantische Fingerabdruck wird außerhalb der Schreibtransaktion und ohne Vorrang der externen ID geprüft; zwei unterschiedliche Same-Day-Trades mit eigenen Coinbase-IDs werden zu einem zusammengefasst (C-04).

Hinzu kommen u. a. unvollständige Ledger-Invarianten (CREDIT_DRAW/REPAY ohne Kreditkonto-/Richtungsprüfung, negative DEPOSITs, gemischtwährungs-BUYs), verfälschte TWR/XIRR-Werte durch Datums-Sampling und PARTIAL-Bewertungen, ein nicht exakter XIRR-Algorithmus (float64), ein unvollständiges Backup-Restore (Belege/Konfiguration werden nicht wiederhergestellt), ein nicht funktionsfähiger Coinbase-Live-Client, ein nicht nutzbarer Produktions-Auth-Pfad (Backend verlangt Bearer-Token, Frontend kann keinen senden; Compose-Default ist `development` ohne Token) sowie ein fest auf den synthetischen Stichtag `2026-12-11` verdrahtetes Frontend.

**Gesamtbewertung: NO-GO für eine M5-/Produktivfreigabe auf Basis von `m4-complete`.** Ein bedingtes Weiterarbeiten an M5 ist sinnvoll, sobald die P0-Befunde (C-01 bis C-04 sowie H-01 bis H-06, H-09, H-10) behoben und mit Regressionstests abgesichert sind. Die offenen realen Integrationsnachweise (IN-01, IN-02, IN-04, IN-05, IN-06, IN-07) bleiben zusätzlich außerhalb der Code-Ebene offen.

---

## 2. Freigabeempfehlung für M5

**Entscheidung: NO-GO (Produktivfreigabe M5).**

Begründung:

- Die Kernversprechen des Produkts – „Ledger ist alleinige Quelle“, „historische EUR-Bewertungen“, „Dubletten dürfen keine doppelten Buchungen erzeugen“, „keine stillen Annahmen bei Beleihungsfaktoren“ – sind durch bestätigte, reproduzierbare Fehler verletzt.
- Mehrere Fehler sind **datenverändernd** (Doppelbuchungen, verlorene Coinbase-Trades, Geldentstehung) und nicht lediglich Darstellungsfehler.
- Der einzige derzeit existierende Auth-Schutz ist weder im Frontend nutzbar noch im Compose-Default aktiv; M5 soll laut ADR-0006/TD-01 Cookie-Session + CSRF liefern. Vor M5 darf daher kein Tailnet-/Produktivbetrieb erfolgen.
- Frischer Checkout ist für den Go-Build nicht ohne vorherigen Frontend-Build lauffähig; das betrifft die Reproduzierbarkeitsanforderung, ist aber sekundär gegenüber den Finanzintegritätsfehlern.

**Bedingungen für ein späteres GO zu M5:**

1. Alle kritischen Befunde C-01 bis C-04 behoben und mit Regressionstests abgesichert.
2. Alle hohen Befunde H-01 bis H-13 behoben oder mit dokumentierter, vom Betreiber akzeptierter Einschränkung stillgelegt (z. B. Coinbase-Live-Sync bis IN-05 deaktiviert und nur CSV-Fallback mit Warnhinweis).
3. Auth-/Deployment-Entscheidung umgesetzt: entweder M5-Cookie-Session + CSRF vollständig, oder Übergangslösung mit Compose-Default `production`, erzwungenem Token und Frontend-Token-Unterstützung.
4. Backup/Restore gemäß ADR-0006 vollständig (DB + Belege + Konfiguration, Verifikation vor Swap, Rollback-Pfad) inkl. Integrationstest.
5. Offene reale Nachweise IN-01/IN-02/IN-04/IN-05/IN-06/IN-07 mit dem Betreiber geklärt oder explizit als M5-Blocker dokumentiert.

---

## 3. Befundübersicht

| Schweregrad | Anzahl | IDs |
|---|---:|---|
| Kritisch | 4 | C-01 … C-04 |
| Hoch | 13 | H-01 … H-13 |
| Mittel | 11 | M-01 … M-11 |
| Niedrig | 8 | L-01 … L-08 |

Art der Befunde:

- **Bug (bestätigt)**: durch Codepfad und/oder isolierten Test reproduziert.
- **Risiko (potenziell)**: Codepfad belegt Fehlerklasse, Race/Umwelt nicht deterministisch reproduziert.
- **Technische Schuld**: korrekte Funktionalität eingeschränkt, Wartbarkeit/Determinismus/Doku betreffend.
- **Verbesserung**: Härtung/Hygiene ohne akuten Fehler.

---

## 4. Kritische Befunde

### C-01 — Historische Bewertung nutzt aktuellen FIFO-Bestand und zukünftige realisierte PnL

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/valuation/engine.go:454`, `internal/valuation/engine.go:777`, `internal/valuation/engine.go:787-830`; `internal/costbasis/fifo.go` (Bestand ohne Stichtagsparameter)
- **Beobachtung**: `EvaluatePositions` lädt Ledger-Beine bis `asOfDate`, ruft aber für Kostenbasis und realisierten PnL `e.costbasis.ListPositions(ctx, "")` ohne Stichtag auf. Positionsmenge und Bewertung stammen aus dem Vergangenheits-Ledger, die Kostenbasis und der realisierte Gewinn jedoch aus dem *heute* gültigen FIFO-Zustand inklusive aller späteren Käufe/Verkäufe. Gespeicherte Snapshots frieren dieses Ergebnis dann auch noch ein.
- **Reproduktion** (`TestHistoricalValuationUsesCurrentFIFO`, isolierte Kopie):
  - Einzahlung 5.000 EUR (2025-01-01), Kauf 10 Stück @ 100 EUR (2025-01-10), Verkauf 5 Stück @ 150 EUR (2025-06-10), Kurse 100 EUR am 2025-01-10 und 2025-01-31.
  - `EvaluatePositions("all", "2025-01-31")`.
  - Tatsächlich: `qty_held=10`, `realized=250.00`, `unrealized=500.00` (Invested 5.000,00 inkl. Cash-Sicht).
- **Erwartet vs. Ist**:
  - Erwartet zum 31.01.2025: 10 Stück, Anschaffung 1.000,00 EUR, unrealisiert 0,00 EUR (Kurs = Einstand), realisiert 0,00 EUR (der Verkauf liegt in der Zukunft).
  - Ist: realisiert 250,00 EUR und unrealisiert 500,00 EUR aus dem Verkauf vom 10.06.2025; jede historische Bewertung/Performance nach einem Verkauf ist falsch.
- **Empfohlene Korrektur**: Stichtagsfähige FIFO-Berechnung (`ListPositionsAsOf` / `Rebuild`-Logik ausschließlich mit Events `trade_date <= asOfDate`, Storno-Status korrekt berücksichtigt) sowie stichtagsbezogener realisierter PnL. Snapshot-Cache muss die verwendete Methode/Revision einbeziehen. Keine Wiederverwendung des aktuellen `position_lots`-Zustands für historische Bewertungen.
- **Fehlende Regressionstests**: Historischer Kauf+Verkauf mit Bewertung vor/nach dem Verkauf; Teilverkauf mit mehreren Losen; Storno einer historischen Buchung mit Bewertung vor/nach Storno.

### C-02 — Storno nur eines Transfer-Beins erzeugt Vermögen

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/ledger/service.go:369-447` (`PostTransfer`), `internal/ledger/service.go:451-617` (`ReverseAndReplace`)
- **Beobachtung**: `PostTransfer` erzeugt ein Paar `TRANSFER_OUT` (A −100) und `TRANSFER_IN` (B +100) mit gemeinsamer `transfer_group_id`. `ReverseAndReplace` prüft weder Event-Typ noch Transfergruppe: Es storniert nur das übergebene Event (Gegenbein bleibt `POSTED`). `REVERSAL` wird mit invertierten Beinen gebucht; die Summe über alle Konten ist nicht mehr null.
- **Reproduktion** (`TestTransferHalfReversalCreatesValue`, isolierte Kopie):
  - Einzahlung 1.000 EUR auf A, Transfer 100 EUR A→B, danach `ReverseAndReplace` auf das `TRANSFER_OUT`-Event.
  - Tatsächlich: A = 1.000,00 EUR, B = 100,00 EUR → Gesamtvermögen 1.100,00 EUR.
- **Erwartet vs. Ist**:
  - Erwartet: Storno eines halben Transfers wird abgelehnt oder storniert beide Beine der Transfergruppe atomar; Gesamtvermögen bleibt 1.000,00 EUR.
  - Ist: 100,00 EUR Geldentstehung; in Kombination mit C-03/H-01 ist dies ein direkter Integritätsbruch des Ledgers.
- **Empfohlene Korrektur**: `ReverseAndReplace` muss bei `TRANSFER_OUT`/`TRANSFER_IN` die gesamte `transfer_group_id` sperren und beide Beine gemeinsam stornieren (oder ablehnen). Zusätzlich Invariantenprüfung: Summe aller Beinbeträge je Event/Reversal = 0 (bereits für CREDIT_DRAW/REPAY teilweise vorhanden, aber nicht generisch). Auch `TRANSFER_OUT/IN` sollten nur paarweise entstehen.
- **Fehlende Regressionstests**: Halbes Transfer-Storno wird abgelehnt; vollständiges Transfer-Storno beider Beine; Idempotenz und `transfer_group_id`-Konsistenz.

### C-03 — Import: TOCTOU zwischen Preview und Commit erlaubt doppelte Ledger-Buchungen

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/imports/service.go:180-305` (Dublettenprüfung nur `CreatePreviewBatch`), `internal/imports/service.go:458-687` (`CommitBatch`), `internal/imports/service.go:151-163` (Cutover-Policy-Lookup)
- **Beobachtung**: Die drei Dublettenebenen (Datei-SHA-256, externe Referenz, semantischer Fingerabdruck) werden ausschließlich beim Erstellen der Vorschau geprüft. `CommitBatch` prüft nur Batch-Status/Version/Resolutionen und bucht ohne erneute Prüfung gegen den inzwischen fortgeschrittenen Ledger-Zustand. Zwei Vorschauen derselben Datei sind beide `PREVIEW_READY`; die erste committet, die zweite committet danach denselben Sachverhalt erneut. Die Ledger-Tabelle hat keinen Unique-Constraint für den semantischen Fingerabdruck, und Datei-Hashes sind nicht auf Commit-Ebene eindeutig.
- **Reproduktion** (`TestImportTOCTOUCommitsDuplicates`, isolierte Kopie):
  - Synthetische Parqet-CSV ohne `external_id`, Zeile: BUY 10 @ 100 EUR, Fee 5, Net −1005, EUR.
  - Zwei identische Vorschauen `b1`, `b2` → beide `PREVIEW_READY`/`READY`.
  - Commit `b1` (Key `commit-1`) erfolgreich, Commit `b2` (Key `commit-2`) erfolgreich.
  - Tatsächlich: 2 Ledger-Events am 2025-02-10.
- **Erwartet vs. Ist**:
  - Erwartet: zweiter Commit wird als Dublette erkannt (Konflikt/Überspringen/Fehler), genau 1 Event.
  - Ist: 2 identische Buchungen, doppelte Position und doppelte Cash-Belastung; im Fall mit externer Referenz bricht stattdessen der gesamte Batch mit rohem Unique-Fehler ab (ebenfalls schlechter Zustand).
- **Empfohlene Korrektur**: Dublettenprüfung (Level 1–3) in `CommitBatch` *innerhalb der Schreibtransaktion* wiederholen, bevor gebucht wird; bei neu erkannten Dubletten deterministisch `SKIP_AS_DUPLICATE`/Konflikt zurückgeben, ohne Teilbuchung. Zusätzlich Datei-Hash-Commit-Eindeutigkeit je Zielkonto absichern und Batch-Commit parallelisieren/getrennt von Preview-Erstellung. Fehler aus Ledger-Constraints in Domänenfehler mit Ursache mappen.
- **Fehlende Regressionstests**: Zwei parallele Vorschauen gleicher Datei; Preview → Commit → zweiter Commit derselben Datei; externe Referenz wird zwischen Preview und Commit eingeführt; Cutover-Policy mit globalem `target_account_id = NULL`.

### C-04 — Coinbase: semantischer Fingerabdruck verwirft echte unterschiedliche Same-Day-Trades

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/coinbase/service.go:466-582` (insbesondere Dedup-Vorprüfungen `:523-543`, Pending-Settlement `:553-558`), `internal/coinbase/service.go:537`
- **Beobachtung**: Nach der externen-ID-Prüfung wird *unbedingt* ein semantischer Fingerabdruck-Vergleich auf dem primären Konto ausgeführt. Treffer werden als Dublette verworfen (`ItemsDuplicate++`, `continue`), auch wenn die Transaktion eine **eigene, neue externe ID** besitzt. Der Fingerabdruck enthält keine externe ID/Fill-ID. Legitime identische Same-Day-Transaktionen (z. B. zwei gleiche Sparplan-Käufe, zwei gleich hohe Einzahlungen) werden dadurch still verworfen. Zusätzlich laufen die Prüfungen auf `ReadDB` außerhalb der Schreibtransaktion; bei parallelen Syncs/Importen ist ein Race mit Doppelbuchung möglich, da der semantische Fingerabdruck nicht DB-seitig unique ist.
- **Reproduktion** (`TestReviewCoinbaseDropsDistinctIdenticalSameDayTrades`, isolierte Kopie):
  - Zwei `BUY`-Transaktionen mit `ExternalID` `cb-1` und `cb-2`, identische Daten (ETH, 2025-03-01, 1 Stück, 2.000 EUR, Fee 10 EUR).
  - Tatsächlich: `seen=2 imported=1 duplicate=1 ledger_events=1`.
- **Erwartet vs. Ist**:
  - Erwartet: Beide unterschiedlichen Coinbase-Vorgänge werden importiert (2 Ledger-Events); semantische Dedup greift nur ohne externe ID bzw. bei Quellenüberlappung API↔CSV mit expliziter Konfliktbehandlung.
  - Ist: Ein realer Trade fehlt dauerhaft im Ledger; der zugehörige Pending-Transfer wird zudem auf die falsche Event-ID als `SETTLED` gesetzt.
- **Empfohlene Korrektur**: Externe Referenz hat Vorrang. Semantische Fingerabdrücke nur für Datensätze ohne externe ID oder für bekannte quellenübergreifende Überlappungen (API vs. CSV) verwenden und Konflikte sichtbar machen statt still zu verwerfen. Dedup + Insert + Pending-Settlement in *einer* `WithWriteTx` ausführen; Pending-Update auf `provider` und Konto einschränken. Für API-Transaktionen mit externer ID keine Fingerprint-Dublette ohne Zusatzkriterium (z. B. Abgleich mit CSV-Referenz).
- **Fehlende Regressionstests**: Zwei identische Trades mit unterschiedlichen IDs; identischer Trade einmal API, einmal CSV (soll Dublette/Konflikt sein); paralleler Sync mit gleicher Transaktion; Pending-Settlement mit gleicher Referenz bei anderem Provider.

---

## 5. Hohe Befunde

### H-01 — Ledger-Invarianten lückenhaft; ungültige Events werden akzeptiert oder führen zu 500

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/ledger/service.go:229-300`, `:1094-1216`, `:1210-1215`, `:282-289`
- **Beobachtung**:
  - `CREDIT_DRAW`/`CREDIT_REPAY` prüfen nur `hasCash && cashSum.IsZero()`. Es gibt keine Prüfung auf ein Kreditkonto (`CREDIT_FACILITY`), keine Beinanzahl und keine wirtschaftliche Richtung. Ein „Kredit“ zwischen zwei Cash-Konten oder eine invertierte Rückzahlung (+50 auf Kreditkonto, −50 Cash) werden akzeptiert.
  - Für `DEPOSIT`, `WITHDRAWAL`, `FEE`, `TAX`, `INTEREST`, `TRANSFER*`, `SPLIT`, `REVERSAL` existiert keine fachliche Validierung (Vorzeichen, Beinrollen, Konten, Währung).
  - Beim `BUY`/`SELL` wird die Währung von Positions- und Cash-Bein nicht verglichen; ein USD-Positionsbein mit EUR-Cash-Bein wird gebucht.
  - Unbekannte `eventType`/`legRole` werden nicht vorab als `ValidationError` abgewiesen, sondern erreichen die DB-CHECK-Constraints → roher Fehler (`insert ledger_event: constraint failed ...`) → HTTP 500. Unique-Fehler werden pauschal zu `DUPLICATE_EXTERNAL_REFERENCE` gemappt, auch wenn eine andere Eindeutigkeitsverletzung vorliegt.
  - `tradeDate` wird nur auf Nicht-Leerheit geprüft.
- **Reproduktion** (`TestLedgerInvariantGaps`, isolierte Kopie):
  - `credit_draw_between_cash_accounts_accepted=true`
  - `credit_repay_inverted_direction_accepted=true`
  - `negative_deposit_accepted=true`
  - `mixed_currency_buy_accepted=true`
  - `unknown_event_type_error=insert ledger_event: constraint failed: CHECK constraint failed: event_type IN (...) (275)`
- **Erwartet vs. Ist**: Jede Verletzung muss deterministisch als `ValidationError` (422) mit stabilem Fehlercode abgelehnt werden; insbesondere CREDIT_DRAW/REPAY nur zwischen Kreditkonto (negativer Saldo bei Draw, positiver bei Repay) und Cash-Konto, gleiche Währung, korrekte Vorzeichen.
- **Empfohlene Korrektur**: Vollständige, tabellengetriebene Validierung pro Event-Typ (erlaubte Beinrollen, Anzahl, Vorzeichen, Kontotypen, Währungsgleichheit, Datumsformat ISO). Event-Typ und Leg-Rollen vor DB-Insert validieren; DB-Fehler klassifizieren statt pauschal auf Duplikat zu mappen.
- **Fehlende Regressionstests**: Tabellengetriebene Negativfälle je Event-Typ (falsche Kontotypen, Vorzeichen, Währungen, unbekannte Typen, ungültige Daten, fremde Instrumente).

### H-02 — Performance-Sampling (>120 Daten) verwirft externe Zahlungsströme und verfälscht TWR/XIRR

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/valuation/engine.go:1150-1161`, `:1342-1347`, `:1438-1509`
- **Beobachtung**: `GetPerformance` bildet die Datumsmenge aus Kursdaten, Ledger-Daten und Grenzen. Bei mehr als 120 Daten wird per `float64`-Schritt auf 120 Daten ausgedünnt. Die externe Flüsse-Map (`externalFlowsByDate`) wird nur an den verbleibenden Stichtagen abgefragt; Ein-/Auszahlungen an nicht gesampelten Tagen verschwinden vollständig aus TWR und XIRR. Der i==0-Fluss wird pauschal ignoriert.
- **Reproduktion** (`TestPerformanceSamplingDropsFlows`, isolierte Kopie):
  - 150 tägliche Kurse à 100 EUR (2025-01-01 bis 2025-05-30), Einzahlung 1.000 + Kauf 10 @ 100 am Tag 0, weitere Einzahlung 500 am 2025-01-03 (nicht gesampelter Tag). Keine Wertänderung.
  - Tatsächlich: `status=COMPUTED`, `twr=50.00` %.
- **Erwartet vs. Ist**: TWR muss 0,00 % sein, da die einzige Wertänderung eine externe Einzahlung ist. Ist: +50 % Performance erfunden, XIRR ebenfalls verfälscht, Status fälschlich `COMPUTED`.
- **Empfohlene Korrektur**: Metrik-Berechnung nicht ausdünnen. TWR täglich bzw. an allen relevanten Ereignistagen (insb. externe Flüsse) berechnen; nur die Chart-Ausgabeserie für die UI reduzieren. Datumsmenge ohne Flüsse an Flusstagen evaluieren. Zusätzlich Flüsse in Fremdwährung/fehlende FX-Fälle explizit behandeln (siehe M-01).
- **Fehlende Regressionstests**: >120 Kurstage mit Einzahlung an nicht gesampeltem Tag (TWR=0); mehrere Flüsse zwischen Kursdaten; XIRR-Referenz ohne Flussverlust; erster Tag mit Einzahlung.

### H-03 — PARTIAL-Bewertungen werden als gültige Werte in TWR/Drawdown/XIRR verwendet

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/valuation/engine.go:1222-1333` (insb. `netPtr = &nd` `:1302`), `internal/valuation/performance.go:40-192`
- **Beobachtung**: `ComputeTWRAndDrawdown` behandelt nur `NetValueEUR == nil` als GAP. Die Performance-Auswertung setzt `netPtr` jedoch sobald der Status nicht `MISSING` ist, also auch bei `PARTIAL` (mindestens eine Position ohne Kurs). Dadurch sinkt der Portfoliowert sprunghaft um den unquoted Anteil, was als negative Rendite in TWR, Drawdown und XIRR eingeht. Zudem wird `lastValidNet` nur gesetzt, wenn ein Wert vorhanden ist, aber PARTIAL als „valide“ weiterverwendet.
- **Reproduktion** (`TestPerformanceUsesPartialValuationAsValid`, isolierte Kopie):
  - Einzahlung 1.000 EUR (2025-01-01), Kauf eines unquoted Instruments für 500 EUR (2025-01-02), Bewertung und Performance 2025-01-01..2025-01-02.
  - Tatsächlich: `summary_status=PARTIAL`, `net=500.00` (Cash 500, Position fehlt), `twr=-50.00`, `twr_status=COMPUTED`.
- **Erwartet vs. Ist**: Ein nicht bewertbarer Bestand darf nicht als −50 % Rendite erscheinen. Entweder Bewertungstag als GAP behandeln (Performance-Status `PARTIAL_GAPS`/`UNCOMPUTABLE` mit missing count) oder Position mit Marktwert 0 und explizit getrenntem Status ausweisen – niemals stillschweigend als valide Netto-Wert-Zeitreihe.
- **Empfohlene Korrektur**: Performance nur mit `COMPLETE`-Bewertungen (oder klar dokumentierter Regel für fehlende Einzelpositionen); PARTIAL als GAP markieren; `netPtr` nur bei vollständiger Bewertung setzen.
- **Fehlende Regressionstests**: Unquoted Position in Performance; zwischenzeitlich fehlender Kurs; fehlender FX-Kurs; Statuskonsistenz Summary ↔ Performance.

### H-04 — Produktions-Auth ist mit dem Frontend nicht nutzbar; Compose-Default ist fail-open

- **Art**: Bug/Sicherheitsrisiko (bestätigt durch Code)
- **Dateien**: `internal/api/server.go:56-62`, `:195-205`; `frontend/src/lib/api.ts` (`apiFetch`, kein `Authorization`/Token-Flow), `docker-compose.yml:19`, `:23`; ADR-0006 (M5 Cookie-Session/CSRF)
- **Beobachtung**:
  - Das Backend verweigert in jedem Nicht-Development-Modus den Start ohne `OPENPORTFOLIO_AUTH_TOKEN` und verlangt dann für alle `/api/v1/*`-Aufrufe `Authorization: Bearer <token>` (konstantzeitiger Vergleich). Das Frontend enthält keinerlei Token-/Authorization-Unterstützung (Suche nach `Authorization`, `Bearer`, `token`, `OPENPORTFOLIO_AUTH` in `frontend/src` ohne Treffer) und keine Login-Maske.
  - `docker-compose.yml` setzt `OPENPORTFOLIO_ENV: "${OPENPORTFOLIO_ENV:-development}"` und `OPENPORTFOLIO_AUTH_TOKEN: "${OPENPORTFOLIO_AUTH_TOKEN:-}"`. Ein Standard-`docker compose up` startet daher im Development-Modus **ohne Authentifizierung** – hinter Tailscale Serve wäre die API für alle Tailnet-Teilnehmer offen (Widerspruch zu „Single-User-Authentifizierung trotz privatem Tailnet“).
  - Umgekehrt startet ein Produktions-Container mit Token zwar sicher, aber die PWA erhält auf allen API-Aufrufen 401 und ist nicht bedienbar.
  - Die in TD-01/ADR-0006 für M5 geplante Cookie-Session (`Secure`, `HttpOnly`, `SameSite=Strict`) + CSRF ist noch nicht implementiert.
- **Erwartet vs. Ist**: Produktionsdeployment muss standardmäßig sicher sein (fail-closed) und die PWA muss sich authentifizieren können. Ist: Default offen bzw. mit Token unbenutzbar.
- **Empfohlene Korrektur**: Sofort: Compose-Default `production`, Token verpflichtend (Compile-/Start-Check bei leerem Token in Produktion bereits vorhanden), und entweder Interim-Token-Eingabe im Frontend (memory-only, kein LocalStorage) oder direkt M5-Cookie-Session + CSRF umsetzen. Tailscale-Serve-Konfiguration dokumentieren. Kein Produktivbetrieb vor M5-Auth-Fertigstellung.
- **Fehlende Regressionstests**: Compose-/Production-Konfigurationstest; API-401 ohne Token; Frontend-/Playwright-Test für Login/Session; CSRF-Negativtest (M5).

### H-05 — Frontend rechnet fest mit synthetischem Stichtag `2026-12-11`

- **Art**: Bug (bestätigt durch Code)
- **Dateien**: `frontend/src/lib/api.ts:8`, `:352-402`, `:944-958`; `frontend/src/pages/FinancingPage.tsx:72-74` u. a.; `frontend/src/components/AppShell.tsx` (Stichtagsanzeige)
- **Beobachtung**: `DEFAULT_AS_OF = '2026-12-11'` ist der Default aller Summary/Positions/Performance/Allocation/Credit-Hooks und wird in Seiten fest übergeben (z. B. `useCreditRisk(DEFAULT_AS_OF)`); zusätzlich ist der Startbereich von `useCreditHistory` auf `'2025-01-01'` fixiert. Die Kopfzeile zeigt „Stichtag 11.12.2026“. Der Wert stammt aus dem synthetischen Seed (`internal/seed/synthetic.go:17`).
- **Erwartet vs. Ist**: In Produktion muss der Stichtag „heute“ (Zeitzone `Europe/Vienna`) oder eine benutzergewählte Datumsauswahl sein; historische Zeiträume müssen sinnvoll defaultet sein. Ist: Die UI zeigt dauerhaft Bewertungen vom 11.12.2026, unabhängig vom aktuellen Datum und von neu importierten Daten.
- **Empfohlene Korrektur**: Zentrales Datums-Utility (heutiges Datum in konfigurierter Zeitzone), Query-Parameter aus UI-State, Default für Zeitraum relativ zu heute; feste synthetische Daten nur im explizit markierten Demo-Modus. Zusätzlich: nach neuen Buchungen/Sync den Nutzer auf veraltete Stichtage hinweisen.
- **Fehlende Regressionstests**: UI-/Playwright-Test mit gemockter Systemzeit; Sicherstellung, dass datierte Abfragen den gewählten Stichtag verwenden.

### H-06 — XIRR verwendet float64, einzelne Bracket-Suche und keine Mehrdeutigkeitsprüfung

- **Art**: Bug/Tech-Schuld (bestätigt durch Code)
- **Dateien**: `internal/valuation/performance.go:239-368` (insb. `fmt.Sscanf` `:274`, `math.Pow` `:290`, `:301`)
- **Beobachtung**: `ComputeXIRR` konvertiert Beträge per `Sscanf(..., "%f")` in `float64`, sucht nur ein Vorzeichenwechsel-Intervall auf einem festen Raster `[-0.99 … 100.0]` und formatiert das Ergebnis über Fließkomma-Formatierung. Das verstößt gegen die Vorgabe „keine binären Gleitkommatypen für Geldbeträge“ und gegen deterministische Dezimalarithmetik. Mehrere Nullstellen (typisch bei Vorzeichenwechseln der Cashflows), Abbruch an Rastergrenzen und numerische Instabilität werden nicht erkannt.
- **Erwartet vs. Ist**: Exakte `apd`-Arithmetik, dokumentiertes deterministisches Nullstellenverfahren (z. B. Bisektion/Newton in Dezimalarithmetik mit definierter Toleranz und Intervallgrenzen), expliziter Status bei mehreren/keinen Nullstellen; Golden Cases mit Referenzwerten.
- **Empfohlene Korrektur**: XIRR auf `money.Decimal` portieren (oder zumindest Beträge exakt halten und Konvertierung nur lokal mit definierter Präzision), Bracket-/Mehrdeutigkeitsprüfung, Statusfeld (`OK`/`NO_ROOT`/`MULTIPLE_ROOTS`/`OUT_OF_RANGE`), keine stillen Fallbacks.
- **Fehlende Regressionstests**: Bekannte XIRR-Referenzfälle, Mehrfachvorzeichen, sehr kurze/lange Zeiträume, Negative Renditen nahe −100 %, Abbruchgrenzen.

### H-07 — Snapshot-Cache: TOCTOU und ignorierter Speicherfehler

- **Art**: Risiko (Code bestätigt, Race nicht deterministisch reproduziert)
- **Dateien**: `internal/valuation/engine.go:777`, `:787-830`; `internal/ledger/service.go:341`; `internal/credit/service.go:93`
- **Beobachtung**: `EvaluatePositions` speichert das Ergebnis mit `_ = e.saveSnapshot(...)` (Fehler werden verworfen). `saveSnapshot` invalidiert die alte Zeile und fügt eine neue valide Zeile in einer separaten Schreibtransaktion ein, ohne die beim Lesen verwendete Revision (`ValuationRevision`) gegen den aktuellen DB-Zustand zu prüfen. Schreibt ein anderer Prozess zwischen Laden und Speichern eine Buchung/einen Kurs (und invalidiert damit die Snapshots), kann der Engine-Lauf anschließend einen veralteten, aber als `valid = 1` markierten Snapshot einfügen. Nachfolgende Aufrufe liefern dann dauerhaft veraltete Zahlen, bis der nächste Schreibvorgang den Snapshot invalidiert (der ggf. nie kommt).
- **Erwartet**: Ein Snapshot darf nur gespeichert werden, wenn die Eingaberevision unverändert ist; andernfalls verwerfen/wiederholen. Speicherfehler dürfen die Antwort nicht stillschweigend verschlucken.
- **Empfohlene Korrektur**: Beim Speichern in derselben Schreibtransaktion aktuelle Revision/Input-Hash prüfen (`WHERE`-Vergleich oder revisionsgespeicherte Snapshot-Spalte); bei Abweichung nicht speichern. Fehler propagieren/loggen. Alternativ Snapshots vollständig aus der Leseantwort herauslösen und nur bei unveränderter Revision cachen.
- **Fehlende Regressionstests**: Simulierte parallele Invalidierung zwischen Laden und Speichern; Fehlerinjektion beim Speichern; Revisionsvergleich.

### H-08 — `/summary`-Kreditblock: veralteter Cache und hartkodierte 60-%-Beleihung entgegen M4-Vertrag

- **Art**: Bug (bestätigt)
- **Dateien**: `internal/valuation/engine.go:841-1039` (Fallback `:936`, `:966`), `:617-621` (`lendingRatio = "60.00"`), `:1607-1667` (`GetCreditDetail`); `internal/credit/service.go:145-189` (UpsertInterestRate), `:191-240` (UpsertReportedSnapshot)
- **Beobachtung**:
  - Der Kreditblock in `/summary` (und `GetCreditDetail` sowie `ValuedPosition.LendingRatioPct`) verwendet weiterhin eine Fallback-Quote von 0,60, sobald **keine** `instrument_lending_factors` existieren (`configuredFactorCount == 0`), und pauschal 60 % je Flatex-Position. Das widerspricht dem M4-Grundsatz „ohne stille Standardannahmen“ (fehlender Faktor → 0,00 € Sicherheit mit Warnung/UNCONFIRMED).
  - Der Kreditblock ist Teil des gecachten `SummaryResponse`. Snapshot-Invalidierung erfolgt nur bei Ledger-Buchungen, Kurs/FX, Ansichten und Lending-Faktor-Upsert (`internal/ledger/service.go:341`, `internal/marketdata/service.go:219`, `:278`, `internal/credit/service.go:93`, `internal/account/service.go:539`, `:566`). Änderungen an Zinssätzen, Broker-Snapshots (offene Orders/Reserven), Facility-Anlage oder Kollateral-Kontozuordnung invalidieren `valuation_snapshots` **nicht**.
  - Zusätzlich berechnet `computeCreditSummary` den verwendeten Kredit und die Auslastung ohne die Reserven/ Beschränkungen (Utilization nutzt nur `usedDec`, während Headroom `usedWithRestr` nutzt).
- **Reproduktion** (`TestCreditSummarySnapshotStaleAfterBrokerSnapshot`, isolierte Kopie):
  - Flatex-Setup mit Kreditlinie 50.000, Kreditziehung 1.000, Beleihungsfaktor 60 %, Kurs 100, Bewertung zum 2025-01-10 (Cache).
  - Danach `UpsertReportedSnapshot` mit `openOrdersReservedEUR = 400,00` zum selben Stichtag; erneutes `EvaluatePositions`.
  - Tatsächlich: `credit_summary_cached_after_snapshot_change=true`; gecachter Headroom `-400.00` (genutzt 1.000, verfügbar 600), nach manueller Snapshot-Invalidierung neu berechnet `-800.00` (Reserve 400). Der zweite Aufruf liefert also 400 EUR zu optimistischen Headroom aus dem Cache.
- **Erwartet vs. Ist**: Broker-Reserven müssen sofort in Headroom und Status eingehen; bei fehlenden Beleihungsfaktoren muss der konservative M4-Pfad (0 € Sicherheit + Hinweis) gelten, nicht 60 %.
- **Empfohlene Korrektur**: Den Kreditblock aus `/summary` an dieselbe Domain-Logik wie `credit.Service.GetCreditRisk/GetCollateral` binden (eine Quelle der Wahrheit, keine Parallelberechnung mit 60-%-Fallback); `ValuedPosition.LendingRatioPct` und `GetCreditDetail` aus den konfigurierten Faktoren beziehen oder als Legacy entfernen. Snapshot-Invalidierung bei allen Kredit-Stammdatenänderungen (Facility, Kollateralzuordnung, Zinssatz, Broker-Snapshot) ergänzen; Utilization konsistent mit Reserven definieren.
- **Fehlende Regressionstests**: Summary vs. Risk Bit-Identität nach Broker-Snapshot, Zinssatzänderung, Facility-Anlage, Kollateralzuordnung; kein 60-%-Fallback ohne Faktoren; Konsistenz Utilisation/Headroom.

### H-09 — Backup/Restore: Belege und Konfiguration werden weder verifiziert noch wiederhergestellt; kein Rollback

- **Art**: Bug (bestätigt durch Code)
- **Dateien**: `internal/backup/service.go:103-129`, `:159-193`, `:196-248`; ADR-0006
- **Beobachtung**:
  - `CreateBackup` überspringt fehlende/leere `ReceiptsDir` und fehlende `ConfigFiles` stillschweigend (`:104-112`, `:119-122`), obwohl das Backup-Konzept laut ADR-0006 Originalbelege und Konfiguration umfasst.
  - `VerifyBackup` prüft Manifest, DB-Hash, SQLite-Integrität/FK und Receipt-Hashes, **nicht** die im Manifest gespeicherten `ConfigFiles`-Hashes (`:159-193`).
  - `RestoreBackup` stellt ausschließlich die SQLite-Datei wieder her. `receipts/` und `config/` im Bundle werden ignoriert; es gibt keine Zielpfade/keine Wiederherstellung.
  - `RestoreBackup` entfernt `-wal` und `-shm`, aber nicht eine mögliche `-journal`-Datei.
  - Die alte DB wird nach dem Swap sofort gelöscht (`:238-240`), **bevor** die Post-Restore-Verifikation läuft (`:242-245`). Schlägt die Verifikation fehl, existiert weder die alte noch eine verifizierte neue DB (kein Rollback).
  - Kein Lock-/Running-Prozess-Check; Restore über die CLI öffnet die DB anschließend über `db.Open` inklusive Migrationen.
- **Erwartet vs. Ist**: Ein Restore muss den in ADR-0006 beschriebenen Sicherungsumfang (DB, Belege, Konfiguration) konsistent und verifiziert wiederherstellen, inklusive Rollback bei Verifikationsfehler. Ist: nur DB, ohne Config-Prüfung, mit Datenverlustfenster.
- **Empfohlene Korrektur**: Config-Hashes in `VerifyBackup` prüfen; Erstellen fehlender konfigurierter Belege/Configs als Fehler behandeln (oder Manifest klar als Teilbackup kennzeichnen); Restore um optionale Zielpfade für Receipts/Config erweitern und bei vorhandenen Bundle-Inhalten ohne Zielpfad fehlschlagen; `-journal` mitentfernen; gestagte DB vor dem Swap verifizieren, alte DB erst nach erfolgreicher Verifikation löschen (Rollback-Pfad), laufende Instanz/Lock prüfen.
- **Fehlende Regressionstests**: Roundtrip DB+Receipts+Config inkl. Verify; Tampering an Config-Datei; fehlgeschlagene Post-Restore-Verifikation mit erhaltenem alten Stand; `-journal`-Sicherung; fehlende Beleg-/Config-Quelle.

### H-10 — Coinbase-Live-Client ist ein nicht funktionaler Stub (IN-05)

- **Art**: Bug/Integrationslücke (bestätigt durch Code)
- **Dateien**: `internal/coinbase/types.go:97-169`; `internal/api/server.go:76-78`
- **Beobachtung**: `ReadOnlyHTTPClient` ruft in `FetchTransactions` und `FetchBalances` jeweils `GET BaseURL+"/v2/accounts"` auf, sendet nur `Accept: application/json` (keine API-Key-Header, keine Signatur, keine Authentifizierung), ignoriert `cursorFrom`, decodiert `{"data": []ExternalTransaction}` einer Accounts-Antwort und gibt `nextCursor = now` zurück. `FetchBalances` liefert immer `nil, now, nil`. Die Server-Verdrahtung übergibt `NewReadOnlyHTTPClient("", "")`, wodurch der Client im Nicht-Synthetic-Pfad nicht konfiguriert ist. Ein realer Coinbase-Sync ist damit technisch nicht möglich; nur der synthetische Fixture-Client und der CSV-Fallback funktionieren.
- **Erwartet vs. Ist**: Entweder ein dokumentierter, getesteter Read-Only-API-Client (Auth/Signatur, korrekte Endpunkte, Pagination, Cursor, Mapping von Transaktionen/Balances) oder ein explizit auf CSV begrenzter Scope mit klarer UI-/Doku-Kennzeichnung und deaktivierter „Live-Sync“-Erwartung.
- **Empfohlene Korrektur**: IN-05 mit dem Betreiber entscheiden. Bei API-Umsetzung: echte Endpunkte (z. B. Accounts/Transactions der gewählten Coinbase-API), HMAC/Token-Auth, Pagination mit Cursor, Rate-Limit-/Retry-Konzept, Tests gegen `httptest.Server`; Secrets ausschließlich per Env/Secret-Store. Andernfalls Stub klar als nicht verfügbar kennzeichnen und Sync-Endpunkt für API-Modus mit verständlichem Fehler belegen.
- **Fehlende Regressionstests**: HTTP-Client-Tests mit Fake-Server (Header, Signatur, Pagination, Cursor, Fehlerstatus, Balances); Konfigurationsprüfung in Production-Wiring.

### H-11 — Coinbase: Nicht-EUR-Ein-/Auszahlungen werden als EUR-Cash gebucht; Transfergebühren gehen verloren

- **Art**: Bug (bestätigt)
- **Datei**: `internal/coinbase/service.go:785-835` (`KindDeposit`/`KindWithdrawal`), `:615-892` (`buildLedgerEventInput`, u. a. Transfer In/Out, NetEUR)
- **Beobachtung**: `KindDeposit` und `KindWithdrawal` buchen unabhängig von `AssetSymbol` einen EUR-Cash-Beleg auf dem EUR-Cash-Konto (`Currency: "EUR"`). Für Krypto-Einzahlungen/-Auszahlungen (z. B. USDC, BTC) wird `NetEUR`/`GrossEUR` als EUR-Cash gutgeschrieben bzw. belastet; die eigentliche Krypto-Position entsteht nicht. Im Reproduktionsfall wird eine USDC-Einzahlung (1.000 USDC, NetEUR 920,00) als `+920.00 EUR` Cash gebucht. Bei Krypto-Transfers (`TRANSFER_IN/OUT`) wird nur ein POSITION-Bein gebucht; anfallende Netzwerkgebühren werden nicht abgebildet. `NetEUR` bleibt bei BUY/SELL/SWAP ungenutzt, wodurch Rundungs-/Gebührendifferenzen nicht abgeglichen werden.
- **Reproduktion** (`TestReviewCoinbaseNonEURDepositBookedAsEUR`, isolierte Kopie): `amount=920.0000 currency=EUR imported=1` für eine USDC-Einzahlung.
- **Erwartet vs. Ist**: Ein USDC-Deposit muss entweder als USDC-Position (mit Bewertung) oder in USDC-Fremdwährung gebucht und niemals still als EUR-Cash gutgeschrieben werden; unbekannte/nicht unterstützte Assets müssen mit Validierungsfehler abgelehnt werden.
- **Empfohlene Korrektur**: Asset-Symbol-basierte Buchungslogik: EUR → Cash EUR; Krypto → Position + ggf. Fee; Stablecoins nicht pauschal als EUR. Transfergebühren als FEE-Bein auf dem Krypto-/Cash-Konto abbilden. `NetEUR` gegen berechnete Cash-Bewegung validieren (Toleranz/explizite Rundungsregel).
- **Fehlende Regressionstests**: USDC/BTC-Deposit/-Withdrawal; Krypto-Transfer mit Fee; BUY/SELL/SWAP mit `NetEUR`-Abweichung; unbekanntes Asset-Symbol.

### H-12 — Kredit-Historie und Zinsberechnung: Sampling, Doppelzählung und uneinheitliche Verfügbarkeit

- **Art**: Bug (bestätigt durch Code)
- **Datei**: `internal/credit/service.go:832-973` (Sampling `:862-881`, Zinsabfrage `:884-893`), `:977-1013` (`queryCreditBalancesAndCosts`)
- **Beobachtung**:
  - `GetCreditHistory` sammelt Kurstage, Ledger-Daten und `valid_from`-Daten der Beleihungsfaktoren und dünnt bei >60 Daten per `float64`-Schritt auf 60 Punkte aus – inklusive Ledger-Ereignistagen (Kreditzugänge/-rückzahlungen, Zinsen), die dadurch aus der Historie verschwinden.
  - Die Zins-/Gebührenabfrage verknüpft `ledger_events` mit `ledger_legs` und filtert `e.event_type='INTEREST' OR l.leg_role IN ('INTEREST','FEE')`. Bei einem INTEREST-Event mit mehreren Beinen auf dem Kreditkonto (z. B. CASH + INTEREST) wird jedes Bein als eigener Zinsvorgang mit `abs(amount)` in die Event-Liste und Summe aufgenommen → Doppelzählung. Bei stornierten INTEREST/FEE-Events werden die Reversal-Beine mit `abs` ebenfalls mitgezählt (nur `e.status='POSTED'` des Reversal-Events, keine Berücksichtigung des stornierten Ursprungs).
  - Die in der Historie ausgewiesene Verfügbarkeit berechnet sich aus `bookedCredit` und Kollateral, ohne offene Orders/Reserven wie in `GetCreditRisk`; die Werte weichen daher vom Risk-Endpunkt ab.
  - `queryCreditBalancesAndCosts` summiert CASH-Beine auf dem Kreditkonto per `abs` ohne Statusfilter (Reversal-Beine kompensieren sich nicht, da `abs` die Richtung eliminiert).
- **Erwartet vs. Ist**: Historische Kreditverläufe müssen alle wirtschaftlichen Ereignistage enthalten, Zinsen exakt einmal ohne stornierte Buchungen zählen und dieselbe Verfügbarkeitsdefinition wie der aktuelle Risk-Endpunkt verwenden.
- **Empfohlene Korrektur**: Metrikberechnung auf vollständiger Datumsmenge (Chart-Sampling nur für Darstellung). Zinsereignisse fachlich aus dem Event-Typ und dem richtigen Bein (ohne `abs`-Aggregation über alle Beine) ableiten; stornierte Originale und Reversal-Belege sauber saldieren. Verfügbarkeit aus gemeinsamer Funktion mit Reserven berechnen. `queryCreditBalancesAndCosts` ohne `abs` saldieren.
- **Fehlende Regressionstests**: >60 Tage mit Kreditereignis an nicht gesampeltem Tag; INTEREST-Event mit CASH+INTEREST-Beinen; storniertes INTEREST-Event; Vergleich History-Kennzahlen vs. Risk am selben Datum inkl. Reserven.

### H-13 — Coinbase-Bestandsabgleich meldet `MATCHED` trotz offener Pending-Transfers; Pending-Updates ohne Provider-/Kontobezug

- **Art**: Bug (bestätigt)
- **Datei**: `internal/coinbase/service.go:405-430` (Statuslogik), `:553-558` (Pending-Settlement), `:1035-1047` (`markPendingStatus`)
- **Beobachtung**: Für jede Asset-Zeile gilt `delta = external − ledger`, `unexplained = delta − pending`. Die Statusweiche prüft:
  - `unexplained == 0 && pending != 0` → `PENDING_TRANSFER`
  - `!delta.IsZero()` → `DISCREPANCY`
  - sonst bleibt `MATCHED`.
  Ist `delta == 0` und `pending != 0` (z. B. Ledger 1.000, Extern 1.000, Pending +50), ist `unexplained = −pending ≠ 0`. Keine der beiden Bedingungen greift → Status bleibt `MATCHED` mit Notiz „stimmen exakt überein“, obwohl 50 Einheiten ungeklärt sind. Zusätzlich enthalten die `UPDATE pending_external_transfers ... WHERE external_reference = ? AND status='PENDING'`-Anweisungen weder Provider- noch Kontofilter, und `markPendingStatus` filtert ebenfalls nur nach Provider/Referenz – bei gleicher Referenz in anderem Konto/Provider kann der falsche Pending-Datensatz verändert werden.
- **Reproduktion** (`TestReviewReconcilePendingWithZeroDeltaReportsMatched`, isolierte Kopie):
  - Ledger EUR-Cash 1.000, externer Bestand 1.000, pending EUR IN 50.
  - Tatsächlich: `status=MATCHED`, `delta=0.00`, `pending=50.00`, Notiz „stimmen exakt überein“.
- **Erwartet vs. Ist**: Bei `pending != 0` und `delta == 0` liegt eine ungeklärte Abweichung von −50 vor: Status muss mindestens `DISCREPANCY`/`PENDING_TRANSFER` mit `unexplained != 0` sein; `MATCHED` darf nur bei `delta == 0 && pending == 0` (bzw. `unexplained == 0` ohne Pending) entstehen.
- **Empfohlene Korrektur**: Statuslogik auf `unexplained.IsZero()` als MATCHED-Kriterium umstellen; `DISCREPANCY` bei nicht erklärtem Delta; `PENDING_TRANSFER` nur wenn `delta == pending`. Alle Pending-Updates auf `(provider, account_id, external_reference)` einschränken und in dieselbe Schreibtransaktion wie die Buchung ziehen.
- **Fehlende Regressionstests**: Matrix aus delta/pending (0/0, 0/+, +/+, +/0, −/+); Provider-/Kontogleichheit bei Pending-Referenzen.

---

## 6. Mittlere Befunde

### M-01 — Fehlende FX-Kurse werden still übersprungen, Status bleibt `COMPLETE`
- **Art**: Bug (Code bestätigt)
- **Dateien**: `internal/valuation/engine.go:475-477`, `:1238-1240` (und weitere `if !ok { continue }`)
- **Beobachtung**: Cash-Bestände in Fremdwährung ohne auflösbaren FX-Kurs werden in Summary und Performance per `continue` ausgelassen. Missing-Counter/Status werden nicht erhöht; die Summe erscheint vollständig, obwohl ein Teil des Vermögens fehlt. In der Performance kann dadurch ein künstlicher Wertverlust/-gewinn entstehen.
- **Empfehlung**: Fehlende FX als `MISSING`/`PARTIAL` zählen, Position mit Status ausweisen, Performance an GAP-Regel koppeln; Test mit Fremdwährungs-Cash ohne FX.
- **Art-Zusatz**: Finanzielle Korrektheit grenzt an H, wurde wegen seltenem Auftreten (nur Fremdwährungs-Cash) als mittel eingeordnet.

### M-02 — Marktdaten-Auflösung: Venue-Limit, Priorität vs. Aktualität, FX-Tiebreak, In-Place-Überschreiben
- **Art**: Risiko (Code bestätigt)
- **Datei**: `internal/marketdata/service.go:158`, `:207`, `:219`, `:266`, `:278`, `:288-299`, `:446`
- **Beobachtung**: `ResolveEURPrice` begrenzt die Kandidaten mit `LIMIT 30`, sodass bei vielen Quellen/Venues relevante Einträge abgeschnitten werden können; die Priorisierung von Venue-Priorität gegenüber Aktualität ist nicht explizit dokumentiert/getestet (ein frischerer niedrigprioritärer Kurs kann einen älteren hochprioritären verdrängen). `ResolveFX` berücksichtigt Basiswährung/Tie-Breaking nur eingeschränkt. `UpsertPriceQuotes`/FX-Upserts überschreiben bei gleichem `(…, revision)` bestehende Zeilen in place (`ON CONFLICT DO UPDATE`), wodurch Herkunft/Unveränderlichkeit einer Revision verletzt wird (Provenienzverlust).
- **Empfehlung**: Deterministische Auswahl definieren (Venue-Rang, dann jüngstes Datum, dann ID), SQL ohne willkürliches LIMIT 30 (oder Limit nur nach Rang), FX-Paar (base/quote) prüfen, Revisionen unveränderlich halten (neue Revision statt Update) bzw. Update nur mit Audit. Tests mit mehreren Venues/Quellen/Revisionen.

### M-03 — FIFO: SPLIT nicht verarbeitet, zufällige Los-IDs, Gebührenaggregation, Swap-PnL-Inkonsistenz
- **Art**: Bug/Risiko (Code bestätigt)
- **Datei**: `internal/costbasis/fifo.go:88-175`, `:220`, `:339`, `:381-388`
- **Beobachtung**:
  - `SPLIT` ist als Event-Typ erlaubt (DB-CHECK, API), `RebuildAccountInstrumentTx` verarbeitet ihn aber nicht – ein Split würde Bestand/Kostenbasis nicht anpassen.
  - Jeder Rebuild löscht und erzeugt Lose mit `uuid.NewString()` (`:220`, `:339`); `ListLots` sortiert `ORDER BY acquired_date ASC, id ASC` (`:388`). Bei mehreren Losen am selben Tag ist die Reihenfolge nach jedem Rebuild zufällig → FIFO-Verbrauch bei späteren Verkäufen nicht deterministisch (verletzt die Anforderung deterministischer Referenzdaten).
  - Gebühren werden über alle `FEE`-Beine eines Events aufsummiert, ohne Konto/Instrument/Währung zu trennen (`:154-175`). Bei mehreren Positionen/Instrumenten in einem Event oder Fremdwährung können Gebühren falsch zugeordnet werden.
  - Swap-Realisierung und Kostenbasis behandeln Gebühren/Steuern unterschiedlich (Brutto vs. Netto), was realisierten PnL und Loskosten auseinanderlaufen lässt.
  - Vollständiger Rebuild pro Buchung ist O(N²) über die Historie (relevant für 20k-Benchmark/Speicher, aber funktional korrekt).
- **Empfehlung**: Split-Behandlung ergänzen oder Event-Typ deaktivieren; deterministische Losnummer/Sequenz (z. B. Event-ID + Beinindex) statt UUID für Sortierung/Tie-Break; Gebühren auf Instrument/Konto/Währung filtern; Swap-Kostenkonsistenz festlegen und mit Golden Cases absichern; inkrementellen Rebuild prüfen.

### M-04 — Kredit-Stammdaten-Upserts: falsche zurückgegebene ID, fehlende Validierung, fehlende Invalidierung
- **Art**: Bug (Code bestätigt)
- **Datei**: `internal/credit/service.go:75-105`, `:150-189`, `:191-240`
- **Beobachtung**:
  - `UpsertLendingFactor` und `UpsertInterestRate` erzeugen vorab eine neue UUID `id`, führen `INSERT … ON CONFLICT … DO UPDATE` aus (bestehende Zeile behält ihre alte `id`) und geben die **neue, nicht gespeicherte ID** zurück. Clients erhalten eine ID, die bei Abfragen/Updates nicht existiert.
  - `UpsertInterestRate` validiert `ruleSource` nicht (DB-CHECK-Fehler → roher Fehler/500), prüft keine Facility-Existenz und invalidiert keine `valuation_snapshots`.
  - `validFrom` wird nur auf Länge 10 geprüft (kein ISO-Datumsformat); `UpsertLendingFactor` prüft Datum ebenfalls nur per Länge.
  - `UpsertReportedSnapshot` nutzt `parseZeroable` für Reserven/Beschränkungen (ungültige Zahlen werden still 0,00), und bei ungültigem Datum (`len != 10`) wird still das heutige Datum gesetzt. Keine Snapshot-Invalidierung.
- **Empfehlung**: `RETURNING` verwenden oder ID nach Upsert lesen; Validierung analog Lending-Faktor; alle Kredit-Endpunkte invalidieren betroffene Snapshots (bzw. Entfernung des Kreditblocks aus dem gecachten Summary, siehe H-08); Fehler als `ValidationError` melden; Tests für Konflikt-Updates.

### M-05 — Weitere Modelllücken in Kredit/Beleihung
- **Art**: Bug/Risiko (Code bestätigt)
- **Datei**: `internal/credit/service.go:333-368`, `:421-720`, `:1080-1110`, `:1236-1248`
- **Beobachtung**:
  - `getPrimaryFlatexFacility` nutzt `WHERE provider='FLATEX' LIMIT 1` ohne `ORDER BY` – bei mehreren Flatex-Facilities nicht deterministisch.
  - `GetCollateral` verarbeitet nur `POSITION`-Beine der zugeordneten Kollateralkonten. Ein als Kollateral zugeordnetes Flatex-**Cash**-Konto (`account_type IN ('DEPOT','CASH')` erlaubt) wird nie bewertet; Cash-Sicherheiten fehlen kommentarlos.
  - `latestReportedSnapshot` liefert den letzten Snapshot `as_of <= date` ohne Verfall/Alterung; offene Order-Reserven aus Monaten alten Meldungen mindern dauerhaft den Kreditrahmen, ohne Warnung bei veralteter Meldung.
  - `classifyRiskStatus` liefert `CRITICAL`, wenn `available.IsZero()` – auch bei Kreditlinie 0, Kredit 0 und Kollateral 0 („kein Kredit eingerichtet“ erscheint als kritisch).
  - Krypto-Ausschluss ist im Kollateralpfad zusätzlich zur DB-Absicherung nur teilweise explizit geprüft (Positionen werden primär über zugeordnete Konten/Accounttyp gefiltert); Positivtests decken das ab, sollten aber als Invariante im Code sichtbar sein.
- **Empfehlung**: Facility deterministisch sortieren (z. B. jüngste/aktive); Cash-Kollateral explizit bewerten oder Kontotyp einschränken und dokumentieren; Snapshot-Alter als Warnung/Status; Nullfall in `classifyRiskStatus` separat behandeln (`NO_CREDIT_FACILITY`/`SAFE`); Tests für Cash-Kollateral, alte Broker-Snapshots, 0/0-Facility.

### M-06 — Trade-Simulator: CASH-Finanzierung ignoriert Cash-Bestand und Gebühren; ungültige Fee wird 0
- **Art**: Bug (Code bestätigt)
- **Datei**: `internal/credit/simulator.go:272-284`, `:342-389`, `:408`
- **Beobachtung**:
  - `feeDec := parseZeroable(req.FeeEUR)` – eine syntaktisch ungültige Gebühr wird stillschweigend 0,00 EUR.
  - Bei `fundingSource = CASH` wird weder geprüft, ob ausreichend Flatex-Cash vorhanden ist, noch fließen die Gebühren in die Betrachtung ein (Kauf: `creditDelta = 0`, Cash-Abfluss wird nicht modelliert; Verkauf: Cash-Zufluss ohne Gebühr). „Feasible“ kann `true` sein, obwohl das Cash-Konto überzogen würde.
  - `feasible := !availAfter.IsNegative()` gilt auch bei `availableAfter == 0` als darstellbar (Grenzfall, bewusste Semantik dokumentieren).
  - SELL mit `fundingSource = CREDIT` reduziert den Kreditsaldo um den Nettoerlös – wirtschaftlich plausibel, sollte aber bei fehlender Kreditlinie/Negativsaldo geklärt und getestet werden.
- **Empfehlung**: Strenge Dezimalvalidierung für Fee (0..N); Cash-Finanzierung gegen verfügbaren Cash-Bestand/Funding-Konto rechnen und Gebühren einbeziehen; Feasible um Cash-Fehlbetrag erweitern; Tests für ungültige Fee, CASH-Kauf ohne Deckung, CASH-Verkauf mit Gebühr.

### M-07 — Globale Cutover-Policy greift nicht; Migrationsplan meldet Backup „READY“ ohne Prüfung
- **Art**: Bug (Code bestätigt)
- **Datei**: `internal/imports/service.go:151-163`, `internal/imports/migration.go:197-199`
- **Beobachtung**: `source_cutover_policies.target_account_id` ist nullable (globale Policy), der Preview-Lookup verwendet aber `WHERE target_account_id = ? AND historical_source = ?` – eine Policy mit `NULL` wird nie gefunden. Damit greift die Cutover-Prüfung (`rec.TradeDate > cutoverDate`) bei global konfigurierten Policies stillschweigend nicht. `GetMigrationPlan` setzt den Checklistenpunkt `BACKUP` immer auf `READY`, ohne Existenz/Verifikation eines Backups zu prüfen.
- **Empfehlung**: Lookup `WHERE (target_account_id = ? OR target_account_id IS NULL)` mit Präferenz für kontospezifische Policy; Backup-Status an real vorhandenes verifiziertes Backup koppeln (sonst `ACTION_REQUIRED`). Tests für globale Policy und fehlendes Backup.

### M-08 — Frischer Git-Checkout baut Go-Binary nicht ohne Frontend-Build; veraltete tsbuildinfo eingecheckt
- **Art**: Reproduzierbarkeit/Tech-Schuld (bestätigt)
- **Dateien**: `web/embed.go:8`, `.gitignore` (`dist/`), `frontend/tsconfig.tsbuildinfo` (getrackt), `Dockerfile` (baut Frontend in Stage 1)
- **Beobachtung**: `git archive HEAD` enthält unter `web/` nur `embed.go`; `web/dist` ist gitignored. `go build ./...` schlägt im frischen Checkout fehl: `web\embed.go:8:12: pattern all:dist: no matching files found`. `go test ./...` ist ohne vorherigen `npm ci && npm run build` im Frontend nicht ausführbar. Der Docker-Build funktioniert (mehrstufig), die lokale Go-Entwicklung ist aber nicht selbsterklärend reproduzierbar. Zusätzlich ist `frontend/tsconfig.tsbuildinfo` mit 535 Bytes eingecheckt und enthält einen Verweis auf eine entfernte Datei (`src/data/syntheticportfolio.ts`). Nach Kopie eines gebauten `web/dist` in die temporäre Kopie liefen `go build ./...`, `go vet ./...` und `go test ./...` (api, coinbase, credit, money, valuation) erfolgreich.
- **Empfehlung**: Build-Reihenfolge in README/Entwicklerdoku und Makefile/Skripten festhalten (oder `web/dist`-Platzhalter mit klarer Fehlermeldung/`go:generate`), CI-Smoke-Test „frischer Checkout → Frontend-Build → Go-Build/Test“; `tsconfig.tsbuildinfo` aus Git entfernen und ignorieren.

### M-09 — API: Optimistic-Lock-Bypass bei Ansichten, fehlende Transfer-Idempotenz, untergefüllte Activity-Seiten
- **Art**: Bug (Code bestätigt)
- **Dateien**: `internal/api/server.go:296-317`, `internal/account/service.go:488-504`; `internal/api/server.go:539-551`; `internal/api/server.go:425-494`
- **Beobachtung**:
  - `handleUpdateView` behandelt `If-Match` als optional (`expectedVer = -1`); `UpdateSavedView` überspringt die Versionsprüfung bei `expectedVersion < 0`. Ein paralleles Update ohne Header überschreibt fremde Änderungen (im Gegensatz zu Portfolio-Update, das `If-Match` erzwingt).
  - `handlePostTransfer` ignoriert `Idempotency-Key` vollständig; ein Retry nach Timeout erzeugt einen zweiten Transfer.
  - `handleListActivities` übergibt `limit` an `ledger.ListActivities`, bevor nach Provider/View gefiltert wird → bei `scope=flatex`/`scope=view:<id>` können Seiten kleiner als `limit` sein oder Einträge fehlen (Pagination inkonsistent).
- **Empfehlung**: `If-Match` für View-Updates verpflichtend; `Idempotency-Key` analog zu Aktivitätsbuchungen implementieren (eigene Scope-ID); Filterung/Pagination in SQL oder Limit erst nach Filter anwenden; Tests für Parallel-Update, Transfer-Retry, gefilterte Seiten.

### M-10 — API-Härtung: Multipart-Größenbegrenzung, Backup-Pfad, Fehler-zu-500-Mapping
- **Art**: Risiko (Code bestätigt)
- **Dateien**: `internal/api/handlers_m3.go:77-108`, `internal/api/server.go:904-930`, `internal/api/server.go` (`handleVerifyBackup`, `handleCreateBackup`)
- **Beobachtung**:
  - Der Coinbase-CSV-Multipart-Handler ruft `r.ParseMultipartForm(10<<20)` ohne `http.MaxBytesReader` auf; die Gesamtanfragegröße ist nicht begrenzt und spillt große Uploads auf Platte/tmpfs (Container `/tmp` 64 MB, read-only Root). Die anschließende Datei wird mit `io.LimitReader(file, 10<<20)` gelesen – Dateien über 10 MiB werden **still gekürzt** statt abgelehnt.
  - `VerifyBackup`/`CreateBackup`-Endpunkte akzeptieren beliebige Verzeichnispfade (Pfadvalidierung eingeschränkt; Betrieb nur mit Token, dennoch Angriffsfläche bei Fehlkonfiguration).
  - `writeDomainError` gibt für jede unerwartete/DB-Constraint-Ausnahme 500 `INTERNAL_ERROR` ohne jegliches Logging zurück (im Repository ist kein `slog`-Aufruf vorhanden). Ursachen wie H-01 sind damit im Betrieb nicht diagnostizierbar.
- **Empfehlung**: `http.MaxBytesReader` und klare 413-Fehler; Überschreitung der Dateigröße ablehnen statt kürzen; Backup-Pfade auf konfigurierte Backup-Root einschränken oder per Env deaktivieren; strukturiertes Logging mit Request-ID und Fehlerklasse (ohne sensible Finanzdaten/Secrets).

### M-11 — Import-Adapter validieren Zahlen, Datum, Event-Typ und Settlement-Gleichung unzureichend
- **Art**: Bug (Code bestätigt)
- **Dateien**: `internal/imports/adapters.go:275-445` (`ParseParqetSyntheticCSV`, `parseZeroableDecimal`), `internal/coinbase/csv_parser.go` (CSV-Fallback), generisch `parseZeroable`-Muster
- **Beobachtung**:
  - `ParseParqetSyntheticCSV` prüft weder Datumsformat noch -reihenfolge, keine Whitelist der Event-Typen (beliebiger `eventType` wird `READY`, scheitert erst beim Commit am DB-CHECK → 500/abgebrochener Batch), keine Vorzeichenprüfung außer SELL-Normalisierung, keine Konsistenzprüfung `gross − fees − taxes = netCash`. `unitPrice`, `fee`, `tax` werden über `parseZeroableDecimal` bei ungültiger Syntax still 0. Unbekannte Asset-Klasse fällt auf `OTHER` zurück. Bei Fremdwährungs-Trade/Cash wird `GrossEUR` ungeprüft als Rohbetrag übernommen, während Beine pauschal mit `CashCurrency`/EUR etikettiert werden.
  - Der Coinbase-CSV-Fallback erkennt nur `"pending"` als nicht abgeschlossen; „cancelled“/„failed“-Zeilen gelten als completed. Malformed Subtotal/Fee/Total werden still 0; Subtotal/Fee/Total-Konsistenz wird nicht geprüft; `Abs()`-Normalisierung kann Vorzeichenfehler verdecken; Nicht-EUR-Assets werden wie in H-11 als EUR-Cash interpretiert.
  - Der Flatex-PDF-Adapter validiert zwar `Menge × Kurs = Kurswert` und Endbetrag, ist aber nur gegen synthetische Layouts getestet (IN-01).
- **Empfehlung**: Strikte Parser-Validierung (ISO-Datum + Plausibilität, Event-Typ-Enum, Vorzeichen, Dezimalformat ohne stilles 0, Settlement-Gleichung mit Rundungstoleranz, Asset-Klasse/Whitelist, Währungskonsistenz), Fehler als `UNSUPPORTED_FORMAT`/`PARSE_ERROR` mit Zeilennummer; Adapter-Tests mit Negativfällen; reale Formatnachweise IN-01/IN-02 getrennt davon führen.
- **Fehlende Regressionstests**: Siehe Abschnitt 10 (Importe/Coinbase-CSV).

---

## 7. Niedrige Befunde

### L-01 — SPA-Fallback liefert `index.html` (200) für fehlende `/assets/*`
- **Art**: Bug (Code bestätigt) – `internal/api/server.go:857-887`. Fehlt ein JS/CSS-Chunk, wird HTML mit Status 200 ausgeliefert; Browserfehler werden maskiert (MIME-Fehler statt 404), Service-Worker-/Cache-Fehler schwerer diagnostizierbar.
- **Empfehlung**: Für `/assets/`-Präfixe und Pfade mit Dateiendung echte 404 liefern; Fallback nur für Navigationsrouten ohne Punkt. Test.

### L-02 — Sicherheitsheader/Beobachtbarkeit unvollständig
- **Art**: Verbesserung – `internal/api/server.go:183-211`. Vorhanden: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`, `Cache-Control: no-store` auf `/api/`. Es fehlen CSP (insbesondere für die React-PWA), `Permissions-Policy`, HSTS (über Tailscale/Proxy zu setzen), Validierung des zurückgespiegelten `X-Request-Id` (beliebiger Header wird übernommen), JSON-405 bei falscher Methode. Empfehlung: Header ergänzen, Request-ID auf sicheres Format begrenzen oder neu erzeugen, Methodenfehler als Problem-JSON.

### L-03 — Dezimal-Parsing akzeptiert wissenschaftliche Notation und mehrdeutige deutsche Formatierung
- **Art**: Risiko – `internal/money/money.go:48-112`. `money.Parse` nutzt `apd.NewFromString`, akzeptiert damit `1e3`, beliebige Skalen und Vorzeichen ohne Kontextprüfung; `ParseGermanOrISO` behandelt `"1.234"` ohne Komma als ISO-Dezimalzahl (1,234) statt als Tausenderformat (1.234), was bei manueller Eingabe zu Faktor-1000-Fehlern führen kann. Empfehlung: Eingabevalidierung je Endpunkt (Skala, Bereich, keine Exponentialnotation), UI-Eingabeparser mit klarer Regel/Feedback, Tests.

### L-04 — EUR-only-Beschränkungen an mehreren Stellen
- **Art**: Technische Schuld – `internal/valuation` (`GetIncome`, konsolidierte Cashflows EUR-only), `internal/credit/service.go` (`queryPortfolioGrossAndNet`), `internal/coinbase`. Nicht-EUR-Bestände werden außerhalb der Kernbewertung teilweise ignoriert oder pauschal als EUR behandelt (siehe H-11/M-01). Empfehlung: Dokumentierte Währungsstrategie und konsistente Fehler-/Statusführung für Fremdwährung.

### L-05 — Stale getrackte `frontend/tsconfig.tsbuildinfo`
- **Art**: Hygiene – 535 Bytes, verweist auf entfernte Datei `src/data/syntheticportfolio.ts`. Entfernen und in `.gitignore` aufnehmen (siehe M-08).

### L-06 — Keine Testdateien für zentrale Domänenpakete
- **Art**: Technische Schuld – Testdateien existieren nur für `api` (M1–M4-Integration), `coinbase`, `credit`, `money`, `valuation`; nicht für `ledger`, `costbasis`, `imports`, `backup` (nur indirekt über API-Test), `db`, `account`, `marketdata`, `domain`, `seed`. Die aufgedeckten Bugs C-01 bis C-04, H-01, H-02, H-12 wären durch paketnahe Tests aufgefallen. Siehe Abschnitt 10.

### L-07 — Stress-Presets existieren im Produktionsbetrieb nicht
- **Art**: Beobachtung/Tech-Schuld – `internal/seed/synthetic.go:511-533` legt die vier Presets nur beim synthetischen Dev-Seed an (`OPENPORTFOLIO_SEED_SYNTHETIC=true` + Development). In einer produktiven, leer migrierten DB hat das Risk Center keine Presets; das ist ggf. gewollt, sollte aber in Doku/UI klar sein (Presets nur Demo) oder per Migration/UI „Reset auf Standard“ bereitgestellt werden.

### L-08 — Positionsdetail: Kurs-Historie ab 2020, Aktivitäten auf 200 ungefiltert begrenzt
- **Art**: Verbesserung – `internal/api/server.go:628-629`: `ListPriceSeries(..., "2020-01-01", ...)` und `ListActivities(ctx, "", 200)` ohne Konto-/Instrumentfilter. Bei umfangreicher Historie werden Aktivitäten unvollständig/irrelevant angezeigt. Empfehlung: Zeitraum und Limit als Parameter, Filterung auf Instrument/Konto.

---

## 8. Bestätigt funktionsfähige Schutzmechanismen (Positivbefund)

Diese Punkte wurden geprüft und funktionieren wie dokumentiert:

- **Exakte Dezimalarithmetik im Kern**: `money.Decimal` auf `apd/v3` mit Präzision 34, expliziten Rundungsregeln und kanonischen Dezimalstrings in SQLite (`TEXT` in STRICT-Tabellen); Ledger, FIFO, TWR und Kreditmodell rechnen dezimal (Ausnahme: XIRR, H-06).
- **Transaktions- und PRAGMA-Setup**: Getrennte Write-/Read-Pools (Write `MaxOpenConns(1)` + `_txlock=immediate`, Read 4), PRAGMAs (`foreign_keys=ON`, `busy_timeout=5000`, `synchronous=FULL`, `journal_mode=WAL`, `wal_autocheckpoint=1000`, `temp_store=MEMORY`) pro Verbindung via DSN und Verifikation (`journal_mode`, `foreign_keys`, `synchronous`) in `db.Open` (`internal/db/sqlite.go:53`, `:78`, `:110-154`).
- **Migrationsintegrität**: Versionierte, eingebettete SQL-Migrationen mit SHA-256-Checksummenprüfung bereits angewandter Migrationen (`internal/db/sqlite.go:278-350`).
- **Unveränderliches Ledger mit Storno+Ersatz**: Original wird `REVERSED` (Beine unverändert), Reversal-Event mit negierten Beinen; FIFO-Rebuild und Snapshot-Invalidierung in derselben Schreibtransaktion; Idempotenzschlüssel für Aktivitäten/Revisionen; Unique-Constraint für aktive externe Referenzen. (Verbleibende Lücken: C-02, H-01.)
- **Coinbase-Kollateralisolation**: DB-Trigger/CHECKs verhindern Flatex-Kollateral auf Coinbase-Konten; Domain-seitiger Ausschluss in `GetCollateral` (`excludedPositions` 0,00 €), Krypto-Simulationsablehnung (`COINBASE_COLLATERAL_FORBIDDEN`); synthetische Tests decken das ab.
- **Import-Idempotenz auf Einzel-Request-Ebene**: Idempotency-Key mit Request-Hash für `CommitBatch`, Versionsprüfung, Determinismus der Vorschau, keine externen Originalbelege im Repo; Parqet-Format transparent als unverifiziert markiert (`format_verified=0`).
- **Backup-Grundmechanik**: `VACUUM INTO`, `PRAGMA integrity_check`/`foreign_key_check`, SHA-256, Manifest, atomarer Verzeichnis-Rename, Checkpoint-Truncate; Verifikation von DB und Receipt-Hashes. (Lücken: H-09.)
- **Container-Härtung**: Non-Root `10001:10001`, `read_only: true`, `cap_drop: ALL`, `no-new-privileges`, `tmpfs /tmp` mit `noexec,nosuid,size=64m`, Loopback-Portbindung, Ressourcenlimits, mehrstufiger Build ohne Node in der Laufzeit, `CGO_ENABLED=0`.
- **PWA/Service-Worker**: Nur statische Assets im Precache; `navigateFallback`-Denylist für `/api/`, `/mcp`, `/healthz`; kein Runtime-Caching von Finanzdaten; `Cache-Control: no-store` für API-Antworten.
- **API-Grundschutz**: `DisallowUnknownFields`, 2-MiB-Limit für JSON, Konstantzeit-Tokenvergleich, Produktions-Startverweigerung ohne Token, restriktive Dateigrößenlimits für `/imports`, keine Secrets/realen Finanzdaten im getrackten Bestand gefunden (`.gitignore`/`.dockerignore` schließen `data/`, Secrets, Belege aus).
- **Stornierungen im Performance-Fluss**: Externe Flüsse zählen nur `POSTED`-Events; stornierte Originale (Status `REVERSED`) werden nicht als Fluss gezählt.

---

## 9. Offene reale Integrationsnachweise (IN/TD) und Review-Einordnung

| ID | Gegenstand | Stand laut HANDOFF | Bewertung im Review |
|---|---|---|---|
| **IN-01** | Reale österreichische Flatex-PDF-Layouts (Kauf, Verkauf, Sparplan, Ausschüttung mit Agio/KESt/Quellensteuer, Storno, Zins-/Kreditbeleg) | Nicht mit privaten Belegen abgeglichen; unbekannte PDFs → `UNSUPPORTED_FORMAT` | **Offen / Freigabeblocker.** Parser ist nur gegen synthetische Layouts getestet; reale Layouts können abweichen. Zusätzlich Parser-Validierungslücken (M-11). Kein Produktivimport ohne Test mit echten, lokal außerhalb des Repos gehaltenen Belegen. |
| **IN-02** | Reales historisches Parqet-Exportformat | Unverifiziert (Basistarif); nur synthetisches `parqet-synthetic-example-v0` | **Offen.** Adapter verlangt exaktes Marker-Format; reale Exporte werden abgelehnt. Solange nicht verifiziert, bleibt Parqet-Import eine Mechanik-Demo, kein Produktfeature. |
| **IN-03** | Produktentscheidung Kostenbasis FIFO_V1 vs. gleitender Durchschnitt | FIFO_V1 aktiv; Entscheidung vor M2 vorgesehen | **Fachlich offen zu bestätigen.** Technisch ist FIFO implementiert, aber mit As-of-Fehler (C-01), Los-ID-Nichtdeterminismus und fehlender SPLIT-Behandlung (M-03). Entscheidung schriftlich einholen. |
| **IN-04** | Reale Flatex-Kreditvertragsregeln (Limit, Beleihungssätze, Kappungen, Zinsen, Schwellen) | Modell umgesetzt; unbestätigte Regeln als `UNCONFIRMED_MODEL` markiert | **Offen.** Alle Seeds/Beispiele sind synthetisch/unbestätigt. Zusätzlich weicht `/summary` mit 60-%-Fallback vom M4-Vertrag ab (H-08). Erst nach Bestätigung der Vertragsparameter und Entfernung der Fallbacks produktiv nutzbar; Risikostatus-Schwellen (65/85) sind Annahmen. |
| **IN-05** | Coinbase API-Leseabdeckung (App Track vs. Advanced Trade Fills, Rewards, Transfers, CSV-Fallback) | Read-Only-Adapter, CSV-Fallback, Sync/Abgleich auf synthetischen Fixtures; Live-API-Scope offen | **Offen und im Code nicht funktionsfähig** (H-10): HTTP-Client ist Stub ohne Auth/Signing/Pagination, Produktions-Wiring konfiguriert ihn nicht. Muss vor jedem Live-Einsatz entschieden/umgesetzt werden; bis dahin nur CSV-Fallback mit klarer Kennzeichnung. |
| **IN-06** | Market Monitor & historische EUR-Kurs-/FX-Quellen | Vorprüfung dokumentiert; konkreter Feed-Abgleich auf DS423+ offen | **Offen.** Auflösungslogik hat Risiken (M-02); ohne realen Feed-Nachweis sind Kurse/FX nur synthetisch. Lizenz-/Quellenprüfung vor Produktivbetrieb nötig. |
| **IN-07** | Synology DS423+ Hostprüfung (DSM, Container Manager, RAM, Tailscale Serve, verschlüsseltes Off-NAS-Backup) | Für M5 vorgesehen | **Offen; M5-Blocker.** Keine NAS-Änderungen im Review vorgenommen. Zudem fehlt Off-NAS-Backup-Verfahren (ADR-0006) und Restore-Test auf isolierter Instanz; H-09 muss vorher behoben sein. |
| **IN-08** | OpenClaw / Worker-MCP Streamable-HTTP-Kompatibilität | Für M6 vorgesehen | **Offen; nicht M5-blockierend.** MCP-Endpunkt `/mcp` existiert im selben Binary; externe Agent-Anbindung bleibt Folgepaket. |
| **TD-01** | Single-User-Auth als optionaler Bearer-Token-Guard; Cookie-Session + CSRF sollen in M5 folgen | M5 | **Bestätigt und akut (H-04).** Solange weder Frontend-Token noch Cookie-Session existieren und Compose auf `development` defaultet, ist weder ein sicherer noch ein benutzbarer Produktivbetrieb möglich. Vor Tailnet-Betrieb umsetzen. |
| **TD-02** | Windows-lokale `-race`-Ausführung benötigt `gcc`; Linux-`-race` per Docker-Skript | Dokumentiert | **Akzeptiert.** Reproduzierbarkeits-Hinweis; im Review wurden Tests ohne `-race` in der temporären Kopie ausgeführt. `-race` in Linux-CI beibehalten. |

---

## 10. Fehlende Regressionstests

Die folgenden Tests fehlen und sollten mit den jeweiligen Fixes ergänzt werden (jeweils als echte SQLite-Integrationstests mit synthetischen Daten, deterministisch):

**Ledger (`internal/ledger`)**
- Tabellengetriebene Negativfälle: unbekannter Event-Typ, unbekannte Leg-Rolle, negative DEPOSIT/WITHDRAWAL-Vorzeichen, falsche Beinanzahl, gemischte Währungen, ungültiges Datumsformat.
- `CREDIT_DRAW`/`CREDIT_REPAY`: ohne Kreditkonto, Kreditkonto mit falschem Kontotyp, invertierte Richtung, falsche Währung, Netto≠0.
- Transfer: Storno nur eines Beins wird abgelehnt; vollständiges Gruppen-Storno; Idempotenz; paralleles Storno (Race).
- Event-Constraint-Fehler werden als 422 `ValidationError` klassifiziert, nicht 500; Unique-Fehler werden nicht pauschal als Duplikat fehlklassifiziert.

**Costbasis/Valuation (`internal/costbasis`, `internal/valuation`)**
- Historische FIFO-Bewertung mit Verkauf nach Stichtag (C-01), Teilverkauf über mehrere Lose, Storno mit Stichtagsvergleich.
- >120 Kurstage mit externem Fluss an nicht gesampeltem Tag (TWR=0, XIRR korrekt).
- Unquoted Position/Fremdwährungs-Cash in Performance und Summary (Status/GAP, kein künstlicher Return).
- XIRR-Golden-Cases in Dezimalarithmetik inkl. mehrerer Nullstellen, negativer Renditen, Abbruchgrenzen.
- Snapshot-Parallelität: Invalidierung zwischen Lesen und Speichern; Speicherfehler; Kredit-Snapshot-Invalidierung bei Broker-Snapshot, Zinssatz, Facility, Kollateralzuordnung.
- Kein 60-%-Fallback: `/summary`-Kreditblock == `GetCreditRisk`/`GetCollateral` (Bit-Identität) mit 0 Faktoren, 1 Faktor, Teilfaktoren, Broker-Reserven.
- Gleiche-Tag-Lose deterministisch nach mehreren Rebuilds; SPLIT-Verarbeitung oder explizite Ablehnung; Gebührenzuordnung bei mehreren Instrumenten.

**Importe (`internal/imports`)**
- TOCTOU: zwei Vorschauen gleicher Datei, beide Commits → genau eine Buchung.
- Preview → Commit → erneuter Commit; externe Referenz zwischen Preview und Commit eingefügt.
- Globale Cutover-Policy (`target_account_id IS NULL`) greift; Backup-Checklistenpunkt ohne Backup nicht `READY`.
- Parqet-CSV mit ungültigem Datum, unbekanntem Event-Typ, inkonsistenter Netto-/Brutto-/Gebühren-Gleichung, Fremdwährung → validierungsfehler statt READY/500.
- PDF-Parser mit synthetischen Negativfällen (Größenlimit, Zeitüberschreitung, kaputtes PDF).

**Coinbase (`internal/coinbase`)**
- Zwei identische Same-Day-Trades mit unterschiedlichen externen IDs → beide importiert (C-04).
- API/CSV-Quellenüberlappung → Dublette/Konflikt statt stillem Verwerfen; paralleler Sync-Race.
- Reconcile-Statusmatrix (delta 0/pending>0 usw.); Pending-Settlement nur für gleichen Provider/Account.
- USDC/BTC-Deposit ohne EUR-Cash-Buchung; Krypto-Transfer mit Fee; BUY/SELL/SWAP mit NetEUR-Abweichung.
- CSV-Fallback: pending/failed/cancelled, kaputte Zahlen, Inkonsistenz Subtotal/Fee/Total.
- HTTP-Client gegen `httptest.Server`: Authentifizierung/Signatur, Pagination/Cursor, Balances, Fehlerstatus (sobald IN-05 umgesetzt).
- Cursor-/Watermark-Verhalten bei PENDING-Transfers.

**Kredit (`internal/credit`)**
- Upsert-Konflikt liefert gespeicherte ID; ungültige RuleSource/ValidFrom/ValidTo → 422.
- Kredit-Historie >60 Daten inkl. Ereignistag; INTEREST mit mehreren Beinen; stornierte Zins-/Gebührenbuchungen; Reserven in History vs. Risk.
- Cash-Kollateral, alte Broker-Snapshots, 0/0-Facility-Status.
- Trade-Simulator: ungültige Fee, CASH-Finanzierung ohne Deckung/mit Fee, SELL-Grenzfälle.
- Lending-Faktor-Historie mit Venue-Präferenz und Stichtag.

**Backup (`internal/backup` + Integrationstest)**
- Vollständiger Roundtrip DB + Receipts + Config inkl. `VerifyBackup`; Tampering an Config-Datei wird erkannt.
- Post-Restore-Verifikationsfehler lässt alten DB-Stand intakt (Rollback); `-journal` wird entfernt.
- Fehlende konfigurierte Receipts/Configs → Fehler statt stiller Teilbackup.

**API/Security/Reproduzierbarkeit**
- Production-Modus ohne Token verweigert Start; Compose-Default sicher; Frontend-Auth-Flow (Token oder M5-Cookie+CSRF mit Negativtest).
- `PUT /views/{id}` ohne `If-Match` → 412/409; `POST /transfers` mit demselben `Idempotency-Key` → nur ein Transfer; `activities?scope=flatex&limit=N` liefert deterministisch gefüllte Seiten.
- Multipart-Upload über Gesamtlimit → 413, keine stille Kürzung; unbekannte `/assets/*` → 404; `X-Request-Id`-Validierung; strukturiertes Fehler-Logging.
- CI-Smoke-Test „frischer Checkout → Frontend-Build → Go-Build/Vet/Test/Docker-Build“.
- UI/Playwright: Stichtag = heute (gemockte Zeit) bzw. gewähltes Datum; Datumsauswahl wirkt auf alle neu geladenen Abfragen.

---

## 11. Priorisierter Aktionsplan

### P0 — Vor jeder M5-/Produktivfreigabe (zwingend)

1. **Ledger-Integrität wiederherstellen** (C-02, H-01)
   - Paarweises Transfer-Storno bzw. Ablehnung von Einzel-Storni; vollständige Validierungstabelle je Event-Typ inkl. CREDIT_DRAW/REPAY, Währungen, Vorzeichen, Datumsformat; DB-Fehler klassifizieren; Negativtests.
2. **Historische Bewertung und Performance korrigieren** (C-01, H-02, H-03, H-06)
   - Stichtags-FIFO inkl. realisiertem PnL; keine Fluss-Verluste durch Sampling; PARTIAL als GAP; XIRR dezimal und robust; Golden Cases.
3. **Dubletten- und Importintegrität** (C-03, C-04)
   - Dublettenprüfung in `CommitBatch` innerhalb der Schreibtransaktion; Coinbase externe ID priorisieren, Fingerprint nur gezielt, Dedup+Insert atomar; Test parallele Vorschauen/Syncs.
4. **Produktions-Auth und Stichtag-fähige UI** (H-04, H-05)
   - Compose fail-closed; Auth-Konzept umsetzen (M5-Cookie+CSRF oder Interim-Token mit UI); `DEFAULT_AS_OF` durch heutiges/gewähltes Datum ersetzen.
5. **Coinbase-Buchungsfehler und Abgleich** (H-11, H-13)
   - Nicht-EUR-Assets nicht als EUR-Cash buchen; Transfergebühren; Reconcile-Status korrigieren; Pending-Updates eingrenzen; Tests.

### P1 — M5-Blocker bzw. unmittelbar danach

6. **Backup/Restore gemäß ADR-0006 vervollständigen** (H-09): Config-Hash-Verifikation, Receipts/Config-Restore, Rollback, `-journal`, Integrationstest.
7. **Coinbase-Live-Client entscheiden/umsetzen** (H-10, IN-05): Implementierung mit Auth/Pagination inkl. `httptest`-Tests oder explizite CSV-only-Stillsetzung.
8. **Kreditmodell vereinheitlichen** (H-08, H-12, M-04, M-05, M-06): eine Domain-Quelle für `/summary` und `/credit/*`, 60-%-Fallbacks entfernen, Kredit-Historie korrigieren, Upsert-IDs/Validierung/Invalidierung, Broker-Snapshot-Alter, Simulator-Cashfinanzierung.
9. **Snapshot-TOCTOU schließen** (H-07): Revisionsprüfung beim Speichern, Fehler nicht ignorieren.
10. **Marktdaten/FIFO-Determinismus** (M-02, M-03): Venue-/FX-Auswahl, unveränderliche Revisionen, Los-Sortierung, SPLIT, Gebührenzuordnung, Swap-PnL.

### P2 — Qualität, Härtung, Dokumentation

11. **Weitere API-Fixes** (M-09, M-10, L-01, L-02): `If-Match`-Pflicht für Views, Transfer-Idempotenz, Activity-Pagination, Multipart-Limit/413, Backup-Pfadbegrenzung, Logging, Security-Header, SPA-404, Request-ID-Validierung.
12. **Validierung/Importe** (M-07, M-11): globale Cutover-Policy, Backup-Checklistenpunkt, strenge Adapter-Validierung, reale Formatnachweise IN-01/IN-02 (mit privaten Belegen außerhalb des Repos).
13. **Testabdeckung und Reproduzierbarkeit** (M-08, L-05, L-06): paketnahe Tests gemäß Abschnitt 10, CI-Smoke-Test frischer Checkout, `tsbuildinfo` entfernen, Build-Doku/Makefile.
14. **Hygiene** (L-03, L-04, L-07, L-08): Dezimal-Eingabeparser, Währungsstrategie, Preset-Doku, Positionsdetail-Parameter.
15. **Offene Nachweise schließen**: IN-01, IN-02, IN-03, IN-04, IN-06 fachlich mit Betreiber; IN-07 auf NAS (nach Freigabe, nicht Teil dieses Reviews); TD-01 mit M5-Auth; IN-08 in M6.

**Aufwandsschätzung (grob, kosteneffizient):** P0 ist der kritische Pfad und umfasst überwiegend gezielte Korrekturen in bestehenden Dateien plus Regressionstests (kein Redesign). P1 schließt die Lücke zwischen „korrekt“ und „produktionsfähig“ (Restore, Coinbase-Scope, Kreditkonsistenz). P2 ist schrittweise Härtung und Testnachzug. Die Architektur selbst muss nicht geändert werden.

---

## 12. Anhang: Reproduktion im Review

- Temporäre Kopie per `git archive HEAD` erstellt und mit einem gebauten `web/dist` ergänzt; dort `go build ./...`, `go vet ./...`, `go test ./...` erfolgreich (Bestandstests: `internal/api` 1,412 s, `internal/coinbase` 0,254 s, `internal/credit` 0,683 s, `internal/money` 0,203 s, `internal/valuation` 12,648 s).
- Zusätzliche isolierte Testpakete (nur in der temporären Kopie, danach gelöscht):
  - `internal/reviewrepro/repro_test.go`: `TestLedgerInvariantGaps`, `TestTransferHalfReversalCreatesValue`, `TestHistoricalValuationUsesCurrentFIFO`, `TestPerformanceSamplingDropsFlows`, `TestPerformanceUsesPartialValuationAsValid`, `TestCreditSummarySnapshotStaleAfterBrokerSnapshot`, `TestImportTOCTOUCommitsDuplicates`.
  - `internal/coinbase/review_repro_test.go`: `TestReviewReconcilePendingWithZeroDeltaReportsMatched`, `TestReviewCoinbaseDropsDistinctIdenticalSameDayTrades`, `TestReviewCoinbaseNonEURDepositBookedAsEUR`, `TestReviewCoinbaseDuplicateGapDepositIgnored`.
- Ausführung: `go test ./internal/reviewrepro -v` und `go test ./internal/coinbase -run Review -v`. Alle Tests liefen mit synthetischen Daten gegen temporäre SQLite-Dateien; keine Netzwerkzugriffe, keine NAS-/Produktivdaten.
- Der produktive Arbeitsbaum wurde nicht verändert; die temporären Verzeichnisse wurden entfernt. Einzige neue Datei im Repository ist dieser Bericht (`docs/reviews/m0-m4-independent-review.md`).
