# OpenPortfolio · Projektanweisungen

## Betrieb und Veröffentlichung

Deployment, Reverse Proxy, TLS, Backup und Restore sind in [docs/operations/nas-deployment.md](docs/operations/nas-deployment.md) beschrieben. Zugangsdaten, SSH-Schlüssel, Hostschlüssel und Betreiberparameter bleiben außerhalb des Repositories. Änderungen an produktiven Systemen, produktive Finanzdatenimporte und Veröffentlichungen erfolgen nur nach ausdrücklicher Freigabe. Die lokalen Docker-Prüfungen sind Entwicklungstests.

## Ziel und Architektur

OpenPortfolio ist eine selbst gehostete persönliche Single-User-PWA für Flatex und Coinbase. Sie zeigt Konten separat und konsolidiert, historische EUR-Bewertungen, Brutto- und Nettovermögen sowie den Wertpapierkredit mit konfigurierter Beleihung und Stressrechnung.

- **Premium-Frontend** mit React, TypeScript, Vite, Tailwind CSS, shadcn/ui, Motion, Apache ECharts, TanStack Table/Query/Router, Lucide Icons und Playwright. **Ressourcenschonendes Backend** als modularer **Go**-Monolith mit eingebetteter **SQLite**-Datenbank (`modernc.org/sqlite`, WAL-Modus, `STRICT`-Tabellen, versionierte SQL-Migrationen), `go:embed`-Auslieferung des kompilierten Frontends und On-Demand-PDF-Extraktion (`pdftotext -layout`). Docker Compose beschreibt eine schlanke Single-Container-Laufzeit (Non-Root, schreibgeschütztes Root-Dateisystem) für lokale Entwicklung und den Betrieb auf einem NAS (Synology DSM) mit privater Erreichbarkeit über ein privates Netz bzw. einen TLS-Reverse-Proxy.
- Das Ledger ist die alleinige Quelle für Bestand, Cash, Verbindlichkeit und Kosten. Bewertung/Performance, Finanzierung, Import und Marktdaten behalten ihre fachlichen Grenzen. UI und REST (`/api/v1/*`) teilen dieselben deterministischen Domain-Services. **Geplant für M6 (noch nicht implementiert):** ein MCP-Endpunkt (`/mcp`) im selben Go-Binary/Container mit getrennt berechtigten lesenden und schreibenden Operationen (inkl. optionalem CK-MCP-Adapter für externe KI-Clients), Bestätigungs-Gate, Idempotenz, Dublettenprüfung und Audit-Log. Externe Agents erhalten niemals direkten Datenbankzugriff, keine Originalbelege und keine Secrets. OpenPortfolio bleibt jederzeit unabhängig von externen KI-Diensten vollständig funktionsfähig; sämtliche Finanzberechnungen erfolgen deterministisch ohne LLM.
- Flatex-PDF, Coinbase-Sync und historisch bereitgestellte Parqet-Daten werden über getrennte Quelladapter importiert. Überlappungen bleiben prüfbar und dürfen keine doppelten Buchungen erzeugen. Coins und Coinbase-Cash sind Teil des Gesamtvermögens. Flatex-Sicherheiten werden ausschließlich aus den vertraglich qualifizierten Flatex-Konten bestimmt.
- Finanzarithmetik im Backend verwendet exakte Dezimalarithmetik (`cockroachdb/apd/v3`) mit expliziter Skala und Rundungsregel je Fachoperation — keine binären Gleitkommatypen für Geldbeträge oder Stückzahlen. SQLite speichert Finanzwerte verlustfrei als kanonische Dezimalstrings (`TEXT` in `STRICT`-Tabellen, keine lexikografische Sortierung numerischer Werte, keine SQLite-`REAL`/`SUM`-Konvertierung); REST und MCP übermitteln Dezimalstrings. Kurse, FX und Ledger behalten Herkunft, Datum und Revision. Fehlende Werte erhalten einen Status. Verbindliche Details stehen im [Domänenmodell](docs/architecture/domain-model.md) sowie in [ADR-0001](docs/adr/ADR-0001-backend-stack-and-modular-monolith.md) bis [ADR-0006](docs/adr/ADR-0006-sqlite-financial-integrity-wal-and-atomic-backup.md).

## Ressourceneffizienz und Betrieb

- Zielbudgets (reproduzierbar zu messen): Idle-RAM < 100 MB, Normalbetrieb < 200 MB, Idle-CPU nahe 0 %, lokale Standard-API-Abfragen p95 < 100 ms, schneller Container-Start, möglichst 1 dauerhaft laufender Prozess, keine unnötigen Hintergrund-Polling-Loops.
- SQLite ausschließlich auf lokalem Dateisystem betreiben (niemals SMB/NFS), verbindungsbezogene PRAGMAs (`foreign_keys=ON`, `busy_timeout`, `synchronous=FULL`, `journal_mode=WAL`) auf jeder Verbindung erzwingen und WAL-Wachstum kontrollieren.
- Atomare Backups per `VACUUM INTO` in eine temporäre Datei mit `PRAGMA integrity_check`, `PRAGMA foreign_key_check` und SHA-256-Prüfsumme vor atomarer Veröffentlichung; Originalbelege, Konfiguration und verschlüsselte Off-NAS-Backups einplanen und Restore tatsächlich testen.

## Arbeit im Repository

- Projektkonventionen vor der Änderung lesen. Kleine, fachlich abgeschlossene Schnitte bauen, bestehende Logik nutzen und keine unnötigen Abstraktionen, Enterprise-Frameworks oder Dienste einführen. Zeitverhalten, Persistenz und Referenzdaten müssen deterministisch testbar sein.
- Frontend mit klaren Datentypen, hoher Informationsdichte, flüssigen Animationen (`prefers-reduced-motion` beachten) und zugänglicher Semantik. Schreib- und Berechnungsregeln bleiben serverseitig verbindlich. Schemaänderungen ausschließlich über neue versionierte SQL-Migrationen; bereits angewandte Migrationen bleiben unverändert.
- Fachregeln mit nachvollziehbaren Golden Cases, echten SQLite-Integrationstests (inkl. Nebenläufigkeit, `go test -race`, `go vet`, Backup/Restore), React-Tests für isolierte UI-Zustände sowie Playwright für kritische Nutzerpfade absichern. [UI-Abnahme](docs/testing/ui-acceptance.md)
- Neue fachliche Konventionen, APIs, Importformate und Bedienpfade in den passenden Dokumenten aktualisieren. Referenzaussagen mit Quelle oder Beobachtungsgrenze kennzeichnen. Entscheidungen und offene Annahmen im [Handoff](HANDOFF.md) und als ADRs pflegen.

## Private Daten und produktive Systeme

- Im Repository und in Testartefakten ausschließlich synthetische Finanzdaten. Reale Belege, Exporte, Namen, Salden, Kontonummern, Sessiondaten und Geheimnisse gehören in Zugriffsspeicher außerhalb des Repositories. Daten in Tests, Screenshots, Logs und Fehlermeldungen minimieren.
- Coinbase-Zugriff lesend und serverseitig. Single-User-Authentifizierung trotz privatem Netz; UI und eine künftige MCP-Schnittstelle (getrennt nach Lese- und Schreibberechtigungen) haben getrennte Identitäten. PWA-Service-Worker cacht ausschließlich statische Assets, niemals private Finanzdaten. Marktdaten- und Monitoringadapter verwenden dokumentierte Schnittstellen und genehmigte Lizenzen. Proprietäre Parqet-Grafik, UI-Marke und Quellcode werden nicht übernommen.
- Änderungen an produktiven Systemen, Finanztransaktionen, Einstellungsänderungen oder Datenübernahme erfordern eine explizite Beauftragung. Tests laufen gegen lokale oder ausdrücklich freigegebene isolierte Umgebungen. Veröffentlichung und NAS-Deployment erfolgen innerhalb des jeweils autorisierten Auftrags.

## Definition of Done

Ein Arbeitspaket ist abgeschlossen, wenn seine fachlichen Akzeptanzfälle stimmen, Fehler, Parallelität, Wiederholung und Backup/Restore getestet sind, betroffene UI-Pfade und Zugriffskontrollen geprüft sind und API/Dokumentation zum Verhalten passen. Buchungen müssen abstimmbar und reproduzierbar bleiben. Offene Abweichungen werden mit Ursache und Auswirkung ausgewiesen. Für Freigaben gelten die [Roadmap](docs/roadmap.md) und die [priorisierte Feature-Matrix](docs/analysis/feature-inventory.md).
