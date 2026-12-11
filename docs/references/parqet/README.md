# Bereinigte Parqet-Referenzen

Die vier SVGs sind abstrahierte Wireframes aus sichtbarer Seitenstruktur und Messungen. Sie enthalten synthetische Kurven und ausschließlich generische Beschriftungen. Für die Dateien wurden keine Parqet-Screenshots gespeichert, eingebettet oder weitergegeben. Markenzeichen, private Namen, Beträge, Kontohinweise, Instrumentzuordnungen und Transaktionsdaten bleiben außerhalb der Referenzen. Die Wireframe-Farben haben keine Aussage zum Parqet-Theme.

| ID | Referenz und Teilbild | Beobachtetes Muster | OpenPortfolio-Bausteine |
| --- | --- | --- | --- |
| R01 | [01-dashboard-breit.svg](01-dashboard-breit.svg) · 1.920 × 1.080 und 2.560 × 1.440 | Portfolioheader, Rendite, Wertentwicklung und Performance im parallelen Raster, Allokation, Holdings | Vermögensbilanz, Zeitreihen, Allokation, Positionsliste |
| R02 | [02-portfolio-details.svg](02-portfolio-details.svg) · Portfolioauswahl | Wechsler und globaler Portfolio-/Ansichtenbereich. Erstellung im beobachteten Tarif gesperrt | Kontextwähler, Portfolioverwaltung |
| R03 | [02-portfolio-details.svg](02-portfolio-details.svg) · Holdings | Gruppen, Tabelle, kombinierte Spalten und Auswahlmenü | Positionstabelle und Positionskarten |
| R04 | [02-portfolio-details.svg](02-portfolio-details.svg) · Instrumentdetail | Portfolioabhängige Detailseite mit Kurstabs, Rendite und Verlauf | Positionskopf, Chartpanel, Aktivitätsliste |
| R05 | [02-portfolio-details.svg](02-portfolio-details.svg) · Cashdetail | Cash in der Holdingliste, eigener Kontoverlauf und Zinsinformationen | Kontenübersicht, Cashdetail; Kreditmodell separat spezifiziert |
| R06 | [03-aktivitaet-ertrag-dialoge.svg](03-aktivitaet-ertrag-dialoge.svg) · Aktivitäten | Filterleiste, Monatsgruppen, Zeilenexpander | Aktivitätsliste, Filter, Buchungsdetails |
| R07 | [03-aktivitaet-ertrag-dialoge.svg](03-aktivitaet-ertrag-dialoge.svg) · Dividenden | Diagrammmodus, Jahresmatrix und Ertragstitel | Ertragszeitreihe, Ausschüttungsmatrix, Titelübersicht |
| R08 | [03-aktivitaet-ertrag-dialoge.svg](03-aktivitaet-ertrag-dialoge.svg) · Import | Menü → Dateimodus → Ziel und Dateiauswahl | Importdialog und Prüfansicht |
| R09 | [03-aktivitaet-ertrag-dialoge.svg](03-aktivitaet-ertrag-dialoge.svg) · Einstellungen | Gruppen am Stück, separates Portfolioformular und Theme-Menü | Einstellungen, Theme- und Konfigurationskontrollen |
| R10 | [04-responsive.svg](04-responsive.svg) | 768/390 CSS-Pixel, Karte statt Tabelle, mobiler Drawer | Responsive App-Shell, Positionslistenvarianten |

## Detailreferenz für Einblendungen, Filter und Hinweise

- **Zeitraum** — Menü hängt an der aktuellen Periode. Vordefinierte Perioden stehen in einer Liste. Der manuelle Bereich trägt im Basistarif einen Sperrhinweis.
- **Chart-Legende** — Serien erscheinen unter der Plotfläche und signalisieren den Ein-/Aus-Zustand. Hilfe am Element beschreibt den Solo-Modus. Numerische Punkt-Tooltips wurden nicht sicher beobachtet. Der geplante Tooltip steht in der [Interaktionsspezifikation](../../design/interaction-spec.md).
- **Holdings-Spalten** — Menü mit Mehrfachauswahl neben den Tabellenköpfen. Die aktiven Optionen Position, Kursgewinn und Allokation waren markiert. Weitere Einträge sind Einstieg, Intervallstart, Dividenden, Realisiert, Gewinn, IZF und TTWROR.
- **Aktivitätsfilter** — Drei unabhängige Auswahleinstiege über der Liste. Der Holdingfilter unterscheidet offene und verkaufte Positionen. Ein eigener Expander öffnet Zeilendetails und ist von Verwaltungsaktionen getrennt.
- **Mobiles Menü** — Icon links im Kopf öffnet das Panel. Der geschlossene Drawer liegt außerhalb der sichtbaren Fläche. Die geöffnete Variante zeigt Kontext, Navigation und einen Schließen-Knopf. Der beobachtete Öffner hatte keinen zugänglichen Namen.

Gemessene Geometrie und Herkunft stehen unter [Responsive Layout](../../design/responsive-layout.md) und [Design-Tokens](../../design/design-tokens.json). Der dokumentierte Dark Mode war über die Systempräferenz wirksam. Für den hellen Parqet-Modus ist lediglich der Menüeintrag bestätigt.
