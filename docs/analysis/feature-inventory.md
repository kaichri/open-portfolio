# Priorisierte Feature-Matrix

**B** steht für direkt beobachtet, **D** für öffentlich dokumentiert, **G** für sichtbaren Zugang mit Tarifsperre, **A** für eine abgeleitete oder explizit vorgegebene Anforderung und **V** für einen eigenen Vorschlag. **P0** gehört zum ersten produktiven Single-User-Stand, **P1** ergänzt erweiterte Prüfung und Analyse, **P2** folgt bei Bedarf. M1–M6 verweisen auf die [Roadmap](../roadmap.md).

| ID | Parqet-Evidenz | OpenPortfolio-Umfang | Typ | Priorität | Etappe und Abnahme |
| --- | --- | --- | --- | --- | --- |
| F01 | B · Dashboard mit Metriken und Wertverlauf | Bilanz mit Anlagen, positivem Cash, Schulden, Nettovermögen, Datenstand | A | P0 | M2 · Testbilanz stimmt in Depot- und Gesamtansicht |
| F02 | B/G · Portfolio-Karte, Ansichten gesperrt | Flatex und Coinbase separat, Gesamtansicht, gespeicherte Kontenauswahl | A | P0 | M1–M3 · Auswahl zählt jedes Konto einmal; interner Transfer saldiert |
| F03 | B · Holdings und Detail erreichbar | Offene/geschlossene Position, Menge, Einstand, Bewertung, Position → Buchung | A | P0 | M2 · Detail und Liste stimmen zum selben Stichtag überein |
| F04 | B · Monatsgruppen, Filter, Detail | Ledger, Buchungsdetails, Korrekturspur und Quellenbezug | A | P0 | M1–M2 · Netto und Einzelbestandteile vollständig abstimmbar |
| F05 | B/D · PDF/CSV-Einstieg, flatex öffentlich belegt | Lokaler PDF-Import mit Klassifikation, Vorschau, Dubletten und Commit | A | P0 | M1 · Synthetische Kauf-, Verkauf- und Dividendenvorlagen plus Fehlerfälle |
| F06 | B · Integrationskatalog; keine Coinbase-Funktion verifiziert | Lesender Coinbase-Backfill und inkrementeller Sync, Transfertypen, Abstimmung | A | P0 | M3 · Überlappende Sync-Fenster erzeugen keine Duplikate |
| F07 | B · EUR-Anzeige, Umrechnungsdetails unbekannt | Historische EUR-Bewertung mit Quellen- und FX-Provenienz | A | P0 | M2 · Fremdwährung, Börsenferientag und veralteter Kurs korrekt markiert |
| F08 | B · Wertentwicklung, Drawdown, IZF und TTWROR sichtbar | Historische Bilanz, Drawdown, TWR und IZF mit Methodik und Qualitätsstatus | A | P0 | M2 · Ein-/Auszahlung verändert TWR im Test ohne Marktbewegung nicht |
| F09 | B · Prozentanteile; G · Gewichtungsanalyse | Bruttoallokation nach Klasse und Konto, Drill-down | A/V | P0 | M2 · Gewichte auf bekanntem Brutto-Nenner; fehlende Bewertung sichtbar |
| F10 | B · negativer Cashposten; eigenes Kreditmodell nicht belegt | Cash, Kredit, Kreditrahmen, separate Zinsen und Tilgung | A | P0 | M1–M2 · Auszahlung auf internes Konto erzeugt keinen Nettovermögenssprung |
| F11 | Keine Sicherheitenansicht beobachtet | Beleihungswerte je Sicherheit und Vertrag, Puffer, Datenwarnung | A | P0 | M4 · Vertragliche Grenzfälle und fehlende Regeln geprüft |
| F12 | Kein Szenario beobachtet | Einzel-/Gruppenschocks für Preis, FX und Beleihung; Margin-Call-Schwelle | A | P0 | M4 · Basisszenario deckungsgleich; negatives Ergebnis wird begründet |
| F13 | B · Gebühren-/Steuersummen; G · Steuerdetail | Erfasste Gebühren, einbehaltene Steuern, Brutto-Netto-Überleitung | A | P0 | M1–M2 · Abrechnungssummen stimmen; keine Doppelbuchung |
| F14 | B · Dividendendashboard | Gebuchte Ausschüttungen mit Monat und Brutto/Steuer/Netto | A | P0 | M2 · Storno und Quellsteuer in Originalwährung korrekt |
| F15 | B · Desktop und mobiles Dashboard; System/Hell/Dunkel auswählbar | Responsive PWA, beide Themes, Tastatur-/Touch-Bedienung | A | P0 | M2–M5 · 390/768/1440 px, Installierbarkeit und Offline-Zustand |
| F16 | Produktanforderung | Betrieb auf Synology NAS, privates HTTPS über Reverse Proxy/VPN, Backup und Restore | A | P0 | M5 · Restore auf isolierter Instanz und Test von außerhalb des privaten Netzes |
| F17 | B/G/D · Vergleich UI deaktiviert, öffentlich beschrieben | Zeitgleiche Benchmark-Reihen in EUR mit gekennzeichnetem Return-Typ | A | P1 | M6 · Vergleich startet normiert, Datenlücke und Return-Typ klar |
| F18 | B · Kalender Raster/Liste; G · kommende Portfolioausschüttungen | Eigener Kalender mit bestätigten und optional geschätzten Terminen | A/V | P1 | M6 · Ex-/Zahltag, Forecast-Status und erzielte Zahlungen getrennt |
| F19 | B · TER-Tabelle, Methodik unbekannt | Separate, beschriftete TER-Schätzung auf historisch gewichteten Beständen | A/V | P1 | M6 · Keine Addition zur Summe tatsächlich abgerechneter Gebühren |
| F20 | B · Integrationskatalog; externer KI-Client ist Projektanforderung | MCP-Lesezugriff für externe KI-Clients auf Bilanz, Positionen, Performance und Kreditstatus | A | P1 | M6 · Tool-Zugriff über privates Netz, versionierte Ausgabe und minimierte Felder |
| F21 | Externe Abhängigkeit | Market Monitor nach Vertragsprüfung als Kursadapter, sonst separater Feed | A | P0-Entscheid | M0/M2 · Abdeckung, Herkunft und Historie im Vergleich belegt |
| F22 | B · weitere Produktbereiche sichtbar | Flexible Tags, weitere Importquellen und Zusatzanalysen nach Nutzungsbedarf | V | P2 | Nach M6 · konkreter Bedarf und belastbare Datenquelle |
| F23 | G · CSV-Export war im beobachteten Tarif gesperrt | Freigegebene Parqet-Historie lokal migrieren, mit Cutover und Überschneidungsabgleich | A | P0 | M0/M1 · Synthetischer Export, Saldenabgleich, offener Konflikt und erneute Übernahme geprüft; reale Formate nur nach Nachweis |

Monatsmatrix und Diagrammvarianten folgen dem Informationsbedarf. Parqet-Tarife, Community, Werbung und öffentliche Portfolioteilung liegen außerhalb der Single-User-Roadmap. Die Projektpriorisierung setzt bei Kontenabstimmung, Bewertung und Risiko an.
