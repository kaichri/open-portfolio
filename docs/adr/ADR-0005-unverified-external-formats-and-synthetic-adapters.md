# ADR-0005: Umgang mit ungeprüften Drittformaten (Flatex AT & historischer Parqet-Export)

- **Status:** Angenommen (aktualisiert auf On-Demand `pdftotext` + gekapseltes Go-Interface am 2026-12-11)
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

In Phase 1 lagen keine realen österreichischen Flatex-PDF-Belege und kein realer Parqet-Export im Repository vor (Parqet-CSV-Export war im Basistarif gesperrt; private Belege gehören nicht ins Repository). Dennoch müssen Import-Pipeline, lokale PDF-Textextraktion, Vorschau, Dublettenprüfung, Cutover-Mechanik und atomare Übernahme in M1 belastbar entwickelt und getestet werden.

## Entscheidung

1. **Keine erfundenen „bestätigten“ Produktspezifikationen:**
   - Weder ein reales Flatex-AT-PDF-Layout noch ein reales Parqet-Exportformat wird als bestätigt behauptet.
2. **Gekapselte lokale PDF-Extraktion:**
   - Das Go-Interface `PdfTextExtractor` kapselt die lokale PDF-Textextraktion.
   - Im Produktiv-/Docker-Container extrahiert der Adapter über On-Demand **`pdftotext -layout`** (`poppler-utils`) ohne Shell, mit striktem Timeout (z. B. 10 s), Dateigrößenlimit (z. B. 10 MiB) und begrenztem Ausgabe-Buffer — 0 MB Idle-RAM, da der Prozess nur für die Dauer eines Uploads existiert.
   - Ergänzend existiert ein reiner Go-Extractor für synthetische unkomprimierte PDF-Textstreams (ermöglicht lokale `go test`-Läufe auch auf Entwicklungssystemen ohne installiertes `pdftotext`, während im Docker-Container zusätzlich der echte Poppler-Pfad verifiziert wird).
3. **Explizit gekennzeichnete synthetische Referenzadapter in M1:**
   - `FLATEX_PDF` (`parserVersion = flatex-at-synthetic-v1`): Erkennt die dokumentierten synthetischen Kauf-, Verkaufs- und Dividendenbelege. Defekte/unlesbare Dateien liefern `PARSE_FAILED` (`PDF_UNREADABLE`), unbekannte PDF-Layouts liefern `UNSUPPORTED_FORMAT` (`UNKNOWN_FLATEX_LAYOUT`), Summenfehler liefern `VALIDATION_FAILED` (`SETTLEMENT_MISMATCH`).
   - `PARQET_HISTORICAL_SYNTHETIC` (`parserVersion = parqet-synthetic-example-v0`, explizit als **unbestätigtes Beispielformat** gekennzeichnet): Verifiziert historischen Importvertrag, Cutover-Datum, quellenübergreifende Überlappung gegen Flatex-PDFs und Saldenkontrolle. Jede andere CSV-Struktur liefert `UNSUPPORTED_FORMAT` (`UNVERIFIED_PARQET_EXPORT_FORMAT`).
4. **Aktivierung realer Formate erst nach Nachweis:**
   - Reale Beleg- und Exportvarianten werden erst nach privatem Abgleich durch den Eigentümer als neue versionierte Parser-Profile (`flatex-at-v1`, `parqet-export-v1`) ergänzt und über anonymisierte synthetische Abbilder getestet.

## Konsequenzen

- **Positiv:** Vollständig getestete Import-, Cutover-, Konflikt- und Commit-Architektur ab M1 ohne erfundene Formate und ohne dauerhafte Ressourcenlast.
- **Negativ:** Vor dem ersten Real-Import privater Daten ist der explizite Abgleich gemäß [m0-open-integration-proofs.md](../contracts/m0-open-integration-proofs.md) erforderlich.
