# Übergabe an Gemini · OpenPortfolio

## Arbeitsstand

Phase 1 und 1.5 sind als Dokumentationsphasen abgeschlossen und im lokalen Git-Repository mit dem Tag `phase-1.5-complete` (`923dd2f`) gesichert. Meilenstein **M0 · Belege und Verträge** ist auf synthetischer Basis abgeschlossen: Architekturentscheidungen (`docs/adr/ADR-0001`–`ADR-0005`), Import- und Buchungsverträge (`docs/contracts/m0-import-and-ledger-contracts.md`), zehn maschinenlesbare synthetische Golden Cases (`docs/contracts/m0-golden-cases.json`) sowie die Checkliste offener Integrationsnachweise (`docs/contracts/m0-open-integration-proofs.md`) liegen vor. Reale Belege, produktive Zugangsdaten und unbestätigte Parqet-Exporte wurden nicht erfunden oder eingebunden. Als Nächstes folgt M1 als lokaler vertikaler Schnitt.

## Dateien und Einstieg

| Zweck | Pfade |
| --- | --- |
| Arbeitsregeln und Einstieg | [AGENTS.md](AGENTS.md), [GEMINI.md](GEMINI.md), diese Übergabe |
| Fachlicher Umfang | [Parqet-Analyse](docs/analysis/parqet-ui-analysis.md), [Feature-Matrix](docs/analysis/feature-inventory.md), [Routen](docs/analysis/navigation-map.md), [Roadmap](docs/roadmap.md) |
| Facharchitektur | [Domänenmodell](docs/architecture/domain-model.md), [API-Verträge](docs/architecture/api-requirements.md) |
| Beobachtete UI und Entwurf | [Referenzen R01–R10](docs/references/parqet/README.md), [Designsystem](docs/design/design-system.md), [Design-Tokens](docs/design/design-tokens.json), [Layout](docs/design/responsive-layout.md), [Interaktionen](docs/design/interaction-spec.md), [Komponentenkatalog](docs/design/component-catalog.md) |
| Prüfung | [UI-Abnahme und CLI-Plan](docs/testing/ui-acceptance.md) |

## Bestätigt

- Private Single-User-Anwendung als modularer Monolith. React/TypeScript/Vite, Tailwind, shadcn/ui, ECharts und TanStack Table/Query. Java, Spring Boot, PostgreSQL, Flyway und Docker Compose. DS423+ mit geplantem 18-GB-Ausbau, responsive PWA und private Erreichbarkeit per Tailscale.
- Flatex und Coinbase getrennt und konsolidiert auswerten. Flatex-PDF importieren, vorhandene Parqet-Historie aus freigegebenen Exporten übernehmen, historische EUR-Kurse verwenden. Flatex-Kredit mit dokumentierten Beleihungswerten und Stresstest. Coinbase bleibt außerhalb der Flatex-Sicherheiten. Facharithmetik mit `BigDecimal`.
- Markt-Monitor wiederverwenden, falls Quellenabdeckung und Schnittstelle passen. Spätere MCP-Anbindung für OpenClaw lesend und getrennt autorisiert. Eigenständiges Design anhand privatsphärefreier Referenzen.

## Vorschläge und offene Entscheidungen

| Bereich | Vorschlag / fehlender Nachweis | Wann klären |
| --- | --- | --- |
| Flatex | Österreichische Belegvarianten, Feldnamen, Valutatage und Kostenarten sind noch mit freigegebenen Vorlagen abzugleichen | M0/M1, Start mit synthetischen Testdokumenten |
| Historie | Format, Umfang und Verfügbarkeit eines autorisierten lokalen Parqet-Exports unbekannt. Ledger-Vorschau, Konfliktabgleich mit Flatex/Coinbase und historischer Cutover sind spezifiziert | M0 Vertragsprobe, M1 Adapter für nachgewiesenes Format |
| Kostenbasis | FIFO ist ein technischer Startvorschlag. Prüfen, ob ein anderes Verfahren als Produktentscheidung gewünscht ist | M0 mit synthetischen Teilverkäufen |
| Kurse | Market-Monitor-Code und API-Vertrag lagen nicht im Workspace. Kurs-/FX-Quelle, Lizenz, historische Abdeckung und Corporate Actions noch nachweisen | M0/M2 |
| Kredit | Vertragsgrenze, Sicherheiten, Beleihung, Zinsbehandlung, Warn- und Nachschussschwellen mit freigegebenen Angaben verifizieren | Grundlagen M0, sichere Modellfreigabe in M4 |
| Coinbase | Benötigten Leseumfang und Historienabdeckung für Advanced Trade, Rewards und Transfers prüfen. CSV-Fallback nur bei erkannter Lücke | M0/M3 |
| NAS | 18 GB sind Hostvorgabe, kein gemessener Zustand. DSM/Container Manager, reale RAM-Ausstattung, Tailnet- und Backup-Pfade prüfen | M0/M5 |
| Prüfung | Public-Data- und MCP-Provider, installierte OpenClaw-Version und breite Browserabdeckung später prüfen | M5/M6 |

## Grenzen der Parqet-Beobachtung

Bestätigt sind Desktop bei 1.920 × 1.080 und 2.560 × 1.440, Tablet bei 768 und Mobil bei 390 CSS-Pixeln, Charttab- und Legendentoggle, ausgewählte Filter und Detailnavigation. Hell erschien als Option, die gemessene Darstellung war System/Dunkel. Bildschirmfotos wurden durch vier neu gezeichnete Wireframes ersetzt. Benchmark, benutzerdefinierte Ansichten, vertiefte Gewichtung/Rendite/Kapital/Trades/Steuern und Teile der Dividendenvorschau lagen hinter Tarifgrenzen. Präziser Hover-Tooltip, Chartpunkt-Drill-down, Fehlerpfade echter Uploads, Spaltenpersistenz, Mehrportfolio-Wechsel und exaktes Escape-Verhalten des Parqet-Drawers sind ungeprüft. Eigene UX-Regeln für diese Fälle stehen in der Interaktionsspezifikation. Die Implementierung benötigt dafür keine weitere Parqet-Anmeldung.

## Priorität und Abnahme für Phase 2

1. M0 lokal beginnen. Importvertrag und Golden Cases für Kauf, Verkauf, Dividende, Dublette, Kosten, Storno, Transfer und EUR-FX festlegen. Mechanik des historischen Imports zuerst mit einem synthetischen, ausdrücklich als Beispiel bezeichneten Export testen. Beleg- und Exportvarianten erst nach Nachweis aktivieren.
2. M1 als vertikalen Schnitt liefern. Compose-Entwicklungsprofil, Flyway, Konten, Ledger und Referenzen. Lokaler Import erzeugt Vorschau, danach einmalige atomare Übernahme. Gezielte Abnahme bei Doppelklick, Wiederholung, parallelem Commit und abweichender Abrechnung. Wiederholte Nachfrage liefert identische Ledger-Ergebnisse.
3. Dann M2 Bewertung und Oberfläche, M3 Coinbase und konsolidierte Ansichten, M4 Kredit/Stress, M5 privater Betrieb/PWA und M6 Benchmarks, Dividendenkalender und MCP. OpenPortfolio-UI lokal mit Playwright prüfen. Keine proprietären Referenzen als Baseline.

Für den ersten Schnitt genügt eine lokale, versionierte Datenbank mit Tests und synthetischen Eingaben. Erwartet werden korrekte und nachvollziehbare Mengen und Geldbeträge, ein sauberer Validierungsstatus bei unlesbarer Datei, keine Doppelbuchung bei identischem Import und eine dokumentierte Grenze für unbekannte Formate.

## Startprompt für Gemini

> Arbeite im Projektverzeichnis <repo-root>. Lies GEMINI.md, AGENTS.md und HANDOFF.md, anschließend Roadmap, Feature-Matrix, Domänenmodell und API-Anforderungen. Beginne Phase 2 mit M0 und implementiere danach den kleinsten durchgängigen lokalen M1-Schnitt mit Java/Spring Boot, PostgreSQL/Flyway und Docker Compose. Lege synthetische Referenzfälle für Flatex-PDF und historischen Export an und markiere ungeprüfte Formate. Liefere Ledger, Importvorschau, belastbaren Dublettenabgleich, einmalige atomare Übernahme und Tests für Korrekturen und Wiederholung. Verwende BigDecimal. Flatex und Coinbase bleiben getrennte Konten; Coinbase ist keine Flatex-Sicherheit. Nutze für UI-Arbeit die dokumentierten Wireframes und prüfe OpenPortfolio lokal per Playwright. Parqet-Login, produktive Systeme und reale Finanzdaten sind für diesen Schnitt entbehrlich. Berichte zum Abschluss den Abnahmestand, Reproduktionsbefehle und offene Integrationsnachweise.
