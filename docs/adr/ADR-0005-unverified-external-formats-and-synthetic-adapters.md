# ADR-0005: Umgang mit ungeprüften Drittformaten (Flatex AT & historischer Parqet-Export)

- **Status:** Angenommen
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

In Phase 1 lagen keine realen österreichischen Flatex-PDF-Belege und kein realer Parqet-Export im Repository vor (Parqet-CSV-Export war im Basistarif gesperrt; private Belege gehören nicht ins Repository). Dennoch müssen die Import-Pipeline, PDF-Extraktion, Vorschau, Dublettenprüfung, Cutover-Mechanik und atomare Übernahme in M1 belastbar entwickelt und getestet werden.

## Entscheidung

1. **Keine erfundenen „bestätigten“ Produktspezifikationen:**
   - Weder ein reales Flatex-AT-PDF-Layout noch ein reales Parqet-Exportformat wird als bestätigt behauptet.
2. **Explizit gekennzeichnete synthetische Referenzadapter in M1:**
   - `FLATEX_PDF` (`parserVersion = flatex-at-synthetic-v1`): Lokale PDF-Textextraktion mittels **Apache PDFBox** ohne externe Konvertierungsdienste. Erkennt die dokumentierten synthetischen Kauf-, Verkaufs- und Dividendenbelege. Unbekannte oder unlesbare PDFs liefern deterministisch `UNSUPPORTED_FORMAT` oder `PARSE_FAILED` samt strukturiertem Befund — niemals stille Teil- oder Fehlinterpretationen.
   - `PARQET_HISTORICAL_SYNTHETIC` (`parserVersion = parqet-synthetic-example-v0`, explizit als **unbestätigtes Beispielformat** gekennzeichnet): Implementiert den historischen Import- und Cutover-Vertrag (inklusive Überlappungsabgleich gegen Flatex-PDFs und Saldenkontrolle) anhand synthetischer CSV-Testdateien.
3. **Aktivierung realer Formate erst nach Nachweis:**
   - Sobald der Eigentümer reale Belegstrukturen oder einen freigegebenen historischen Export außerhalb des Repositories prüft und Feldzuordnungen dokumentiert, werden diese als neue versionierte Parser-Profile (`flatex-at-v1`, `parqet-export-v1`) neben den synthetischen Profilen ergänzt und mit anonymisierten synthetischen Abbildern getestet.

## Konsequenzen

- **Positiv:** Die gesamte Import-, Cutover-, Konflikt- und Commit-Architektur ist bereits in M1 vollständig getestet und produktionsnah, ohne falsche Annahmen über ungesehene Exportformate einzubauen.
- **Negativ:** Vor der ersten produktiven Migration privater Daten ist der explizite Abgleich gegen reale Belege/Exporte erforderlich (in `docs/contracts/m0-open-integration-proofs.md` und `HANDOFF.md` geführt).
