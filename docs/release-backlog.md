# OpenPortfolio · Release-Backlog (MVP First)

Stand: 2026-12-17

Dieses Backlog hält Themen fest, die gemäß der Prioritätsänderung **OpenPortfolio MVP First** den MVP auf einer Synology NAS (Zielrelease **v0.1.0**) nicht blockieren. Sie werden erst nach dem MVP bzw. in v0.2.0+ angegangen, sofern der tatsächliche Betrieb sie als relevant zeigt.

Release-Blocker bleiben ausschließlich: nachgewiesener Datenverlust/-korruption im normalen Betrieb; materiell falsche Finanzberechnungen; unzureichende Authentifizierung/Zugriffssicherheit; grundlegende Funktions-/Deployment-Probleme; fehlende einfache, überprüfbare Datensicherung.

Die [M5.1-Korrekturen](reviews/m5.1-remediation-report.md) adressieren F-01 und B-02 bis B-04. Der [NAS-Deployment-Bericht](reviews/m5-nas-deployment-report.md) dokumentiert den abgenommenen Betrieb mit leerem Ledger.


## Zurückgestellte Themen

### Backup/Restore-Randfälle (nicht blockierend)
- **Cleanup-Guard-Verfügbarkeitsrandfälle (aus M4.3a.3):** Ein verwaister Backup-Staging-Rest `.staging-<digits>` mit bereits geschriebenem `manifest.json`/`SHA256SUMS` (Crash zwischen Manifest-Write und Publish) oder eine legacy-reservierte Backup-Wurzel (`.verify-scratch-backups`, `.restore-prep-backups`, `.restore-stage-backups`) mit Bundle führt bei Startup/Recovery zu `CLEANUP_ARTIFACT_PROTECTED` (fail-closed ohne Datenlöschung; manuelle Bereinigung nötig). Bedienhinweis / optionale Recovery-Anleitung für v0.2.0+.
- **L-23:** Explizit konfigurierter Custom-Scratch wächst bei wiederholten Recovery-Crash-Loops `O(k)`; Default-Scratch ist auf `O(1)` begrenzt.
- **L-24:** Fünf nachgelagerte Copy-/Sync-Stellen im Restore melden rohe I/O-Fehler nur zur Diagnose (keine ENOSPC-Klassifikation).
- **L-25:** L-18-Randfälle der Fresh-Case-2-Heuristik (Zero-Event-/Zero-Document-/Zero-Receipt-Guard).
- **L-26:** Schema-Typprüfung nur über `schema_migrations`-Spaltenzugriff und `LIKE 'sqlite_%'`-Wildcard ohne Escape-Sonderfälle.
- **L-11:** 32-MiB-Heuristik in `PlanRestore`; `verify-backup`-Default-Scratch im Bundle-Elternverzeichnis (für `:ro`-Mounts `--scratch-dir`).
- **L-07:** Nicht-kooperativer lokaler Akteur mit Schreibrecht im Elternverzeichnis außerhalb des Advisory-Lock-Threat-Models.
- **L-21(c):** Config-only-Ziel + leere 0-Tabellen-DB gilt als Bootstrap.
- **Windows-Grenzen:** Kein Benutzerraum-Directory-`fsync`; Windows-Quota-/Storage-Grenzen nur theoretisch; SUBST-/gemappte-Laufwerk-Aliase und theoretische 8.3-Kurznamen werden nicht als Alias erkannt (Restgrenze; Betriebsziel Linux-Docker); reale Stromausfall-/Hardware-Garantien nicht nachgewiesen.
- **Manifest-Minor-Laxheiten:** `SHA256SUMS` ohne finales LF, `integrityCheck` case-insensitiv; Integrität ≠ Authentizität (Signatur/Pinning/verschlüsselte Off-NAS-Backups in M5).

### Erweiterte Recovery-Automatisierung
- Zusätzliche Automatisierung seltener Recovery-Zustände und Legacy-Komfortpfade; Option C′ und die bestehende Zustandsmaschine bleiben unverändert.

### Seltene numerische Sonderfälle (XIRR)
- Bei `S > 8` Vorzeichenwechseln (z. B. monatliche Ein- und Auszahlungen an unterschiedlichen Tagen) oder extrem großen/komplexen Zahlungsströmen jenseits des kontrollierten Rechenbudgets liefert OpenPortfolio bewusst einen transparenten Status (`AMBIGUOUS_ROOT` / `NUMERICAL_LIMIT` / `UNAVAILABLE`), niemals eine falsche Rendite; TWR bleibt primäre Kennzahl. Etwaige Erweiterungen für hochfrequente `S > 8`-Muster erst bei realem Bedarf in v0.2.0+.

### M5-Authentifizierung und NAS-Betrieb (nicht blockierend, v0.2.0+)
- **Login-Rate-Limit in-memory:** Zähler setzen bei Container-Neustart zurück; bei Bedarf persistente Sperren oder ein globaler begrenzter Audit-Log ergänzen.
- **Sitzungslebensdauer:** Absolute TTL (Default 12h) bis spätestens zum nächsten Serverstart. Optionale Idle-Timeouts und Refresh können später ergänzt werden.
- **Owner-Verwaltung:** Passwortwechsel erfolgt über neue Hash-Datei + Neustart (invalidiert Sitzungen); ein CLI-Kommando zum direkten Setzen/Rotieren mit Datenbankprüfung ist optional.
- **Backup-Betrieb:** Eine tägliche verifizierende Aufgabe ist über die DSM-Aufgabenplanung vorgesehen. Automatische Aufbewahrungsrotation und verschlüsselte Off-NAS-Replikation sind v0.2.0+-Themen. Vor dem ersten echten Finanzdatenimport bleibt der tatsächlich durchgeführte Offline-Restore aus einer verschlüsselten Off-NAS-Kopie Voraussetzung.
- **Technisches Backup-Token:** Liegt in der privaten Env-Datei; optional als zusätzliches Datei-Secret (`OPENPORTFOLIO_AUTH_TOKEN_FILE`) statt Env-Variable.
- **Argon2id-Speicherspitze:** Default `m=65536,t=3,p=2` erzeugt bei Anmeldung eine kurzzeitige Heap-Spitze (Docker-Post-Load-Messung nach vielen Test-Logins `141 MiB`, Budget `< 200 MiB`); bei Bedarf kann der Parameter auf die OWASP-Mindestgrenze abgesenkt oder `debug.FreeOSMemory` nach Verifikation erwogen werden. Kein Handlungsbedarf innerhalb der Budgets.
- **Basis-Images:** Build-Tags (`node:22-alpine`, `golang:1.25-alpine`, `alpine:3.21`) sind nicht per Digest gepinnt; optionales Digest-Pinning für strengere Reproduzierbarkeit.
- **Weitere M5-Review-Punkte:** Strengere Argon2id-Mindestkosten, Origin-Prüfung beim Login, Build-Kontext-Allowlist, Healthcheck-Monitoring und Scratch-Bedarf für größere Restores. [Unabhängiger M5-Review](reviews/m5-independent-verification.md#7-nicht-blockierende-verbesserungen-release-backlog)
- **HSTS/Proxy-Erkennung:** DSM-HSTS, die wirksamen Forwarded-Header und der einzelne gemessene Upstream-Peer als Trusted Proxy sind für M5 verifiziert. Bei einer geänderten Proxy-Topologie Header und tatsächlichen Upstream-Peer erneut nachweisen.
- **Optionales Split-DNS für v0.2.0:** Den OpenPortfolio-Hostnamen im lokalen Netz auf die NAS-Adresse auflösen. Das ermöglicht reguläres HTTPS auch für Geräte ohne lokalen Hosts-Eintrag. Im MVP sind lokaler Hosts-Eintrag und externer DDNS-Zugriff akzeptiert. Vor einer Umsetzung bestehenden Resolver, Ausfallverhalten und Rückweg prüfen.
- **Kosmetik/Testkomfort:** Optionaler Theme-Umschalter auf der Login-Seite; weitere Browserläufe (Firefox/WebKit) und zusätzliche Passwort-Hash-/Rate-Limit-Randfalltests außerhalb des MVP-Risikoumfangs.

### Performance, Konfiguration, Komfort, Kosmetik, Zusatztests
- Weitere Performanceoptimierungen (z. B. ECharts-Chunk-Splitting, zusätzliche 20k-/Langzeit-Benchmarks) nach realer NAS-Evaluierung in v0.2.0+.
- Erweiterte Konfigurationsmöglichkeiten, Komfortfunktionen und kosmetische UI-Verbesserungen (inkl. ggf. feinerer Playwright-Locator-Eingrenzung in `m2a-ui.spec.ts:141` und Firefox/WebKit-Zusatzläufen).
- Zusätzliche Testabdeckung außerhalb materieller Risiken (z. B. dedizierter `0004→0005`-Upgrade-Migrationstest).
- **Versionskonsistenz:** `frontend/package.json` trägt die Version `0.2.0`, während das Projekt als `v0.1.0` geführt wird; bei der nächsten Release-Vorbereitung vereinheitlichen.
- **Optionale CI:** Ein minimaler GitHub-Actions-Workflow (Go-Vet/Tests, Frontend-Typecheck/Unit-Tests/Build, Secret-Scan) ist nicht Bestandteil dieses Release-Vorbereitungsauftrags und kann bei Bedarf als eigener kleiner Baustein ergänzt werden.

## Nicht Bestandteil des MVP-Backlogs

Deployment, produktive Datenimporte und externe Änderungen (NAS, privates Netz, Coinbase-Livezugriff, echte Finanzdaten) benötigen weiterhin die ausdrückliche Freigabe der Projektverantwortlichen. Parqet bleibt während der Evaluierungsphase Referenzsystem; echte Finanzdaten werden erst nach gesonderter Freigabe und vorhandener Datensicherung importiert.
