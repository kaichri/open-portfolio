# Visuelle und funktionale UI-Abnahme

Gilt für die spätere OpenPortfolio-Implementierung. Die Wireframes geben Orientierung für Inhaltsstruktur. Screenshot-Baselines werden ausschließlich aus der lokalen OpenPortfolio-Anwendung mit synthetischen Testdaten erzeugt.

## Prüfmatrix

| ID | Bereich | Reproduzierbare Abnahme |
| --- | --- | --- |
| UI01 | Desktop / Breite | 1.920 × 1.080 und 2.560 × 1.440 in Hell und Dunkel. Primärnavigation und Kontext sichtbar. Bilanz und Kreditkarte ohne abgeschnittene Beträge. Im 2.560er Viewport begrenzt das Inhaltsraster seine Breite wie spezifiziert |
| UI02 | Tablet / Mobile | 768 × 900 und 390 × 844. Zusätzlich 320 px als Robustheitscheck. `scrollWidth ≤ clientWidth + 1` auf Dokumentebene. Tabellen/Matrizen scrollen nur in beschrifteten Containern. Bei 390 px sind Scope, Bilanz und Einstieg zur Finanzierung direkt erreichbar |
| UI03 | Darstellung und Zoom | Hell, Dunkel und System mit emulierter Browserpräferenz je Browser-Kontext. Normaler Text mindestens 4,5:1, großer Text und wesentliche Nichttext-Elemente mindestens 3:1. Bei 200 % Zoom Fokus und Inhalte vollständig bedienbar. Verlustzeichen und Warnungen unabhängig von Farbe erkennbar |
| UI04 | Navigation | Scope/Zeitraum in URL und Kopf identisch. Wechsel Flatex → Gesamt → Zurück erhält zuletzt erwartete Query und Fokus. Mobil öffnen/schließen per Touch, Escape und Schaltfläche. Drawer blockiert Hintergrund, nimmt den Fokus auf und gibt ihn zurück |
| UI05 | Dashboard | Synthetische Anlagen 100.000 EUR, Cash 10.000 EUR, Schuld 30.000 EUR ergeben 80.000 EUR netto. Datum und Datenqualität sichtbar. Fehlender Kurs ergibt markierten Teilwert statt falscher Gesamtsumme. Dashboard und Finanzierungsdetail zeigen denselben Puffer der Basisrevision |
| UI06 | Holdings | Nach Marktwert in beide Richtungen sortieren. `aria-sort` stimmt. Spaltenpräferenz nach Reload erhalten, Name bleibt sichtbar. Filter ohne Treffer zeigt Reset. Mobile Positionskarten bewahren Scope und Ziel-URLs |
| UI07 | Wertpapierdetail | Deep-Link zeigt Instrument, Menge, Währung, Preisquelle, Einstand und Bewertungsdatum. Buchungslink öffnet gefilterte Liste. Browser-Zurück stellt Sortierung und Listenposition wieder her. Unbekannter Einstand ist beschriftet |
| UI08 | Chart | Legende, Solo und Reset per Maus und Tastatur. Tooltip über Hover und Tap, Datumsauswahl per Tastatur, Datenalternative per Tabelle mit identischem Stichtag/Wert. Lücke ohne interpolierten Zahlenwert. Zoom-Reset wiederholt reproduzierbar. Benchmark-Legende nennt Preis- oder Total-Return-Typ |
| UI09 | Zustände | Verzögerte Antwort, Abbruch, 503, leeres Portfolio, leere Trefferliste und stale Kurs gezielt simulieren. Kein Layoutsprung, keine doppelte Buchung, Datenstand sichtbar. Retry nur für die betroffene Anfrage und bisherige Filter bleiben erhalten |
| UI10 | Zugänglichkeit | Tastaturpfade für Scope, Drawer, Filter, Dialog und Import. Fokus sichtbar und logisch. Dialog öffnet und schließt mit erwarteter Fokusposition. axe-Scan plus manuelle Kontrolle für Canvas-Alternative, Labels, Live-Region und Statusfarben. Zielgröße zentraler Touch-Aktionen mindestens 44 px |
| UI11 | Dichte | Einheiten und Vorzeichen ungekürzt. Langer Instrumentname, großer Betrag und acht Krypto-Nachkommastellen als Pflichtdaten. Hauptliste benötigt auf Desktop für typische Daten keine zweite Zahlenzeile aus Platzmangel |
| UI12 | Browser / PWA | Unerwartete `pageerror`- und `console.error`-Einträge lassen den Test scheitern. Im gezielten Negativtest nur die erwartete Fehlerantwort zulassen. Lade-/Offline-Anzeige funktioniert ohne Finanzinhalte im Service-Worker-Cache |
| UI13 | Historienimport | Lokaler historischer Export und Flatex-PDF mit einer synthetisch überlappenden Buchung. Konflikt und Quellen sichtbar. Bestätigung nur einmal wirksam. Snapshots und eigene Ledgerreferenzen bleiben nach Wiederholung gleich |

## CLI-Plan

1. Im Test-Setup startet die Playwright-Fixture (`frontend/tests/fixtures.ts`) je mutierendem Test eine vollständig isolierte OpenPortfolio-Instanz auf einem freien Loopback-Port mit eigener temporärer SQLite-Datenbank, eigenem Beleg- und Backup-Verzeichnis sowie synthetischen Fixtures (keine gemeinsame Datenbank, keine Reset-Route). Reine Lese-/Viewport-Tests teilen ausschließlich einen eigenen worker-isolierten Leseprozess. Feste Bewertungsuhr, Zeitzone `Europe/Vienna`, Locale `de-AT` und feste synthetische Quellantworten sichern Determinismus. Beispieldaten umfassen EUR-ETF, Fremdwährungsaktie, Krypto, Valutaversatz, Kredit und Kurslücke.
2. Playwright-Konfiguration (`frontend/playwright.config.ts`) ohne geteilte produktive URL, mit Chromium-Viewport-Matrix (einzeln, in beliebiger Reihenfolge und mit mehreren Workern ohne Retry) sowie zusätzlichem Firefox-/WebKit-Smoke-Test vor Produktivbetrieb. Mobile Interaktionen in Touch-Kontext und echte PWA-Installation separat auf Zielgeräten prüfen.
3. Geplante CLI im Frontend-Verzeichnis sind `npm ci`, `npx playwright install`, `npx playwright test` und `npx playwright test --update-snapshots`. Die Befehle setzen das in Phase 2 einzurichtende Projekt voraus. Baselines für die Viewport-/Theme-Paare bei Normalzustand, Drawer und Importdialog. Kontrast und DOM-Zustand per gezielter Prüfung.
4. Screenshots nach stabiler Schriftauslastung und abgeschlossenem Rendering erstellen. Animationen reduzieren, keine Toleranz für erwartete Geometrieprobleme, kleine Pixel-Diff-Toleranz nur für Antialiasing begründet dokumentieren. Neue Baselines als Review-Artefakt prüfen und bewusst übernehmen.
5. Tests trennen feste UI-Graphen auf lokalen API-Fixtures von mindestens einem durchgängigen Import-/Rechenpfad auf der Testdatenbank. Fehlerberichte und Traces sind privat oder verwenden ausschließlich die synthetischen Fixtures.

Verknüpfungen zu [Features](../analysis/feature-inventory.md), [Tokens](../design/design-tokens.json), [Layout](../design/responsive-layout.md) und [Interaktionsregeln](../design/interaction-spec.md).
