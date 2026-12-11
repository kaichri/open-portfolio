# ADR-0006: SQLite-Finanzintegrität, WAL-Betrieb, atomares Backup/Restore und Containersicherheit

- **Status:** Angenommen
- **Datum:** 2026-12-11
- **Meilenstein:** M1

## Kontext

Mit dem Wechsel auf **Go + SQLite** (ADR-0001) muss sichergestellt werden, dass Ressourceneffizienz zu keinem Zeitpunkt die finanzielle Korrektheit, Transaktionssicherheit, Wiederherstellbarkeit oder Betriebssicherheit auf der Synology DS423+ beeinträchtigt.

## Entscheidung

### 1. Verbindungsbezogene PRAGMAs & lokales Dateisystem
- Jede neu geöffnete SQLite-Verbindung erzwingt deterministisch über Verbindungs-DSN bzw. Connect-Hook:
  - `PRAGMA foreign_keys = ON;`
  - `PRAGMA busy_timeout = 5000;`
  - `PRAGMA synchronous = FULL;` *(Crash-Sicherheit für Finanzdaten)*
  - `PRAGMA journal_mode = WAL;` *(auf der Schreibverbindung beim Öffnen gesetzt)*
  - `PRAGMA temp_store = MEMORY;`
  - `PRAGMA wal_autocheckpoint = 1000;`
- **Speicherort-Pflicht:** Die SQLite-Datenbank darf ausschließlich auf einem **lokalen NAS-Dateisystem** (z. B. lokales Btrfs/ext4-Volume der DS423+) betrieben werden — **niemals** über SMB/CIFS oder NFS, da Netzwerkdateisysteme POSIX-Dateisperren für WAL-Shm nicht zuverlässig garantieren.

### 2. Dezimalspeicherung ohne Gleitkomma- oder Sortierfehler
- Alle Tabellen werden als SQLite **`STRICT`**-Tabellen definiert.
- Alle Geldbeträge, Mengen, Stückpreise und FX-Kurse werden als **kanonischer Dezimal-`TEXT`** gespeichert und durch `CHECK`-Constraints abgesichert. Binäre `REAL`-Spalten und implizite `NUMERIC`-Affinitäten sind für Finanzwerte verboten.
- Keine SQLite-`SUM()`-Aggregation und **keine lexikografische `ORDER BY`-Sortierung** auf Dezimal-Textspalten. Numerische Vergleiche, Sortierungen und Aggregationen erfolgen in Go mittels `cockroachdb/apd/v3`.

### 3. Parallelität, `SQLITE_BUSY` und WAL-Wachstumskontrolle
- **Getrennte Pools:** Ein serialisierter Write-Pool (`SetMaxOpenConns(1)`) führt jede Schreibtransaktion mit **`BEGIN IMMEDIATE`** aus; ein separater Read-Only-Pool (`mode=ro`, `MaxOpenConns(4)`) bedient parallele Leseabfragen im WAL-Modus.
- **Konfliktbehandlung:** Transiente `SQLITE_BUSY`/`SQLITE_LOCKED`-Fehler werden mit kurzem, begrenztem Backoff wiederholt, bevor ein sauberer `503 Service Unavailable` (`application/problem+json`) zurückgegeben wird.
- **Begrenztes WAL-Wachstum:** Keine dauerhaft offen gehaltenen Lesetransaktionen; `wal_autocheckpoint = 1000` sowie gezielter `PRAGMA wal_checkpoint(TRUNCATE)` nach größeren Import-Commits und nach Backup-Läufen verhindern unkontrolliert wachsende `-wal`-Dateien ohne Hintergrund-Polling.

### 4. Versionierte, reproduzierbare Schemamigrationen
- SQL-Migrationen liegen als unveränderliche, per `go:embed` eingebettete Dateien unter `internal/db/migrations/0001_*.sql`.
- Eine Tabelle `schema_migrations(version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at TEXT NOT NULL)` protokolliert jede angewandte Migration inklusive SHA-256-Prüfsumme. Geänderte bereits angewandte Migrationen brechen den Start sofort ab.

### 5. Atomares Backup & verifiziertes Restore
- Ein Backup-Lauf erstellt zunächst per **`VACUUM INTO '<temp-file>'`** einen konsistenten Snapshot inklusive aktuellem WAL-Stand in eine temporäre Datei im Backup-Verzeichnis.
- Auf der temporären Datei werden **vor der Veröffentlichung** zwingend ausgeführt:
  1. `PRAGMA integrity_check;` (muss exakt `ok` liefern),
  2. `PRAGMA foreign_key_check;` (muss 0 Zeilen liefern),
  3. Berechnung der **SHA-256-Prüfsumme** (`.sha256` + Manifest).
- Erst nach bestandener Prüfung wird die temporäre Datei atomar (`os.Rename` auf demselben Dateisystem) auf den finalen Backup-Pfad veröffentlicht. Bei jedem Fehler wird die temporäre Datei bereinigt, während vorherige gültige Backups unberührt bleiben.
- Backup-Konzept umfasst neben der SQLite-Datenbank auch den privaten Belegspeicher (Originalbelege) und die relevante Konfiguration; für den NAS-Betrieb (M5) werden zusätzlich **verschlüsselte externe Off-NAS-Backups** (z. B. via Restic/Borg/HyperBackup mit Client-Verschlüsselung) vorgesehen.
- Wiederherstellung wird automatisiert gegen isolierte Testinstanzen geprüft.

### 6. Containersicherheit und Laufzeit-Härtung
- Container läuft als **Non-Root-User** (`uid/gid 10001`), mit `read_only: true` Root-Dateisystem, `cap_drop: [ALL]`, `no-new-privileges: true`, beschreibbarem Volume ausschließlich unter `/data` und begrenztem `tmpfs` unter `/tmp`.
- Single-User-Authentifizierung (Session-Cookie `Secure`, `HttpOnly`, `SameSite=Strict`, CSRF-Schutz) zusätzlich zum privaten Tailnet (ab M5 verpflichtend im Produktivprofil; separate lesende Identität für `/mcp` in M6).
- `Cache-Control: no-store` für sämtliche `/api/v1/*`-Antworten; PWA-Service-Worker cacht ausschließlich statische Assets.
- Keine privaten Finanzdaten in Logs, Fehlermeldungen (`application/problem+json`) oder Git.
- Regelmäßige Dependency- und Container-Prüfungen (`govulncheck`, `npm audit`, Container-Image-Scan) als Teil der Wartungsroutine.

## Konsequenzen

- **Positiv:** Volle ACID- und Dezimalintegrität, überprüfbar konsistente Backups, null Hintergrund-I/O, gehärteter Single-Container-Betrieb auf der DS423+.
- **Negativ:** Netzwerk-Mounts (SMB/NFS) sind für das Datenbankverzeichnis ausgeschlossen — auf einer Synology DS423+ mit lokalem Volume ohnehin Best Practice.
