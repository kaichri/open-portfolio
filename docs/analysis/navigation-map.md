# Navigation und Nutzerwege

## Beobachtete Parqet-Struktur

Pfadmuster lassen Konto- und Objektkennungen weg. B bezeichnet beobachtete Navigation, D öffentlich dokumentierte Wege und A den OpenPortfolio-Entwurf.

| Ebene | Einstieg | Ziel oder Abzweig | Evidenz |
| --- | --- | --- | --- |
| Global | Portfolio-Wechsler im Kopf der Sidebar | Aktiver Portfoliokontext | B · nur ein Portfolio vorhanden |
| Global | Portfolios & Ansichten | Übersicht `/p` mit Portfolio-Karten und Ansichten-Bereich | B · Erstellung gesperrt |
| Portfolio | Dashboard | `/p/{portfolio}`, Diagrammtabs, Allokation, Aktivitäten, Holdings | B |
| Portfolio | Analyse, auch über „Alle Analysen“ auffindbar | Gewichtung, Rendite, Kapital, Gebühren, Trades, Steuern unter `/p/{portfolio}/analytics/…` | B · Gebühren geöffnet, übrige geprüft und gesperrt |
| Portfolio | Aktivitäten | `/p/{portfolio}/activities` mit Filtern, Monatsgruppen und Buchungsdetails | B |
| Portfolio | Dividenden | `/p/{portfolio}/dividends` mit Historie, Rendite, Titeln | B |
| Position | Instrument- oder Cashlink in Holdinggruppe | Portfolioabhängige Detailseite mit Entwicklung, Rendite und Aktivitäten | B |
| Global | Dividendenkalender | `/dividenden-kalender`, Monatsraster oder Tagesliste | B |
| Global | Aktivitäten hinzufügen | Datei-Import oder manuelle Erfassung im gewählten Kontext | B |
| Global | Profilmenü | Account-Einstellungen und Erscheinungsbild. Theme-Auswahl auch im Footer | B |
| Portfolio | Einstellungen am Dashboardkopf | Portfoliodialog | B |
| Global | Integrationen | `/integrations`, Integrationskatalog | B |
| Diagramm | Performance → TTWROR → Vergleichen | Auswahl von Asset, Portfolio oder Ansicht | D · Vergleich im beobachteten Konto deaktiviert. [Parqet-Hilfe](https://faq.parqet.com/en/articles/870926-performance-chart-include-gains-choose-ttwror-and-compare) |

Weitere Sidebar-Einstiege umfassen Watchlists, Märkte, News, Community und Finanzrechner. Sie lagen außerhalb der vertieften Portfolioprüfung. Das beobachtete Desktop-Menü liegt im schmalen Viewport außerhalb der sichtbaren Fläche. Die mobile Bedienung des Menüs wurde nicht ausgelöst.

## OpenPortfolio-Routen

Ein Kontext `scope=all`, `scope=portfolio:{id}` oder `scope=view:{id}` bestimmt den Datenumfang. Zeitraum, Status, Filter und Sortierung können als Queryparameter mitgegeben werden. Ein Direktlink und Browser-Zurück stellen denselben Kontext wieder her. Routen wie Import und Einstellungen bleiben global, der übergebene Kontext ist dort lediglich eine Vorauswahl.

| Route | Primärer Inhalt | Wichtige Verzweigungen |
| --- | --- | --- |
| `/overview` | Vermögensbilanz, Entwicklung, Zustand der Kursdaten, Kreditpuffer | Positionsliste, Performance, Finanzierung, Importprobleme |
| `/portfolios` | Depots und Konten, gespeicherte Ansichten | Kontext wählen oder Ansicht bearbeiten |
| `/positions` | Offene und geschlossene Positionen | Detail `/positions/{instrumentId}`, Buchungen und Kurshistorie |
| `/activity` | Buchungen und Abstimmung | Einzelbuchung, Importlauf, Transferpartner |
| `/performance` | Wertentwicklung, Drawdown, TWR, IZF, Benchmarks | Auswahl von Periode und Datenreihen |
| `/allocation` | Brutto-Exposure nach Anlageklasse und Konto | Gefilterte Positionen |
| `/income` | Dividenden, Zinsen, Brutto-Netto-Überleitung | `/income/calendar`, Buchungsfilter |
| `/costs` | Abgerechnete Gebühren und Steuern, separate TER-Schätzung | Ursprungsbuchung |
| `/financing` | Cashkonten, Verbindlichkeiten, Sicherheiten | `/financing/{facilityId}`, `/financing/{facilityId}/stress` |
| `/imports` | Flatex-PDF, Coinbase-Sync, Laufhistorie | `/imports/{batchId}` prüft und bestätigt einen Batch |
| `/settings` | Darstellung, Bewertungsregeln, Quellen und Betrieb | Konfiguration getrennt nach Bereich |

Desktop erhält einen festen Kontextwähler und eine kompakte Navigation. Auf dem Smartphone sind Übersicht, Positionen, Buchungen und Finanzierung direkt erreichbar. Performance, Allokation, Erträge, Kosten, Imports, Portfolios und Einstellungen liegen unter „Mehr“. Kein Finanzwert in URLs. Auf schmalen Bildschirmen bleibt der Scope im Seitenkopf erreichbar.

## Abnahmepfade für OpenPortfolio

1. **Bestand prüfen** — Gesamtübersicht → Flatex → Position → Buchung → Importlauf. Zurück erhält Periode, Filter und Scrollposition.
2. **Abweichung abgleichen** — Coinbase-Kontostand mit Differenz → betroffene Transaktionen → Quelle/Status → nächster Sync. Ohne bestätigte Zuordnung bleiben Daten als abstimmungsbedürftig sichtbar.
3. **Risikotreiber finden** — Übersichtskennzahl Kreditpuffer → Kreditvertrag → Sicherheit → Stressszenario → Liste der größten Treiber.
4. **Rendite erklären** — konsolidierte Ansicht → Performance → Benchmark → Datenstand und Methode → gefilterte Buchungen für relevante Cashflows.
5. **Ertrag verfolgen** — Ausschüttungskalender → Instrument → erwarteter bzw. gebuchter Eintrag → Buchungsnachweis.
