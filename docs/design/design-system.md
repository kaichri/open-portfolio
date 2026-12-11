# OpenPortfolio-Designsystem

## Richtung

**V** · Eigenständige Finanzarbeitsoberfläche mit neutralem Grundraster, gezieltem Blau für Interaktion und klaren Stichtagen. Die Übersicht beginnt mit einer Vermögensbilanz und einem kompakten Kreditstatus. Danach folgen Verlauf und Handlungsbedarf. Tabellen behalten durchgängig denselben Spaltenrhythmus. Die Gestaltung verwendet Textmarke, eigene Icons aus einer frei lizenzierten Bibliothek und neutrale Instrumentkürzel.

**A** · Deutsch als Startsprache, EUR als Bewertungswährung. Originalwährung bleibt in der Buchung und im Kursdetail sichtbar. Datum in der konfigurierten Zeitzone, Startwert `Europe/Vienna`. Absolute Beträge, Prozentwerte und Einheiten explizit auszeichnen. Zahlen rechtsbündig und tabellarisch setzen. Rundung im UI hängt von der Instrumentpräzision ab, Gesamtsummen werden aus ungerundeten EUR-Werten gebildet.

## Vorgeschlagene Tokens

| Rolle | Hell | Dunkel | Verwendung |
| --- | --- | --- | --- |
| Hintergrund | `#F3F6FA` | `#10161F` | Seitenfläche |
| Oberfläche | `#FFFFFF` | `#18222F` | Tabellen, Karten, Dialoge |
| Text primär | `#172334` | `#E9EFF7` | Kennzahlen und Beschriftung |
| Text sekundär | `#4F6075` | `#A7B7C9` | Datenstand und Einheiten |
| Akzent | `#244DB3` | `#A2B8FF` | Links, Fokus und aktive Auswahl |
| Trennlinie | `#D4DEEA` | `#34475F` | Dekorative Trennung |
| Positiv | `#116344` | `#75DBAB` | Positiver Ergebnisstatus |
| Negativ | `#A4313A` | `#FF9D9F` | Verlust oder Unterdeckung |
| Warnung | `#7D5000` | `#F7C368` | Risiko und veraltete Daten |

Die Farben sind Entwurfswerte. Weiterführende Vorgaben zu Breiten stehen in [Responsive Layout](responsive-layout.md), maschinenlesbare Messungen und Entwurfswerte getrennt in [Design-Tokens](design-tokens.json). Kontrast für normalen Text mindestens 4,5:1 und für große Schrift und bedeutungstragende UI-Grenzen mindestens 3:1 an den tatsächlich kombinierten Flächen prüfen. Komponentenstatus zusätzlich durch Text, Vorzeichen, Symbol oder Linienmuster codieren. Fokusindikatoren von Trennlinien unterscheiden. Schriftvorschlag Instrument Sans mit Systemfallback, tabellarische Ziffern für alle Messwerte. Typografie 12/14/16/20/28/36 px, Abstände 4/8/12/16/24/32 px, Radius 6 px in Tabellenkontrollen und 10 px für große Flächen. Assets und Schriftdateien lokal bündeln.

## Layout und Interaktion

| Referenzbreite | Layout | Datenobjekte |
| --- | --- | --- |
| 390 px | Einspaltig, vier primäre Ziele plus „Mehr“, Kontext in kompaktem Kopf | Positionskarten, zusammengefasste Header, Filter im Sheet, Kalenderliste |
| 768 px | Zweispaltige Karten, einklappbare Navigation | Schmale Tabellen mit priorisierten Spalten, Details im Sheet oder als Seite |
| 1.440 px | Navigation links, Inhaltsraster mit bis zu zwölf Spalten | Volle Spaltenauswahl, Diagramme und Bilanz nebeneinander, Detail als eigene Route |

Breiten sind Testpunkte. Darstellung ergibt sich aus dem Platz der Komponente. Bei 320 px und 200 % Zoom bleibt der Inhalt bedienbar. Tabellen mit vielen Zeitspalten dürfen in ihrem eigenen Container scrollen. Sticky Elemente dürfen Inhalte und Fokus bei Zoom oder geöffnetem Tastaturfeld nicht verdecken. Mindestzielgröße 44 × 44 px für zentrale Touch-Aktionen.

## Charts und Tabellen

- ECharts mit gemeinsamen Zeitachsen, konsistenter EUR- und Prozentformatierung, alternativem Datenabriss als Text oder Tabelle. Hover und Tap zeigen Stichtag, Wert und Datenstatus. Einheit und Renditemethode erscheinen in der Legende oder am Titel. Fehlende Segmente bleiben als Lücke sichtbar.
- Vergleichsreihen verwenden zugleich Farbe und Strichmuster. Farblogik berücksichtigt helle und dunkle Hintergründe. Der aktive Zeitraum erhält klare Fokuszustände. Animationen respektieren reduzierte Bewegung.
- TanStack Table liefert sortierbare Header und konfigurierbare Spalten. Die UI zeigt Richtung und aktuelle Sortierregel. Filter wirken auf Tabelle, Zusammenfassung und Exportumfang einheitlich. Mobil steht die wichtigste Kennzahl des Bereichs neben dem Namen.
- shadcn/ui liefert zugängliche Grundbausteine mit Tailwind-Tokens. Dialoge erhalten Namen, Fokusführung und Escape-Verhalten. Finanzielle Schreibaktionen zeigen eine Vorabübersicht und ein verifizierbares Ergebnis.

## Zustände

Laden hält den Tabellen- und Kartenplatz stabil. Ein leeres Portfolio führt zum Import. Ein leeres Filterergebnis führt zum Zurücksetzen des Filters. Teilbewertung zeigt die Anzahl fehlender Positionen und einen Betrag nur mit Kennzeichnung. Eine Störung bietet Wiederholen und zeigt den letzten Datenstand, sofern verfügbar. Die PWA zeigt bei Verbindungsverlust eine klare Offline-Ansicht und speichert nur ihre Anwendungshülle.

Abnahme je Zielroute in beiden Themes auf Tastatur, Screenreader-Grundpfade, Touch und responsive Darstellung. Praktische Bausteine und Zustände stehen im [Komponentenkatalog](component-catalog.md).
