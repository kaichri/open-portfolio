# ADR-0001: Backend-Stack, Single-Container-Architektur und Ressourcenbudgets

- **Status:** Angenommen (revidiert nach Architekturreview am 2026-12-11; ersetzt den ursprünglichen Java-/Spring-Boot-/PostgreSQL-Vorschlag vor M1-Implementierung)
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

OpenPortfolio ist eine selbst gehostete persönliche Single-User-PWA auf einer gemeinsam genutzten Synology DS423+ (18 GB RAM), auf der bereits weitere selbst gehostete Dienste und künftig ein eigener Worker MCP für hybride lokale/cloudbasierte KI-Orchestrierung laufen. Das Architekturreview verglich `Go + SQLite`, `Go + PostgreSQL`, `TypeScript + Fastify + SQLite`, `TypeScript + Fastify + PostgreSQL` und `Java + Spring Boot + PostgreSQL`.

## Entscheidung

1. **Backend-Stack:** Modularer **Go**-Monolith mit eingebetteter **SQLite**-Datenbank (`modernc.org/sqlite`, reines Go ohne CGO) und exakter Dezimalarithmetik via **`cockroachdb/apd/v3`**.
2. **Frontend & Auslieferung (`go:embed`):** Das Premium-Frontend (React, TypeScript, Vite, Tailwind CSS, shadcn/ui, Motion, Apache ECharts, TanStack Table/Query/Router, Lucide Icons, PWA, Playwright) wird zu statischen Assets gebaut und per `go:embed` direkt über das Go-Binary auf derselben Origin ausgeliefert.
3. **Single-Container-Deployment:** Ein einziger schlanker Non-Root-Docker-Container mit schreibgeschütztem Root-Dateisystem (`read_only: true`, beschreibbare Volumes nur für `/data` und temporäres `tmpfs` `/tmp`), 1 dauerhaft laufender Prozess, kein separater DB-Server-Daemon und kein permanenter Hintergrund-Polling-Verkehr.
4. **Lokale PDF-Extraktion:** Gekapseltes Interface `PdfTextExtractor` mit On-Demand **`pdftotext -layout`** (`poppler-utils`) ohne Shell-Aufruf, mit striktem Timeout, Dateigrößenlimit und Prozessbeendigung unmittelbar nach Extraktion (0 MB Idle-RAM).
5. **Standardisierte Integration & strikte KI-Unabhängigkeit:**
   - `/api/v1/*` (REST) und `/mcp` (lesendes Streamable-HTTP MCP in M6, eigene technische Identität) teilen dieselben deterministischen Abfrage-Services.
   - Keine enge Kopplung an OpenClaw oder Worker MCP. OpenPortfolio bleibt jederzeit ohne KI-Dienste vollständig funktionsfähig. Sämtliche Finanzberechnungen erfolgen deterministisch ohne LLM.
6. **Ziel-Performancebudgets (auf der DS423+ reproduzierbar zu validieren):**
   - Idle-RAM: **< 100 MB** (angestrebt ~20–50 MB)
   - Normalbetrieb-RAM: **< 200 MB**
   - Idle-CPU: **nahe 0 %**, keine Hintergrund-Polling-Loops oder Leerlauf-Disk-I/O
   - Lokale Standard-API-Abfragen: **p95 < 100 ms**
   - Schneller Container-Start (< 1 s)

## Konsequenzen

- **Positiv:** Minimaler RAM-, CPU-, I/O- und Image-Fußabdruck auf der gemeinsam genutzten NAS; keine DB-Major-Upgrades; minimale Abhängigkeiten und Angriffsfläche; maximale Leistungsreserve für andere NAS-Dienste.
- **Negativ / zu beachten:** SQLite erfordert disziplinierte Dezimalspeicherung (`TEXT` + `apd/v3`, kein SQLite-`REAL`/`NUMERIC`/`SUM`), verbindungsbezogene PRAGMAs, kontrolliertes WAL-Checkpointing und atomare `VACUUM INTO`-Backups — verbindlich geregelt in [ADR-0006](ADR-0006-sqlite-financial-integrity-wal-and-atomic-backup.md).
