# OpenPortfolio · Projektanweisungen

## Ziel und Architektur

OpenPortfolio ist eine selbst gehostete persönliche Single-User-PWA für Flatex und Coinbase. Sie zeigt Konten separat und konsolidiert, historische EUR-Bewertungen, Brutto- und Nettovermögen sowie den Wertpapierkredit mit konfigurierter Beleihung und Stressrechnung.

- Frontend mit React, TypeScript, Vite, Tailwind CSS, shadcn/ui, Apache ECharts und TanStack Table/Query. Backend als modularer Java-/Spring-Boot-Monolith mit PostgreSQL und Flyway. Docker Compose beschreibt lokale und private NAS-Laufzeit. Der Zielhost ist eine Synology DS423+ mit geplantem 18-GB-Ausbau, private Erreichbarkeit über Tailscale und HTTPS.
- Das Ledger ist die Quelle für Bestand, Cash, Verbindlichkeit und Kosten. Bewertung/Performance, Finanzierung, Import und Marktdaten behalten ihre fachlichen Grenzen. REST und lesendes MCP teilen denselben fachlichen Abfragepfad.
- Flatex-PDF, Coinbase-Sync und historisch bereitgestellte Parqet-Daten werden über getrennte Quelladapter importiert. Überlappungen bleiben prüfbar und dürfen keine doppelten Buchungen erzeugen. Coins und Coinbase-Cash sind Teil des Gesamtvermögens. Flatex-Sicherheiten werden ausschließlich aus den vertraglich qualifizierten Flatex-Konten bestimmt.
- Finanzarithmetik im Backend verwendet `BigDecimal` mit expliziter Skala und Rundungsregel je Fachoperation. PostgreSQL nutzt `numeric`, REST übermittelt Dezimalstrings. Kurse, FX und Ledger behalten Herkunft, Datum und Revision. Fehlende Werte erhalten einen Status. Verbindliche Details stehen im [Domänenmodell](docs/architecture/domain-model.md).

## Arbeit im Repository

- Projektkonventionen vor der Änderung lesen. Kleine, fachlich abgeschlossene Schnitte bauen, bestehende Logik nutzen und keine unnötigen Abstraktionen oder Pakete einführen. Zeitverhalten, Persistenz und Referenzdaten müssen deterministisch testbar sein.
- Frontend mit klaren Datentypen und zugänglicher Semantik. Schreib- und Berechnungsregeln bleiben serverseitig verbindlich. Schemaänderungen über neue Flyway-Migration. Im Testsystem angewandte Migrationen bleiben versioniert.
- Fachregeln mit nachvollziehbaren Golden Cases, Container-Integrationstests für PostgreSQL und Importtransaktionen, React-Tests für isolierte UI-Zustände sowie Playwright für kritische Nutzerpfade absichern. [UI-Abnahme](docs/testing/ui-acceptance.md)
- Neue fachliche Konventionen, APIs, Importformate und Bedienpfade in den passenden Dokumenten aktualisieren. Referenzaussagen mit Quelle oder Beobachtungsgrenze kennzeichnen. Entscheidungen und offene Annahmen im [Handoff](HANDOFF.md) pflegen.

## Private Daten und produktive Systeme

- Im Repository und in Testartefakten ausschließlich synthetische Finanzdaten. Reale Belege, Exporte, Namen, Salden, Kontonummern, Sessiondaten und Geheimnisse gehören in Zugriffsspeicher außerhalb des Repositories. Daten in Tests, Screenshots, Logs und Fehlermeldungen minimieren.
- Coinbase-Zugriff lesend und serverseitig. UI und MCP haben getrennte Identitäten, PostgreSQL bleibt intern. Marktdaten- und Monitoringadapter verwenden dokumentierte Schnittstellen und genehmigte Lizenzen. Proprietäre Parqet-Grafik, UI-Marke und Quellcode werden nicht übernommen.
- Änderungen an produktiven Systemen, Finanztransaktionen, Einstellungsänderungen oder Datenübernahme erfordern eine explizite Beauftragung. Tests laufen gegen lokale oder ausdrücklich freigegebene isolierte Umgebungen. Veröffentlichung und NAS-Deployment erfolgen innerhalb des jeweils autorisierten Auftrags.

## Definition of Done

Ein Arbeitspaket ist abgeschlossen, wenn seine fachlichen Akzeptanzfälle stimmen, Fehler und Wiederholung getestet sind, betroffene UI-Pfade und Zugriffskontrollen geprüft sind und API/Dokumentation zum Verhalten passen. Buchungen müssen abstimmbar und reproduzierbar bleiben. Offene Abweichungen werden mit Ursache und Auswirkung ausgewiesen. Für Freigaben gelten die [Roadmap](docs/roadmap.md) und die [priorisierte Feature-Matrix](docs/analysis/feature-inventory.md).
