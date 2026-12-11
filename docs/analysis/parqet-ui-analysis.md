# Parqet UI/UX im angemeldeten Zustand

Stand 11. Dezember 2026. Untersucht wurde ein angemeldetes Basis-Konto mit einem EUR-Portfolio im Browser. Grundlage sind sichtbare Bedienelemente, semantische Seitenstruktur, Layoutmessungen und lesende Navigation. Der Test umfasst einen Desktop-Viewport von 1.524 × 998 sowie temporäre Viewports von 768 × 900 und 390 × 844 CSS-Pixeln. Es wurden keine Parqet-Einstellungen gespeichert, Dateien importiert oder Aktivitäten gebucht. Die Dokumentation enthält abstrahierte Strukturen ohne personenbezogene Daten, Kontostände oder Screenshots.

**B** steht für Browserbeobachtung. **D** bezeichnet einen separat belegten Hinweis aus der öffentlichen Parqet-Dokumentation. **A** kennzeichnet eine Anforderung für OpenPortfolio. **V** kennzeichnet einen eigenen Verbesserungsvorschlag. Die [Feature-Matrix](feature-inventory.md) ordnet die Umsetzung ein. Die ergänzende Phase 1.5 dokumentiert [Breitbildmessungen](../design/responsive-layout.md), [Interaktionstests](../design/interaction-spec.md) und [bereinigte SVG-Referenzen](../references/parqet/README.md).

## Dashboard und Portfolioübersicht

- **B · Aufbau und Führung** — Kontextwechsler und Sidebar, globale Suche und Filter im Kopf. Portfolioheader mit Währung, Sichtbarkeit und Zeitraum. Danach Kennzahlen, Diagramm, Rendite- und Allokationsblöcke, letzte Aktivitäten, Top Mover und gruppierte Holdings. Unterabschnitte führen zur Analyse, Buchung oder Position. Ein separater Eintrag öffnet den Dialog für Portfolioeinstellungen.
- **B · Diagramme und Zustände** — Tabs für Wertentwicklung, Performance, Drawdown und Dividenden. Die Wertentwicklung zeigt Portfoliowert und zugeführtes Kapital als Zeitreihen in EUR. Legende schaltet Reihen ein und aus. Die UI beschreibt Umschalt-Klick zum Solo-Schalten. Screenshot- und Vergrößern-Schaltflächen sind sichtbar. Das Zeitmenü bietet u. a. Heute, Wochen-/Monats- und Jahresintervalle, MTD, YTD und seit Kauf. Benutzerdefiniert ist im Tarif gesperrt.
- **B · Kennzahlen und Tabellen** — Portfoliowert, Kursgewinn, IZF, Startwert, Investiert, Dividenden und Realisiert stehen im Kopf. Die Renditetabelle ergänzt Cashflow, TTWROR, Bruttoerträge, Steuern, Gebühren und Nettogewinn. In der Stichprobe entsprach die Differenz zwischen der Summe der Anlagenwerte und dem angezeigten Portfoliowert dem Betrag der negativen Cashposition. Das belegt nur diese Darstellung des untersuchten Portfolios. Kurs- und FX-Stichtage, interne Cashflow-Klassifizierung, Renditenenner und Rundungsregeln sind unbekannt.
- **A/V** — Bruttovermögen, liquide Mittel, offene Schulden und Nettovermögen mit Stichtag und Abdeckung ausweisen. Renditebegriffe und Diagrammreihen direkt erläutern. Primäraktionen an der Stelle platzieren, an der der Datenfehler oder Importbedarf sichtbar wird.

## Portfolios und benutzerdefinierte Ansichten

- **B** — Die globale Seite gliedert sich in Portfolios und Ansichten. Die Portfoliokarte zeigt Zeitraum, Wert, Rendite und Anlageklassen als Zusammenfassung. Beide Neu-Aktionen waren deaktiviert. Gespeicherte Ansichten waren mit Upgrade-Hinweis gesperrt. Editor, Kriterien, Aggregation und Sortierbarkeit sind unbekannt.
- **A/V** — Portfolio als Zuordnung von Konten führen. Gespeicherte Ansichten als definierte Kontenauswahl mit Filtern anbieten. Scope im Kopf und in der URL sichtbar halten. Überlappende Auswahl bei Konsolidierung deduplizieren.

## Holdings und Wertpapierdetail

- **B · Liste** — Auf dem Dashboard sind Wertpapiere, Krypto, Cash und verkaufte Positionen gruppiert. Desktop-Tabellen kombinieren Name, Identifikatoren, Positionswert, Stückzahl und Kurs, Gewinn absolut/prozentual, Allokation und Zeilenaktionen. Spaltenköpfe sind Bedienelemente für Sortierung. Das Spaltenmenü zeigt u. a. Einstieg, Intervallstart, Dividenden, Realisiert, Gewinn, IZF und TTWROR zusätzlich. Cash hat eigene Zins- und Positionsspalten. Die beobachtete anfängliche Reihenfolge der Wertpapiere entsprach absteigendem Positionswert. Sortierwechsel und Persistenz wurden nicht getestet.
- **B · Detail** — Der Positionslink öffnet eine portfolioabhängige Detailseite. Sichtbar sind Zeitraum, Tabs für Wertentwicklung, Performance, Drawdown und Kurs, eine Overlay-Aktion, eine Performance-Heatmap, Rendite mit Detailtabelle, letzte Aktivitäten und andere Portfolios. Die Auswirkung der Overlay-Aktion und die exakten Renditeregeln pro Position sind unbekannt. Das Detail zeigt je nach Instrument weitere Links.
- **A/V** — Position und Instrument im Datenmodell trennen. Im Kontextdetail Menge, Einstand, Bewertungskurs, Kursquelle und Datum neben der Formel für den angezeigten Gewinn zeigen. Geschlossene Positionen über einen Statusfilter erreichbar halten. Vor Ausführung einer Sortierung klar zwischen Betrag und Prozent unterscheiden.

## Aktivitäten und Transaktionen

- **B** — Chronologische Liste in Jahres- und Monatsgruppen, mit Monatszusammenfassung für Käufe, Verkäufe und Ausschüttungen. Filter für Assets, Holdings und Aktivitätstyp. Monatsgruppen lassen sich erweitern. Ein lesender Detail-Expander und ein separates Verwaltungsmenü erscheinen je Zeile. Sichtbare Angaben umfassen Typ, Instrument oder Konto, Zeit und Betrag. Kauf, Verkauf, Einbuchung und Auszahlung waren direkt in der Stichprobe erkennbar. Steuern und Gebühren erscheinen im Aktivitätsbereich. CSV-Export war als gesperrt markiert. Eine Spaltensortierung war hier nicht erkennbar.
- **A/V** — Typ, Konto, Instrument, Zeitraum und Quelle gemeinsam filterbar machen. Detail mit den einzelnen Buchungsbestandteilen, Importnachweis und Korrekturverlauf. Monatssummen als Summen der angezeigten Filter kennzeichnen. Transfers und rückwirkende Korrekturen eindeutig identifizieren.

## Performance und Benchmarks

- **B** — Im Dashboard erscheinen Performance und Drawdown als eigene Zeitreihen-Tabs. Im Performance-Menü waren Rendite und eine Option zur Berücksichtigung von Dividenden und realisierten Gewinnen sichtbar. Der Vergleichsknopf war deaktiviert. IZF und TTWROR standen als Zahlen in der Renditetabelle. Die vertiefte Seite Rendite endete am Upgrade-Hinweis. Serienaufbau, konkrete Benchmark-Auswahl und Interaktion waren im Konto dadurch nicht prüfbar.
- **D** — Parqet beschreibt einen Vergleich im TTWROR-Modus mit Indizes, Assets, Portfolios und Ansichten. Der dokumentierte IZF ist annualisiert und geldgewichtet. Er berücksichtigt Erträge, Steuern und Gebühren und nimmt Cashkonten aus. Die FAQ beschreibt TTWROR über den gewählten Zeitraum. Exakte Regeln für Zeitgrenzen, Sonderfälle und Datenlücken bleiben unbekannt. [Performance und Vergleich](https://faq.parqet.com/en/articles/870926-performance-chart-include-gains-choose-ttwror-and-compare) · [IZF](https://faq.parqet.com/de/articles/650586-izf-interner-zinsfuss) · [TTWROR](https://faq.parqet.com/en/articles/650587-return-vs-ttwror)
- **A/V** — Absolute Entwicklung, TWR und IZF als unterschiedliche Kennzahlen erklären. Benchmark und Depot auf denselben Zeitraum und EUR umstellen, Ausschüttungsbehandlung im Vergleich anzeigen. Bei Datenlücken oder ungeeignetem Nenner einen begründeten Status statt einer erfundenen Rendite liefern.

## Vermögensallokation

- **B** — Dashboard-Karte mit Anlageklassen, nominalem Wert und Anteil. Weitere Analyse führt in die Analyseoberfläche. Gewichtung war gesperrt. In der Stichprobe entsprachen die positiven Aktien-, Rohstoff- und Kryptoanteile zusammen rund 100 %, während das negative Cash separat in der Holdingliste erschien. Vollständige Klassifikations- und Nennerregeln, regionale Aufteilung und ETF-Durchschau waren nicht prüfbar.
- **A/V** — Brutto-Exposures nach Assetklasse und optional Depot anzeigen. Schulden in einer separaten Überleitung zum Nettovermögen führen. Unklassifizierte Werte explizit ausweisen und Drill-down mit übernommenem Filter anbieten.

## Dividenden-Dashboard und Kalender

- **B · Dashboard** — Portfolioansicht mit Zeitraum und sichtbarer Netto-Option. Vier Diagrammmodi unterscheiden monatliche und kumulierte Beträge mit Varianten nach Jahr. Durchschnitt je Intervall und monatliches TTM-Einkommen werden angeboten. Die Jahresmatrix hat Gesamt, Durchschnitt und Monatszellen, mit M/Q-Steuerung und ausklappbaren älteren Jahren. Renditeblöcke zeigen Brutto, Netto, Steuer, persönliche Dividendenrendite und Vorperiodenvergleich. Es folgen letzte Auszahlungen und eine sortierbare Titeltabelle mit Position/Kurs, Intervall, 3-/5-Jahres-CAGR, Jahressumme/Monatsmittel, Yield/YoC und Zeitraum. Kommende Ausschüttungen waren an ein Upgrade gebunden. Exakte Rendite- und Wachstumsformeln sind unbekannt.
- **B · Kalender** — Separater globaler Einstieg. Monat/Jahr, EUR-Auswahl, Ex-Tag-Kennzeichnung und Wechsel zwischen Monatsraster und Tagesliste. Im Raster gibt es Gruppen mit „Mehr anzeigen“. Die Liste gruppiert nach Datum und zeigt Ex- sowie Zahltag. Portfolioabgleich, Prognosequellen und Aktualisierungsregeln sind unbekannt.
- **A/V** — Gebuchte Eingänge, bestätigte Ankündigungen und Schätzungen mit Herkunft und Status unterscheiden. Mobile Liste mit Ex- und Zahltag zuerst anbieten. Forecasts ausblenden können und separat summieren.

## Gebühren und Steuern

- **B** — Unter Analyse war die ETF-/Fondsgebühren-Tabelle erreichbar. Sortierbare Spalten umfassen Name, aktuelle und durchschnittliche Position, Kursgewinn und Dividende, Gebühren und TER. Das Dashboard zeigt Gebühren und Steuern als Abzug in der Renditeüberleitung. Die separate Steuerseite und Trades- sowie Kapitalanalyse waren gesperrt. TER-Schätzformel, Positionstagesgewichtung und Steuerklassifikation bleiben unbekannt.
- **A/V** — Tatsächlich abgerechnete Gebühren, Zinsen und einbehaltene Steuern im Ledger ausweisen. TER als separate Schätzung mit Zeitraum und Rate anzeigen. Gebühren in einer bereits netto gebuchten Abrechnung nicht doppelt zählen.

## Cashkonten und Verbindlichkeiten

- **B** — Cash erscheint als Holdinggruppe mit Name, Positionswert, Zinsen und Allokation. Im untersuchten Konto gab es eine negative EUR-Cashposition mit Kreditbezeichnung. Deren Detail zeigt Zeitreihen-Tabs, Heatmap, Cashflow, Zinsen brutto/netto und letzte Aktivitäten. Eine eigenständige Kredit- oder Sicherheitenansicht, Beleihungswerte und Stresskontrollen wurden auf den geprüften Wegen nicht gefunden. Parqets Modell und mögliche Funktionen anderer Tarife bleiben unbekannt.
- **A/V** — Liquidität und Kredit in getrennten Kontentypen führen. Pro Kredit Saldo, anrechenbare Sicherheiten, Kreditrahmen, Puffer und Datenstatus darstellen. Szenarien sollen Preis-, FX- und Beleihungsänderungen getrennt simulieren.

## Import und Integrationen

- **B** — Globale Aktion zum Hinzufügen verzweigt zu Datei-Import und manueller Erfassung. Der Datei-Modus zeigt das Zielportfolio, Dropzone, Dateiauswahl und CSV-Hilfe; Speichern war ohne Datei deaktiviert. Separate Seiten für Integrationen und Autosync-Einstellungen sind sichtbar. Upload, Vorschau, Konfliktbehandlung und Synchronisation wurden nicht ausgelöst.
- **D** — Parqet dokumentiert flatex-Abrechnungen für Kauf, Verkauf und Dividende. Verhalten bei anderen Formaten oder österreichischen Vorlagen wurde im Konto nicht getestet. [flatex PDF-Import](https://faq.parqet.com/de/articles/871917-flatex-pdf-import)
- **A/V** — Lokal parsen, Zielkonto vorab anzeigen, Buchungen und Summen vor Commit abstimmen. Dubletten, unerwartete Dokumenttypen und mehrdeutige Zuordnungen einzeln zeigen. Coinbase getrennt als lesenden, abstimmbaren Import führen.

## Einstellungen und Darstellung

- **B** — Portfolioeinstellungen als Dialog mit Name, Währung, Sichtbarkeit, Netto-/Brutto-Optionen, persönlicher Dividendenrendite, Assetgruppierung und sichtbarer Methode „Durchschnittswertverfahren“. Die Methode wurde nicht gewechselt. Accountseite mit Profil, Abo, Integrationen, Region, Erscheinungsbild, MFA und Autosync. Das Theme-Menü zeigt System, Hell und Dunkel. Aktiv war System bei dunkler Browserpräferenz und dunkler Oberfläche. Der manuelle Hell-Modus wurde wegen des Änderungsverbots nicht angewandt. Visuelle Hell-Details sind unbekannt.
- **A/V** — Region und Darstellung von fachlichen Bewertungsregeln und Importverbindungen trennen. Regeländerungen versionieren und angeben, ab welchem Stichtag Ergebnisse neu berechnet werden. Beide Themes auf Kontrast und Diagrammlesbarkeit prüfen.

## Responsive Verhalten

- **B · Dashboard** — Desktop mit eingeblendeter Sidebar, nebeneinander angeordneten Analyseblöcken und Holdings-Tabellen. Bei 768 CSS-Pixeln liegt die Sidebar außerhalb der sichtbaren Fläche, Rendite und Allokation erscheinen weiterhin zweispaltig und die Holdings haben Tabellenköpfe. Bei 390 CSS-Pixeln liegt die Sidebar ebenfalls außerhalb des Viewports, Rendite und Allokation stehen untereinander, und die Holdings erscheinen als gestapelte Einträge ohne Desktop-Spaltenköpfe. Es wurde kein horizontaler Überlauf der Dokumentfläche gemessen. Die Layoutbeobachtung stammt aus dem Browser-Viewport. Touch-Verhalten auf einem physischen Gerät wurde nicht verifiziert.
- **B · Unterseiten bei 390 CSS-Pixeln** — Aktivitäten blieben eine Gruppenliste ohne Tabelle. Die Portfolioübersicht blieb kartengebunden. Das Dividenden-Dashboard enthielt eine breite Tabelle innerhalb eines schmaleren Containers, ohne Überlauf der Dokumentfläche. Der globale Kalender zeigte die nach Datum gruppierte Liste. Die Gebührenanalyse hatte in der schmalen Ansicht beim geprüften Zustand keine sichtbare Desktop-Tabelle. Im Wertpapier- und im Cashdetail blieben die Diagrammtabs, Heatmap und Rendite erreichbar. Das Cashdetail hatte zusätzlich eine ins Fenster passende Tabelle. Der Portfolio-Dialog passte mit 340 CSS-Pixeln in die gemessene Dokumentfläche. Die Account-Einstellungen standen untereinander. Der Import zeigte Dateiauswahl und eine kompakte, ohne Datei deaktivierte Speichern-Aktion ohne Überlauf. Gesperrte Unteransichten konnten auch mobil nicht fachlich geprüft werden.
- **A/V** — Auf kleinen Displays Scope, Zeitraum und Herkunft der Daten sichtbar halten. Lesbare Karten für Positionen, begrenztes horizontales Scrollen für Vergleichsmatrizen und Diagrammwerte per Tap. Referenzprüfungen für alle Zielrouten stehen im [Designsystem](../design/design-system.md).
