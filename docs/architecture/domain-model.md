# OpenPortfolio-Domänenmodell

Alle Rechenregeln hier sind vorgeschlagene OpenPortfolio-Konventionen. Die Beobachtungen zu Parqet und die Grenzen der Referenz stehen in der [UI-Analyse](../analysis/parqet-ui-analysis.md).

## Modulzuschnitt

Go als schlanker modularer Monolith mit eingebetteter SQLite-Datenbank (`modernc.org/sqlite`, WAL-Modus, `STRICT`-Tabellen und versionierten SQL-Migrationen) sowie `go:embed`-Auslieferung der React-PWA. Die Module **Ledger**, **Import**, **Marktdaten**, **Bewertung/Performance**, **Finanzierung**, **Kontoansichten** und **Backup/Betrieb** teilen dieselbe lokale SQLite-Datenbank mit strikten Transaktionsgrenzen. Jeder Bereich verantwortet seine eigenen Tabellen und Schreiboperationen. Bewertung, UI und MCP nutzen gemeinsame deterministische Abfragen ohne LLM-Abhängigkeit. Kein Mandantenschlüssel und kein Mehrbenutzermodell. Der Nutzerzugriff erfolgt als ein lokaler Eigentümer, der MCP-Client erhält eine eigene lesende technische Identität.

| Objekt | Wichtige Felder und Beziehungen |
| --- | --- |
| Portfolio | ID, Name, Basiswährung EUR, Archivstatus, Kontomitgliedschaften mit Gültigkeit. Ein Portfolio umfasst mehrere Cash-, Depot- und ggf. Kreditkonten |
| Ansicht | Name, Kontenauswahl oder Portfolioauswahl, Darstellungsfilter. Bei Überschneidungen wird die ID-Menge vereinigt. Fachlicher Scope und reine UI-Filter bleiben unterscheidbar |
| Konto | Typ Depot, Krypto, Cash oder Kreditverbindlichkeit, Anbieter, externe Kennung, Währung, Eigentumsgrenze, Gültigkeit. Kontoeröffnung und Anfangssaldo sind datierbar |
| Instrument | Stabile interne ID, Assetklasse, ISIN/WKN oder Krypto-Netzwerk und Asset-ID, Mengepräzision. Ein Symbol allein ist keine Identität |
| Notierung | Instrument, Handelsplatz, Währung, Anbietersymbol, Kursart und Gültigkeit. Ein Instrument hat mehrere mögliche Notierungen |
| LedgerEvent / LedgerLeg | Ereignistyp, Ereignis-/Buchungs-/Valutadatum, Konto, Instrument, Menge, Geldbetrag, Kosten/Steuern als Legs, Quelle, Versions-/Stornobeziehung. Ein Ereignis hat mindestens ein Leg |
| Lot / CostBasis | Aus dem Ledger erzeugter Einstand mit Zuordnungsregel und Regelversion. Für V1 FIFO als reproduzierbarer Vorschlag, Berichtslogik getrennt von etwaigen steuerlichen Einstandswerten |
| ImportBatch / ImportItem | Quelle, Zielkonto, Dokumenthash, Formatversion, Quellen-ID, Prüfstatus, Warnungen, freigegebene Ledgerereignisse. Revisionspfad für jede Buchung |
| PriceQuote / FxQuote | Bezugsobjekt, Quelle, beobachteter Zeitstempel, Gültigkeitsdatum, Abrufzeit, Dezimalwert und Quote-Konvention. Rohkurs für Bewertung und adjustierte Zeitreihe für Benchmark getrennt |
| ValuationSnapshot | Scope, Bewertungstag, Eingabe- und Methodenrevision, bekannte Teilwerte, Vollständigkeit und Preis-/FX-Provenienz. Reproduzierbar aus Ledger, Regeln und Kursen |
| CreditFacility | Kreditkonto, Vertragswährung, Kreditlimit, Sollzinsreferenz, Wechselkursregel, zugeordnete Sicherheitenkonten und aktive Regelversion |
| CollateralRule | Vertrag und Konto/Instrument oder Fallbackklasse, Gültigkeitsintervall, Beleihungssatz, Ausschluss und optional vertragliche Konzentrationsgrenze. Regeln innerhalb derselben Ebene überlappen sich nicht |
| StressScenario / StressResult | Preis-, FX- und Beleihungsschocks, Basisrevision, Ergebnis je Sicherheit, Limit, Ausnutzung und Gründe für fehlende Berechenbarkeit |
| DividendEvent | Instrument, Ex-/Zahltag, Währung, Betrag je Einheit, Quelle, Status. Gebuchte Forderung/Zahlung bleibt ein eigenes Ledgerereignis, Verknüpfung zur Ankündigung optional |

## Buchung und Abstimmung

- Ledger ist die verbindliche Herkunft von Position, Cash und Verbindlichkeit. Käufe, Verkäufe, Ein-/Auszahlung, Transfer, Ein-/Ausbuchung, Dividende, Zinsen, Gebühren, Steuer, Steuererstattung, Krypto-Umtausch und Korrektur erhalten explizite Typen. Splits ändern die Menge und den Stückeinstand ohne künstlichen Cashflow. Unbekannte Corporate Actions gelangen zur Prüfung.
- Alle Beträge werden als Dezimalwerte in Originalwährung geführt, Mengen separat. Backend-Berechnungen verwenden exakte Dezimalarithmetik (`cockroachdb/apd/v3` mit expliziter Präzision und Rundungsregel), und SQLite speichert Finanzwerte verlustfrei als kanonische Dezimalstrings (`TEXT` in `STRICT`-Tabellen, ohne Gleitkommakonvertierung oder lexikografische Sortierung). Skala, Rundung und Regelrevision gehören zum fachlichen Ergebnis; Anzeigerundung ändert keine persistierten Werte. Keine Gleitkommaarithmetik im Backend und keine implizite EUR-Konvertierung. Betrags- und Mengen-Legs haben atomare Buchungsgrenzen. Pro Abrechnung muss die Summe der Cash-Legs zum gebuchten Nettobetrag passen. Reine Bestandsüberträge ohne Abrechnungsbetrag behalten Einstand oder werden klar als unbekannt ausgewiesen.
- Bei Kauf und Verkauf spiegeln Menge und Cash unterschiedliche Einheiten. Ein Krypto-Umtausch enthält zwei Asset-Legs und ggf. ein Gebühren-Leg. Bei Fondsausschüttungen trennen Legs Bruttoertrag, Quellsteuer, weitere Steuern und Gebühren. Eine auf dem Beleg ausgewiesene Gebühr wird einmal gebucht.
- Interne Transfers tragen eine Partner-ID. Liegen beide Seiten im Scope, beträgt der externe Cashflow null. Liegt nur eine Seite im Scope, zählt der beizulegende Wert der Grenzbewegung. Nicht zugeordnete Transfers bleiben als offen markiert. Steuern, Gebühren und Kreditzinsen sind Ergebnisbestandteile.
- Kreditaufnahme auf eigenes Cashkonto erzeugt positiven Cashzugang und höhere Schuld mit gleichem Betrag. Tilgung reduziert Cash und Schuld. Fristgerecht gebuchte Zinsen sind Aufwand. Offene Zinsen kommen nur als eigene Verbindlichkeit hinzu, solange sie noch nicht im ausgewiesenen Kreditsaldo kapitalisiert wurden. Negative Fremdwährungssalden werden einmal als Schuldzuordnung erfasst.
- Ein Import darf bei Wiederholung dieselben Buchungen referenzieren. Korrekturen erfolgen über Storno/Ersatz und lösen Wiederaufbau ab dem frühesten betroffenen Buchungstag aus. SQLite-Constraints (partielle Unique-Indizes, FK-Constraints, Check-Constraints, Trigger) sowie serialisierte `BEGIN IMMEDIATE`-Schreibtransaktionen schützen Quellen-IDs, FK-Referenzen und konkurrierende Commit-Versuche.

## Historische Parqet-Migration

Ein freigegebener lokaler Export ist eine eigenständige Quelle mit Importrevision. Das importierte Ledger ist fachlich maßgeblich; exportierte Performance- oder Bewertungssummen dienen nur der Abstimmung. Bei unvollständiger Historie kann ein dokumentierter Anfangsbestand mit Datum und fehlendem Einstand übernommen werden. Damit beginnt die berechenbare Historie frühestens am belegten Stichtag.

Der Cutover je Konto legt Datum, primäre Folgequelle und Überlappungszeitraum fest. Abgleich startet mit belastbaren Quellreferenzen; ersatzweise dient ein Fingerabdruck aus Datum, Instrument, Menge, Typ, Währung und Betragsbestandteilen als Kandidatenfilter. Eine mehrdeutige Zuordnung wird vor Commit entschieden. Importbericht hält Quelldatum, geprüfte Treffer, neue Buchungen, Konflikte und Saldenkontrolle fest. Reihenfolge bei Migrationsläufen darf Mengen und Buchungssummen nicht verändern. Quellenhistorie und Auflösung bleiben pro Ledgerereignis referenzierbar.

## Bewertung und Kennzahlen

Bewertungsstichtag ist das lokale Ende eines Kalendertags in der eingestellten Zeitzone. Eine Bewertung nutzt ausschließlich Kurs- und FX-Beobachtungen mit wirtschaftlicher Gültigkeit bis zu diesem Zeitpunkt. Transaktions-FX folgt bei vorhandener Abrechnung dem tatsächlich ausgewiesenen Kurs. Für Bewertungen gilt die gewählte historische Referenz. Bei FX in Fremdwährung je EUR ergibt sich EUR durch Division. Für Wertpapiere sind Handelskalender, für Krypto der definierte UTC-Tagesabschluss zu berücksichtigen. Über Börsenferien gilt der letzte gültige Kurs innerhalb einer quellenspezifischen Frist. Danach zeigt der Datensatz einen veralteten Status. Unbekannte Werte bleiben offen.

| Kennzahl | V1-Konvention |
| --- | --- |
| Positionswert | Menge × lokaler Stückkurs × EUR pro Kurseinheit am Stichtag |
| Bruttovermögen | Summe bewerteter Long-Positionen plus positiver Cashsaldo je Konto |
| Verbindlichkeiten | Positiver Betrag je Kredit oder zugeordnetem negativem Cashsaldo, plus separat geschuldete Zinsen ohne Doppelerfassung |
| Nettovermögen | Bruttovermögen minus Verbindlichkeiten. Bei Lücken bekannten Teilwert separat liefern |
| Exposure-Gewicht | Positiver Gruppenwert ÷ Bruttovermögen. Bei Lücken bekannte Abdeckung ausweisen; bei fehlendem Nenner keine Prozentzahl |
| Realisiert / unrealisiert | Nettoerlös vor persönlicher Steuer minus zugeordnete Kostenbasis der verkauften Stücke / Marktwert minus verbleibender Einstand. Einstand umfasst Erwerbskosten, Abwicklungskosten mindern den Erlös. Die Kostenansicht zeigt die Gebühren als erläuterte Teilmenge |
| Ausschüttung netto | Gebuchter Bruttoertrag minus zugeordnete Steuern und Gebühren, inklusive späterer Korrekturen. Originalbeträge und FX getrennt verfügbar |
| TWR | Tägliche Faktoren `(V_Ende + Auszahlungen) / (V_Anfang + Einzahlungen)`, geometrisch verketten und eins abziehen. Ein- und Auszahlungen sind positive externe Flussbeträge. Tageskonvention ist Einzahlung zum Anfang und Auszahlung am Ende. Nichtpositive Kapitalbasis oder lückenhafte Bewertung beenden das berechenbare Segment |
| IZF | XIRR-artige Nullstelle für datierte externe Flüsse aus Eigentümersicht, mit negativem Startwert, positiven Entnahmen und positivem Endwert. Annualisierung nach tatsächlichen Kalendertagen/365. Mehrdeutige Nullstellen, fehlende Vorzeichen und nicht auflösbare Fälle liefern Gründe |
| Drawdown | Differenz zum bisherigen Höchststand relativ zum Höchststand, standardmäßig auf dem verketteten TWR-Index. Datenlücken unterbrechen die Reihe; Null/Negativbasis ergibt keinen Prozentwert |
| Benchmark | Gleiche Start-/Enddaten und EUR-Umrechnung, gemeinsamer verfügbarer Basiswert 100. Preisindex und Total Return explizit unterscheiden, keine stillen Quellenwechsel |

Standard-Scope für Rendite ist das vollständig bewertete Nettovermögen der ausgewählten Konten. Gross-Asset-Performance kann später als eigene Sicht mit eigener Cashflow-Grenze ergänzt werden. Vorproduktionsabnahme umfasst Periodenstart und -ende, Dividendentag, Umschichtung, Einmalzahlung, Kreditaufnahme, Rückdatierung, Cashflow bei negativem Netto und Datenlücke.

## Kreditrisiko und Stress

Vertragsregel vor Standardwert. Instrument-/Kontoregel vor Klassenregel. Jede Berechnung referenziert Vertrags- und Regelrevision. Für Kredit und Sicherheiten zuerst in die Vertragswährung umrechnen. Nur zulässige Positionen des verpfändeten Kontos zählen. Coinbase-Konten und deren Cash sind aus Flatex-Sicherheiten ausgeschlossen, auch wenn sie in derselben Gesamtansicht erscheinen. Mehrfachverpfändung erfordert eine explizite Aufteilung, andernfalls wird die Berechnung als offen gekennzeichnet. Bei fehlender Regel, Kurs oder FX ist ein bekannter Mindestwert separat darstellbar. Der Risikostatus bleibt dann unvollständig.

- Beleihungswert je Position = anrechenbarer Marktwert × gültiger Beleihungssatz, danach vertragliche Kappungen anwenden. Kappungsreihenfolge und ggf. Überschneidung sichert die getestete Vertragsrevision.
- Verfügbare Deckung = Minimum aus Kreditlimit und Summe der Beleihungswerte. Puffer = verfügbare Deckung minus genutztem Saldo einschließlich vertraglich relevanter offener Zinsen. Ausnutzung = genutzter Saldo ÷ verfügbare Deckung, sofern Deckung positiv.
- Für vertraglich bekannte Warn- und Nachschussschwellen eigene Felder führen. Negativer Puffer heißt modellierte Unterdeckung. Einen vertraglichen Margin-Call-Status nur ausgeben, wenn die betreffende Vertragsregel dokumentiert und konfiguriert ist.
- Ein Szenario friert Basisstichtag, Kurse und Vertragsrevision ein. Globaler Schock, Klassenschock und Instrument-Override haben eine definierte Priorität, jeweils der spezifischste Wert pro Dimension. Beleihungsschocks in Prozentpunkten, effektiver Wert zwischen 0 und 100 %. Ergebnis zeigt neuen Beleihungswert, Puffer, Ausnutzung und größte Beiträge. Das Ledger bleibt unverändert.

Synthetisches Abnahmebeispiel. Anlagen 100.000 EUR, Cash 10.000 EUR und Schuld 30.000 EUR ergeben 80.000 EUR netto. Bei einem Limit von 70.000 EUR und 60 % Beleihung ergibt sich ein Puffer von 30.000 EUR. Nach einem Preisrückgang um 25 % und einer Beleihungsrate von 40 % sinkt der Puffer auf null. Das Beispiel nimmt eine einzige verpfändete Position und keine weiteren Vertragskappungen an.
