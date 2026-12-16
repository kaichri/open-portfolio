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

### 5. Atomares Backup, Manifest 2.1 & Option C′ Offline-Restore / Crash-Recovery (aktualisiert in M4.3a)
- **Atomare Erstellung (Strict-Default):** Unter exklusiver Writer-Serialisierung (`store.WithWriterLock`) erzeugt ein Backup-Lauf per **`VACUUM INTO '<staging-file>'`** eine eigenständige, gecheckpointete SQLite-Datenbank (ohne WAL-Header oder Sidecars) und kopiert Originalbelege (`receipts/by-hash/...`) sowie ausdrücklich zugelassene Nicht-Secret-Konfigurationsdateien (strikt unter `<targetDir>/<configDir>`). Standardmäßig (`AllowIncompleteReceipts: false`, `OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS` leer/`true`) bricht das Backup fail-closed ab (`MISSING_ORIGINAL_RECEIPT`), sobald für einen `import_documents`-Eintrag die Originaldatei fehlt; HTTP kann eine strikte Server-Policy niemals abschwächen (`403 BACKUP_POLICY_STRICT_ENFORCED`).
- **Manifest `2.1` & zerstörungsfreie Scratch-only-Verifikation:**
  - `SHA256SUMS` enthält verpflichtend **`manifest.json`** selbst (Hash-Verifikation erfolgt vor dem JSON-Parsing; Integrität ≠ kryptografische Authentizität, externes Pinning/Signatur folgt in M5). Ältere Formate `1.0`/`2.0` werden im regulären Verify-/Restore-Pfad unverändert abgelehnt (`LEGACY_MANIFEST_V1_UNSUPPORTED` / `LEGACY_MANIFEST_V2_0_UNSUPPORTED`).
  - Sämtliche SQLite-Integritätsprüfungen (`PRAGMA integrity_check == "ok"`, `PRAGMA foreign_key_check == 0`, vollständige `schema_migrations`-Prüfsummen-/Lücken-/Namensprüfung gegen eingebettete Migrationen via `db.ValidateAppliedMigrations`, `domain_state`, `ledger_events`, `import_documents`) laufen **ausnahmslos auf isolierten Scratch-Kopien** — niemals in-place auf aktiven Dateien, `prev/` oder Backup-Bundles.
  - Erst nach bestandener Prüfung wird das Staging-Verzeichnis per OS-No-Replace veröffentlicht.
- **Option C′ Offline-Restore & Crash-Recovery:**
  - **Plattformgerechtes Locking (`D-08`):** Exklusiver Lock auf kanonischem `targetDir` mittels POSIX Directory-FD-`flock` (`O_DIRECTORY|O_NOFOLLOW`, gebunden an `os.Root`-Identität) unter Linux und rohem `windows.CreateFile` **ohne `FILE_SHARE_DELETE`** (+ `FILE_FLAG_OPEN_REPARSE_POINT` + `LockFileEx`) unter Windows; sämtliche Pfadoperationen laufen über `os.Root` mit Windows-Junction-/Symlink-/Reserved-Name-Sperre.
  - **Plan-Digest-gebundene Freigabe:** `PlanRestore` / `restore --dry-run` ermittelt strikt schreibfrei auf Ziel & Bundle exakte rekursive Set-Diffs (`Removed`/`Replaced`/`Added`), Hash-Treffer fehlender Originale im Ziel sowie einen kanonischen `planDigest` (gebunden an `targetInstallId` und Layout). Destruktive Ausnahmen erfordern explizite Einzel-Acknowledgements plus exakten `planDigest` (doppelt unter Lock geprüft).
  - **Copy-First, 2 Write-Once-Marker & $O(1)$-Rollback:** Staging erfolgt in nicht-autoritativen `.restore-prep-<opID>/`, gefolgt von atomarer No-Replace-Publikation (`renameat2(RENAME_NOREPLACE)` / `MoveFileExW` ohne Replace) als `.restore-tx-<opID>/` samt `01-applying.json`, aktivem Swap, Post-Swap-Scratch-Verify, selbsttragendem `02-done.json` (`COMMITTED` / `ROLLED_BACK`) und 4-Barrieren-Reverse-Order-Cleanup (non-blocking `CleanupPending`, live-write-sichere monotone Evidenz). Ein Rollback kopiert wiederholbar direkt aus unveränderlichem `prev/` (ohne `rb-*`, Altresiduen vor Retry bereinigt → begrenzter $O(1)$-Speicherbedarf).
  - **Installationsidentität, Quarantäne & Legacy:** `.openportfolio.installation.json`, dauerhafter `.openportfolio.quarantine.json` (überlebt Cleanup/Neustarts bis zu einem verifizierten `COMMITTED`-Restore) und ein 7-Zustands-Startup-Guard (inkl. S2-Scratch-Prüfung vor `db.Open`) verhindern stille 0-Event-Starts oder Mutationen korrupter Datenbanken. Ältere M4.1e/M4.2-Restore-Journale werden fail-closed und zerstörungsfrei über `recover-restore --legacy` diagnostiziert.
  - **Dokumentierte Persistenzgrenzen:** Prozessabbrüche (`SIGKILL`/`os.Exit(137)`) sind auf gesundem Dateisystem plattformübergreifend abgesichert; OS-Absturz-/Stromausfall-Minimierung beruht auf Linux Datei-/Verzeichnis-`fsync`s und 4 Cleanup-Barrieren (Windows hat kein Benutzerraum-Directory-`fsync`). Verschlüsselte Off-NAS-Backups (z. B. Restic/Borg/HyperBackup) und Btrfs-Scrub/USV-Betrieb folgen in M5.

### 6. Containersicherheit und Laufzeit-Härtung
- Container läuft als **Non-Root-User** (`uid/gid 10001`), mit `read_only: true` Root-Dateisystem, `cap_drop: [ALL]`, `no-new-privileges: true`, beschreibbarem Volume ausschließlich unter `/data` und begrenztem `tmpfs` unter `/tmp`.
- Single-User-Authentifizierung (Session-Cookie `Secure`, `HttpOnly`, `SameSite=Strict`, CSRF-Schutz) zusätzlich zum privaten Tailnet (ab M5 verpflichtend im Produktivprofil; separate lesende Identität für `/mcp` in M6).
- `Cache-Control: no-store` für sämtliche `/api/v1/*`-Antworten; PWA-Service-Worker cacht ausschließlich statische Assets.
- Keine privaten Finanzdaten in Logs, Fehlermeldungen (`application/problem+json`) oder Git.
- Regelmäßige Dependency- und Container-Prüfungen (`govulncheck`, `npm audit`, Container-Image-Scan) als Teil der Wartungsroutine.

## Konsequenzen

- **Positiv:** Volle ACID- und Dezimalintegrität, überprüfbar konsistente Backups, null Hintergrund-I/O, gehärteter Single-Container-Betrieb auf der DS423+.
- **Negativ:** Netzwerk-Mounts (SMB/NFS) sind für das Datenbankverzeichnis ausgeschlossen — auf einer Synology DS423+ mit lokalem Volume ohnehin Best Practice.
