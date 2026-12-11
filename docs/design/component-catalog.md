# Komponentenkatalog für OpenPortfolio

Alle Bausteine sind Entwürfe. **A** markiert abgeleitete Funktionen, **V** eigene Gestaltung. Die [Analyse](../analysis/parqet-ui-analysis.md) enthält die Browserbelege.

| Komponente | Inhalt und Interaktion | Zustände und responsive Verhalten | Typ |
| --- | --- | --- | --- |
| App-Navigation | Primärziele, aktiver Menüpunkt, Buchungssuche, Einstellungen | Desktop-Seitenleiste, mobil Direktziele mit „Mehr“. Fokus beim Routenwechsel auf Hauptinhalt | A/V |
| Kontextwähler | Gesamt, Portfolio, Ansicht; auf Wunsch Konten im Scope offenlegen | Gültig, archiviert, leer. Wechsel erhält kompatible Filter und aktualisiert Kennzahlen gemeinsam | A |
| Zeitraumwähler | Schnellwahl, von/bis, seit erster vorhandener Bewertung | Validierung, deaktivierte inkompatible Optionen, zugänglicher Kalender; mobil Sheet | A |
| Vermögensbilanz | Anlagen, positives Cash, Schulden, Netto und Stichtag | Vollständig, teilweise, veraltet, negativ. Brutto-Netto-Rechnung aufklappbar, mobil vertikal | A/V |
| Qualitätsanzeige | Quelle, Datum, Anzahl Lücken, Tiefenlink zum Befund | Aktuell, verzögert, unvollständig, nicht verfügbar. Labels neben Icon | V |
| Zeitreihen-Panel | Wert, Kapital, Performance oder Drawdown. Legende, Zoom, Tooltip, Tabellenalternative | Hover/Tap, tastaturbedienbare Legendenschalter, Lücken, Vergleichsreihen, leer | A |
| Performance-Kennzahl | Renditeart, Wert, Periode, Definition, Ergebnisgrund | Berechenbar, fehlende Bewertung, Nullnenner, kein oder mehrdeutiger IZF. Ausklappbarer Rechenweg | A/V |
| Positionstabelle | Name, Depot, Stückzahl, Kurs, Wert, Einstand, P/L, Gewicht, Positionsstatus | Sortierung, konfigurierte Spalten, Filter, geschlossene Positionen. Auf Smartphones Karte mit direktem Detaillink | A |
| Positionskopf | Instrument, Identifikator, Konto-Scope, Menge, Kurs, Kostenbasis | Mehrfachnotierung, Kurs fehlt, kein Bestand, gebuchter Bestand. Unterabschnitte für Historie und Aktivitäten | A |
| Aktivitätsliste | Typ, Buchungsdatum, Instrument, Menge, Betrag, Konto, Quelle | Filter und Monatsgruppen, erweiterbare Details, Korrektur- und Transferbeziehung. Kompakte Zeitlinie mobil | A |
| Allokationsansicht | Horizontale Balken plus Wertetabelle und Gruppierung nach Klasse/Konto | Stichtagslücke, unbekannte Gruppe, Nullnenner. Auswahl öffnet gefilterte Positionen | A/V |
| Ausschüttungsmatrix | Jahreszeilen mit Monats-/Quartalswerten, Brutto/Steuer/Netto | Gebucht, storniert oder keine Daten. Horizontaler Scrollcontainer mit sichtbarem Jahr | A |
| Dividendenkalender | Ex- und Zahltag, Herkunft, Betrag und Status | Raster auf Desktop, Tagesliste mobil. Angekündigt, geschätzt, realisiert, abgesagt | A/V |
| Kostenüberleitung | Gebühren, einbehaltene Steuern, Zinsen, separate TER-Schätzung | Erfasste und geschätzte Zeilen verschieden beschriftet. Klick filtert Buchungen | A |
| Kreditsicht | Kreditrahmen, genutzter Saldo, Regelstand, Puffer, Sicherheitenliste | Vollständig, veraltet, fehlende Beleihungswerte, Unterdeckung. Auf mobilen Zeilen steht Puffer zuerst | A |
| Stressformular | Preis-, FX- und Beleihungsschocks, Basisvergleich, Beitragsliste | Inputfehler, unberechenbar, Unterdeckung im Stress, unveränderte Basis. Ergebnisse per Text und Balken | A/V |
| Importprüfung | Zielkonto, Quelldateien, Buchungsvorschau, Ergebnisse je Dokument, Freigabe | Parsing, bereit, Warnung, Dublette, unklar, Fehler, übernommen. Verhindert Mehrfach-Submit | A |
| Synchronisationsstatus | Backfill, letzter Durchlauf, Cursor, offene Differenzen | In Arbeit, pausiert, fehlende Berechtigung, Limit, Abstimmungsfehler, Erfolg. Öffnet Laufhistorie | A |
| Einstellungen | Region, Theme, Datenquellen, Bewertungsregeln, Infrastrukturstatus | Unverändert, ungespeichert, gespeichert, Konfigurationsfehler. Fachregeln mit Wirkung und Datum | A |

Für nutzerseitige Aufgaben zeigt die Fehleroberfläche eine konkrete Ursache mit Bezug zum betroffenen Konto oder Batch. Laufende Aktualisierungen dürfen keine falschen Nullwerte oder wechselnde Scope-Kennzahlen anzeigen. Finanzdaten aus API-Antworten bleiben außerhalb des Service-Worker-Caches.

## React-Hierarchie und Datenverträge

Die Namen sind Entwürfe für die spätere Implementierung.

```text
AppProviders (Router, QueryClient, Theme)
└─ AppShell (Navigation, ScopeSwitcher, GlobalStatus)
   ├─ OverviewPage (ValuationSummary, CreditStatusCard, ChartPanel, AllocationPanel)
   ├─ PositionsPage (PositionFilters, HoldingsTable | PositionCards)
   │  └─ PositionDetailPage (PositionHeader, ChartPanel, ActivityFeed)
   ├─ ActivityPage (ActivityFilters, MonthGroup, ActivityDisclosure)
   ├─ PerformancePage (RangePicker, ChartPanel, MetricMethod, CompareDialog)
   ├─ IncomePage (ChartPanel, DividendMatrix, DividendCalendar)
   ├─ FinancingPage (CashAccountsTable, FacilityDetail, StressEditor)
   ├─ ImportsPage (ImportStart, BatchReview, CommitResult)
   └─ SettingsPage (ThemeControl, SourceSettings, RuleEditor)
```

| Baustein / Route | Props und fachliche Daten | Zustand und Variante | Referenz / Feature |
| --- | --- | --- | --- |
| AppShell / alle | activeRoute, scope, theme, connectionStatus, onNavigate | Theme und Spaltenpräferenz lokal persistiert. Drawer-Zustand lokal, bei Routenwechsel bereinigt | R09/R10 · F15 |
| ScopeSwitcher / alle, PortfoliosPage / /portfolios | scopes, scopeId, accountsByScope, onChange(scopeId) | Scope in URL, per Name/Containermetadaten zugänglich, leere Auswahl führt zum Anlegen | R02 · F02 |
| ValuationSummary / /overview | gross, cash, liabilities, net, asOf, dataQuality, valuationRevision | Vollständig/teilweise/fehlend. Bilanzkarten mobil gestapelt. Beträge kommen in EUR als Dezimalstrings | R01/R10 · F01/F07 |
| ChartPanel / Übersicht, Positionen, Performance, Erträge | mode, range, series mit time/value/status/source, units, methodVersion, onSelectPoint | Chartbibliothek nur an diesem Rand. Legende, Cursor, Zoom lokal. Listenalternative für Tastatur. Falls keine bewerteten Punkte, begründeter Leerzustand | R01/R04/R05/R07 · F07/F08/F14/F17 |
| AllocationPanel / /allocation und Übersicht | groups, denominator, partialCoverage, onGroupNavigate | Auswahl setzt URL-Filter an Positionen. Direktlabels und tabellarische Alternative zu Balken | R01 · F09 |
| HoldingsTable / /positions | rows, order, visibleColumns, filters, cursor, onSort/onFilter | TanStack-Tabellenkonfiguration je View-ID. Spalten Name, Konto, Menge, Kurs, Wert, Einstand, P/L in EUR und %, Gewicht, Datenstand. Namensspalte bleibt, mobil identische Daten als Karten | R03/R10 · F03 |
| PositionHeader / /positions/{instrumentId} | instrument, positionsByAccount, totals, quote, costBasis, quality | Instrumentklasse und Kursart kenntlich. Link in Buchungen mit Scope und Instrumentfilter | R04 · F03/F07 |
| ActivityFeed / /activity und Details | groups mit month/totals/entries, filters, cursor, onExpand | Monatsgruppen, Disclosure, leeres Filterergebnis, fehlerhafte Detailanfrage mit Retry. Cash-Legs in Original- und Bewertungswährung | R06 · F04/F13 |
| DividendMatrix / /income | yearRows, gross/net, interval, quality | Zustand Brutto/Netto/Steuer und Monat/Quartal lokal, Mobile-Matrix in eigenem Scrollcontainer | R07 · F14/F18 |
| CashAccountsTable, FacilityDetail / /financing | cashAccounts, facility, eligibleCollateral, valuationRevision, utilization, headroom | Kontoverlauf und Korrekturbefunde. Separate Sicherheitenliste und Warnschwellen. Fehlende Bewertung lässt keine falsche Entwarnung zu | R05 · F10/F11 |
| StressEditor / /financing/{facilityId}/stress | baseRevision, assumptions, result, onSimulate | Eingaben lokal bis Bestätigung, Simulationen ohne Ledgeränderung. Validierung nach Schockdimension | R05 als Kontenkontext · F12 |
| BatchReview / /imports/{batchId} | sourceType, batchId, version, account, items, errors, totals, conflictLinks | Upload-, Parsing-, Review- und Commit-Status, lokale Dateiauswahl bleibt transient. Freigabe mit Idempotenzschlüssel | R08 · F05/F06/F23 |
| SettingsPage / /settings | preferences, ruleRevisions, sourceStatus, onSave | Zugänglicher Dialog oder Seite. Dirty-, Save-, Retry- und Fehlerzustände, Datenquellenstatus getrennt von Darstellung | R09 · F15/F16/F21 |

**Zustandseigentümer.** URL besitzt Scope, Periode, Filter, Sortierung und Deep-Links. QueryClient besitzt Serverseiten und Auftragsstatus. Persistiert werden nur UI-Präferenzen. Interaktionszustand für Tooltip, Drawer, Disclosure und Entwurf gehört der jeweiligen Komponente. Abrufe erhalten normalisierte Query Keys und eine Revisionskennung. Tabellensortierung gilt für den vollständigen gefilterten Datenbestand vor der Cursor-Paginierung.

**Gemeinsame Darstellung.** API-Daten werden mit Dezimalstrings formatiert, monetäre Rechenregeln bleiben serverseitig. Diagramme konvertieren Werte nur für die Darstellung. Die beschriftete Datenalternative zeigt die exakten API-Beträge. Loading, Leer-, Teil- und Fehlerzustände haben je View eine erklärende Ursache. Fokus, Live-Regionen und Fehlermeldungen folgen der [Interaktionsspezifikation](interaction-spec.md). Die IDs und verpflichtenden Viewports stehen in der [UI-Abnahme](../testing/ui-acceptance.md), alle R-IDs im [Referenzregister](../references/parqet/README.md).
