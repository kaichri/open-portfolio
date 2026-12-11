# Responsive Layout und Informationsdichte

## Parqet · gemessener Ausschnitt

Dashboardkontrollen und Geometrie am angemeldeten Browser. Die Maße beziehen sich auf CSS-Pixel. Die klassische Scrollbar beanspruchte 15 Pixel. Seitenhöhe, Zeilenhöhe und Kartenabmessung ändern sich mit Inhalt, Auswahl und verfügbarer Breite. Die Einzelwerte sind Messproben. [Bereinigte Wireframes](../references/parqet/README.md) · [Berechnete CSS-Werte](design-tokens.json)

| Viewport | Hauptfläche und Navigation | Gewicht von Diagramm, Kennzahlen und Tabellen |
| --- | --- | --- |
| 1.920 × 1.080 | Dokument 1.905 breit, Sidebar 256, Portfolioheader 1.649 × 366 ab y=64. Innerer Einstieg x=288 | Zwei Chartblöcke ab y=478, je etwa 783 breit. Holdings-Tabelle 1.585 breit, Probezeile 75 hoch. Im ersten Viewport dominieren Header und Charts |
| 2.560 × 1.440 | Dokument 2.545 breit, Sidebar 256, Portfolioheader 2.289 × 366. Innerer Einstieg weiter x=288 | Zwei Charts von rund 1.103 Breite. Holdings-Tabelle 2.225 breit. Untere Blöcke können früher sichtbar werden; Positionen hängen vom Inhalt und den übrigen Karten ab |
| 768 × 900 | Dokument 753 breit. Drawer 256, geschlossen links außerhalb der Fläche. Header im Zustand 539 hoch, innerer Abstand 32 | Einzelnes Chartpanel 689 breit. Rendite und Allokation nebeneinander. Holdings sinnvoll nur mit interner Scrollfläche; Probe 819 breite Tabelle und 109 hohe Zeile. Im Messzustand hatte das Dokument 17 px zusätzlichen horizontalen Überlauf |
| 390 × 844 | Dokument 375 breit, oberer Suchkopf etwa 63 hoch, innerer Abstand 16. Geöffneter Drawer 384 breit, Portfolio-Dialog 340 breit | Hoher, vertikal gestapelter Portfolioheader, danach Chartbereich, Rendite und Allokation übereinander. Chartleiste 343 × 60, Positionen als gestapelte Einträge. Kein globaler horizontaler Überlauf in der Probe |

Bei 767/768 wechselten Rendite und Allokation von übereinander auf nebeneinander. Bei 1.279/1.280 rückte der Header um 256 px ein und die Sidebar war fest sichtbar. Bei 1.535/1.536 wurde das bis dahin gemeinsame Chartpanel in Wertentwicklung und Performance aufgeteilt. Die gesetzte Parqet-Theme-Auswahl blieb System mit dunkler Browserpräferenz. Light-Styles, Schatten geöffneter Overlays und Gewinn-/Verlustschriftfarben sind ungeprüft. Beobachtete Diagrammfarben gelten nur für die zwei gemessenen Panels.

Weitere Unterseiten wurden bereits im [mobilen Phase-1-Befund](../analysis/parqet-ui-analysis.md#responsive-verhalten) beschrieben.

## OpenPortfolio · Zielverhalten

| Breite | App-Shell und Inhalt | Dichte und Priorität |
| --- | --- | --- |
| 320–767 | Einspaltig mit 16 px Abstand. Vier Primärziele und „Mehr“. Kurzer Header mit Scope und Stichtag | Nettowert und Kreditstatus zuerst, danach Chart und Detailkennzahlen. Positionen als Karten. Filter im Sheet, Kalender als Tagesliste |
| 768–1.199 | Navigation im Drawer, Kartenraster mit zwei Spalten. Primärchart über beide Spalten bei zu wenig Platz | Tabellendarstellung mit Kernspalten Name, Wert, Ergebnis und Gewicht. Verbleibende Spalten ausklappbar |
| 1.200–1.679 | Feste 224-px-Navigation, Inhaltsabstand 24 px, volle Tabelle | Vermögensbilanz und Kreditkarte neben dem Hauptchart, wenn die Spalten ausreichende Textbreite haben |
| Ab 1.680 | Zentrierter Inhalt bis 1.728 px, optional rechte Spalte für Kreditstatus oder Quellenqualität | Hauptchart nutzt die freie Breite. Performancevergleich auf eigener Route, Zusatzspalte nur bei genügend Platz |

Die Breakpoints sind Implementierungsvorgaben für OpenPortfolio. Bei 390 px beginnt der Hauptinhalt mit einer erfassbaren Bilanz. Der nächste vertikale Schritt zeigt die Charts. Bei 1.920/2.560 px bleiben Tabellenzeilen kompakt und Diagrammlegenden am Chart. Ein enges Grid darf den Inhalt neu anordnen. Sticky Navigation und Overlay dürfen bei 200 % Zoom keine Interaktion verdecken.

Schlüsselwerte je Liste zuerst sichtbar halten. Die Dividendenmatrix und die Aktivitätsdetails können gezielt scrollen oder aufklappen. Ein einzelner Zahlenwert darf wegen Umbruch weder Einheit noch Vorzeichen verlieren. Die [Abnahmematrix](../testing/ui-acceptance.md) definiert Abstände, Überlauf und Visual-Regression-Prüfungen.
