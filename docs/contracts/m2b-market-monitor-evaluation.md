# M2b · Bewertung OpenClaw Market Monitor & Marktdaten-Architektur

Stand: 2026-12-11 · Meilenstein M2b

## 1. Prüfstand OpenClaw Market Monitor (nur lesend, keine Änderungen)

- **Beobachtung im lokalen Entwicklungs-Workspace:** Im Projektverzeichnis sowie auf der lokalen Windows-Entwicklungsmaschine liegt kein Quellcode, kein OpenAPI-/Schema-Vertrag und kein lokaler Endpunkt des bestehenden OpenClaw Market Monitors vor (der Dienst läuft getrennt auf der Synology DS423+, an der ohne Freigabe keine Abfragen oder Änderungen durchgeführt werden).
- **Konsequenz (IN-06):** Die reale Abdeckung des Market Monitors (ISIN-Mapping, historische Tageskurse für Xetra / Börse Stuttgart, EZB-FX, Krypto-Wochenendkurse, Corporate Actions, Lizenz) bleibt bis zur lesenden Abnahme im Tailnet (M5/M6 oder bei expliziter Freigabe) ein dokumentierter offener Integrationsnachweis.
- **Unabhängigkeitsgarantie:** OpenPortfolio bleibt zu 100 % eigenständig. Sämtliche historischen Bewertungen lesen ausschließlich aus den lokal persistierten SQLite-Tabellen (`instrument_listings`, `price_quotes`, `fx_quotes`) mit vollständiger Provenienz (Quelle, Handelsplatz, Währung, `observed_at`, `fetched_at`, Revision). Ein künftiger Market-Monitor-Adapter implementiert lediglich das optionale, entkoppelte Go-Interface `marketdata.QuoteProvider`.

## 2. Verbindliche EUR-Handelsplatz-Priorisierung

Bei mehreren verfügbaren Notierungen für ein Instrument am oder vor dem Stichtag `asOfDate` wählt OpenPortfolio deterministisch nach folgender Rangfolge:

| Priorität | Handelsplatz (`venue`) | Währung | Einsatzbereich |
| --- | --- | --- | --- |
| 10 | `XETRA` (`XETR`) | EUR | Primärreferenz für liquide ETFs, Aktien und ETCs |
| 20 | `XSTU` (Börse Stuttgart) | EUR | Zweite EUR-Referenz, insbesondere für österreichische/deutsche Privatanleger-ETFs, Anleihen und Nebenwerte |
| 30 | `GETTEX` / `XETR_ALT` / sonstige EUR-Plätze | EUR | Fallback innerhalb EUR ohne FX-Umrechnung |
| 40 | `COINBASE_SPOT` | EUR (bevorzugt) / USD | 24/7-Kryptonotierungen inkl. Wochenenden (UTC-Tagesabschluss) |
| 50 | Fremdwährungs-Heimatbörse (`NASDAQ`, `NYSE`, …) | USD / CHF / GBP … | Nur mit gültigem historischem FX-Kurs (`fx_quotes`, z. B. `ECB_FX`) am oder vor `asOfDate` |

## 3. Aktualitäts-, Lücken- und Invalidierungsregeln

- **Keine stillen Ersatzwerte:** Fehlt ein gültiger Kurs (oder bei Fremdwährung der zugehörige FX-Kurs), bleibt der Positionswert `null` (`quoteQuality = MISSING`), niemals stillschweigend `0`. Der Gesamtstatus wird auf `PARTIAL` bzw. `MISSING` mit explizitem `missingCount` gesetzt.
- **Handelskalender-Frischegrenzen:**
  - Wertpapiere (`ETF`, `EQUITY`, `ETC`, `BOND`): Alter `0–4 Kalendertage` = `CURRENT` (deckt Wochenenden & verlängerte Börsenfeiertage ab); `> 4 Kalendertage` = `STALE` (explizit markiert, kein stilles Verstecken).
  - Krypto (`CRYPTO`, 24/7): Alter `0–1 Kalendertag` = `CURRENT`; `> 1 Kalendertag` = `STALE`.
- **Deterministische Snapshot-Invalidierung:** Jede neue/korrigierte Ledger-Buchung (inkl. Storno/Ersatz) sowie jeder neue/revidierte Kurs oder FX-Satz für Datum `D` invalidiert atomar in derselben Transaktion sämtliche gespeicherten `valuation_snapshots` mit `as_of_date >= D`.
