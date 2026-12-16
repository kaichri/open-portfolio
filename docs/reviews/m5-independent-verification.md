# OpenPortfolio · Unabhängige M5-Sicherheitsabnahme und NAS-Deployment-Plan

**Datum:** 2026-12-16  
**Prüfstand:** `d8d9b0a` (M5) gegen `2d36817`  
**Umfang:** Kompakte unabhängige Prüfung der M5-Änderungen (Authentifizierung, Sessions, Cookies, CSRF, Rate-Limit, Proxy-Grenzen, Backup-Token, Secrets, PWA-Cache, Restore-Sitzungen, Produktionsstart) sowie Vorbereitung des ersten NAS-Deployments. Keine erneute Finanz-, Backup-/Recovery-, Performance- oder Architekturprüfung; unveränderte Komponenten stützen sich auf die vorhandenen M5-Qualifikationsnachweise.  
**Entscheidung:** **CONDITIONAL-GO** — ausschließlich für den ersten NAS-Start mit leerer Datenbank und synthetischer Validierung, unter den unten genannten Bedingungen. **Kein GO** für einen Restore in die aktive Instanz oder für echte Finanzdaten, solange F-01 nicht behoben und nachverifiziert ist.

---

## 1. Ergebnis in Kürze

- Authentifizierung, Cookie-Sicherheit, CSRF (API und Logout), Rate-Limit, Trusted-Proxy-Grenzen, Backup-Token-Scope, PWA-Cache-Grenze und Produktions-Fail-Closed sind im geprüften Umfang wirksam. Die vorhandenen M5-Auth-Regressionstests sind grün.
- **Materieller Sicherheitsbefund F-01:** Eine Sitzung, die vor einem Backup gültig war und danach per Logout widerrufen wurde, wird durch das Wiederherstellen dieses Backups wieder gültig. Eigene Gegenprobe mit dem Produktionsprofil: Nach `login → backup → logout (401) → restore in frisches Datenverzeichnis → Neustart` lieferte der alte Cookie erneut `200` und `/api/v1/auth/session` meldete `authenticated:true`. Die Zielinstallation hatte dabei eine neue Installations-ID. Das widerspricht der ausdrücklichen Vorgabe „Keine Wiederverwendung alter Sessions nach einem Restore“.
- **Materielle Deployment-Blocker** zusätzlich: Secret-Datei muss für UID 10001 lesbar sein (im Runbook nicht genannt); die auf der DS423+ dokumentierten Kernel-/Cgroup-Grenzen kollidieren mit `cpus`/`pids_limit` im Produktionsprofil; mehrere dokumentierte Compose-Befehle setzen die privaten Interpolationsvariablen voraus, die im Task-Scheduler-/Restore-Kontext fehlen. Ein eigener Produktionsstart ist vor Klärung dieser Punkte nicht belastbar.

---

## 2. Tatsächlich geprüfte Sicherheitsinvarianten

| Invariante | Ergebnis | Beleg / Grenze |
|---|---|---|
| Sämtliche privaten Endpunkte authentifiziert | **PASS** | Middleware schützt jedes `/api/`-Ziel außer den drei öffentlichen Auth-Endpunkten ([server.go](../../internal/api/server.go), [auth_http.go](../../internal/api/auth_http.go)); Routeninventar und `TestM5AllAPIEndpointsRequireAuthAndCSRF`; eigene Pfadnormalisierungs-Gegenprobe ohne Datenzugriff. `/healthz` und statische PWA-Hülle sind öffentlich und enthalten keine privaten Daten. |
| Argon2id-Konfiguration | **PASS (Default); Hinweis** | Generator: Argon2id `m=65536,t=3,p=2`, 16-Byte-Salt, 32-Byte-Key ([password.go](../../internal/auth/password.go)); eigene CLI-Probe lieferte genau dieses PHC-Format. PHC-Parser begrenzt Kosten, akzeptiert aber auch niedrigere Werte (z. B. `m=19456,t=1,p=1`); der Produktionsstart erzwingt nicht die Generator-Defaults. Kein akuter Angriff, aber Härtungspunkt. |
| Session-Erstellung, Rotation, Ablauf, Widerruf | **PASS (ohne Restore)** | Zufallstoken, nur SHA-256-Hash in `owner_sessions` ([0008-Migration](../../internal/db/migrations/0008_m5_owner_sessions.sql)), Rotation bei Login, CSRF-geschützter Logout, absolute TTL, Credential-Fingerprint; Tests und eigene Session-Probe. |
| Keine Wiederverwendung alter Sessions nach Restore | **FAIL (F-01)** | Eigene Reproduktion; `owner_sessions` liegt in der per `VACUUM INTO` gesicherten DB und wird beim Restore mit den alten Sitzungen übernommen; `LookupSession` prüft keine Restore-/Installationsgeneration ([service.go](../../internal/auth/service.go), [restore.go](../../internal/backup/restore.go)). |
| Cookie-Sicherheit | **PASS** | Produktion: `__Host-openportfolio_session`, `HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/`, kein Domain; `DevInsecureCookie` in Produktion verboten. Tests und M5-Docker-Nachweis. |
| CSRF-Schutz einschließlich Login und Logout | **PASS für API und Logout; Login bewusst ausgenommen** | Alle unsicheren API-Methoden mit Cookie-Session verlangen `X-CSRF-Token`; Logout prüft CSRF bei gültiger Sitzung. Login ist öffentlich und ohne CSRF-Token; bei genau einem festen Owner ohne Registrierung ist Login-CSRF nicht praktisch ausnutzbar. Wörtliche Vorgabe „auch Login“ nur eingeschränkt erfüllt; optionale Origin-Prüfung als Backlog. |
| Login-Rate-Limit | **PASS (funktional); Restgrenze** | 5 Fehlversuche/Client und 20 global pro 15 min, `429 LOGIN_RATE_LIMITED` mit `Retry-After`; Tests. In-Memory, Reset bei Neustart; globales Limit ist von außen für eine temporäre Owner-Sperre missbrauchbar (DoS, kein Datenzugriff). |
| Trusted-Proxy-Grenzen und manipulierte Forwarded-Header | **PASS im Code; Hostpfad offen** | `X-Forwarded-Proto`/`X-Forwarded-For` nur vom konfigurierten Peer; rechtes Proto, rechteste nicht vertrauenswürdige XFF-Adresse; `X-Real-IP` ignoriert; Tests. Tatsächliche Quelladresse des Synology-Proxy im Docker-/DSM-Pfad und die Header-Erzeugung sind vor Ort zu bestätigen. |
| Scope des technischen Backup-Tokens | **PASS** | In Produktion nur `/api/v1/admin/backups` und `/api/v1/admin/backups/verify`; andere Pfade `403 TECHNICAL_TOKEN_SCOPE_FORBIDDEN`; Mindestlänge 32 Zeichen. Entwicklungstoken mit Vollzugriff ist ausdrücklich Development-only. |
| Keine Secrets in Logs, Repository oder Docker-Image | **PASS (Quell-/Diff-Prüfung); Build-Context-Hinweis** | Im geprüften M5-Diff und in den sensitiven Tracking-Mustern wurden keine echten Secrets gefunden; `.env.example` und NAS-Template enthalten nur Platzhalter; Test-Hashes/Passwörter sind synthetisch. Auth-Logs nennen nur Request-ID/Fehlertyp. Dockerfile kopiert in die Runtime-Stufe nur das Binary; private Env-/Hash-Dateien liegen außerhalb des Checkouts. `.dockerignore` ist keine Allowlist und schließt `.env*`/`secrets`/`private` nicht generell aus (Backlog). Kein unabhängiger Image-Layer-Scan durchgeführt; M5-Docker-Nachweis zur unveränderten Laufzeit herangezogen. |
| Keine privaten Finanzdaten im PWA-Cache | **PASS** | `runtimeCaching: []`, Navigations-Denylist für `/api/`, `/mcp`, `/healthz`, `/assets/`; gebautes `sw.js` precacht nur statische Assets; Playwright-M5-Test bestätigt Cache ohne API-/Healthz-URLs. API-Antworten sind `Cache-Control: no-store`. |
| Produktionsstart fail-closed | **PASS** | Eigene Startproben im Produktionsmodus enden mit Exit 1 bei fehlendem Owner-Hash, `OPENPORTFOLIO_SEED_SYNTHETIC=true`, zu kurzem Token und `OPENPORTFOLIO_COOKIE_SECURE=false`; zusätzlich durch `TestM5ProductionConfigFailClosedAndTechnicalTokenScope`. |

---

## 3. Ausgeführte Tests und eigene Gegenproben

Alle Läufe erfolgten lokal auf Windows (Go 1.27.4) gegen `d8d9b0a`, ausschließlich mit synthetischen Daten. Keine NAS-Zugriffe, keine Reverse-Proxy-Änderungen, kein tatsächliches Deployment.

| Prüfung | Umfang | Ergebnis |
|---|---|---|
| `go vet ./...` | gesamtes Modul | **PASS** |
| `go test -count=1 ./internal/auth ./internal/db` | Auth- und DB-Paket | **PASS** |
| `go test -count=1 -run '^TestM5' ./internal/api` | 8 M5-API-Suiten | **PASS** (1,014 s) |
| `go test -count=1 ./internal/api` | vollständige API-Suite | **PASS** (105,985 s) |
| `go test -count=1 ./internal/backup -run 'TestM43a_T12_T26_T27_StartupGuardAndInstallMarker\|TestM41e\|TestM43a3_B2New01\|TestM42_N01_N02_RealHardExitAtEveryRestoreBoundary'` | gezielte vorhandene Start-/Restore-Regressionen | **PASS** (10,923 s) |
| Frontend `npm run typecheck` | TypeScript | **PASS** |
| Frontend `npm test` | Unit-Tests | **PASS**, 9/9 |
| Playwright `tests/m5-auth.spec.ts` | 2 M5-Auth-Browsertests, 1 Worker, keine Retries | **PASS**, 2/2 (3,4 s) |
| Compose-Auflösung mit temporären privaten Testdateien | `docker compose -f docker-compose.prod.yml config --services` / `config --quiet` | **PASS**, Dienst `openportfolio` |
| Compose ohne erforderliche Interpolationsvariablen | `config`, `ps`, `stop`, `run` | **FAIL (erwartet)**: Abbruch durch fehlende Pflichtvariablen — operative Relevanz siehe B-04 |
| Eigene Session-Restore-Gegenprobe | Produktionsmodus, Temp-DB, echter Backup-/Restore-CLI-Pfad | **FAIL**: alte widerrufene Sitzung nach Restore wieder `200` (F-01) |
| Eigene Fail-Closed-Startproben | vier negative Konfigurationen | **PASS**: jeweils Exit 1 mit passender Fehlermeldung |
| Eigene Pfadnormalisierungs-Gegenprobe | `/api/v1/auth/../summary`, `%2e%2e`, Slash-Varianten | **PASS**: kein privater Inhalt ohne Anmeldung (307/405/404/401) |
| Eigene Hash-CLI-Probe | stdin-Passphrase, Ausgabe geprüft | **PASS**: ausschließlich PHC-String, kein Klartext |

**Bewusst nicht erneut ausgeführt:** vollständige Windows-Go-Suite über alle Pakete, Linux-`-race` (auf diesem Windows-Host fehlt CGO/gcc; Testaufruf endet mit „requires cgo“), Playwright-Gesamtsuite 20/20, M5-Docker-Drill und Ressourcenmessung. Diese stützen sich auf die dokumentierten M5-Nachweise in [m5-deployment-readiness.md](m5-deployment-readiness.md); der geprüfte Diff ändert keine Finanz-, Backup-/Recovery- oder Performance-Komponenten. Die neue Restore-Sitzungsgegenprobe ist unabhängig davon.

---

## 4. Materielle Deployment-Blocker und vor Start zwingende Bedingungen

### 4.1 Bestätigte materielle Blocker

**F-01 · Alte Sitzungen werden durch Restore wieder gültig (materieller Sicherheitsbefund)**

- Nachweis: Login mit gültiger Owner-Sitzung, Backup über `/api/v1/admin/backups`, Logout mit CSRF (`204`), danach alte Sitzung `401`. Nach `restore` des Bundles in ein frisches Datenverzeichnis und Produktionsstart: alte Sitzung `GET /api/v1/summary` → `200`; `GET /api/v1/auth/session` → `authenticated:true`. Die Installations-ID der frischen Zielinstallation unterschied sich von der Quellinstallation.
- Ursache: `owner_sessions` ist Bestandteil der SQLite-Datenbank und damit des `VACUUM INTO`-Backups. Beim Restore wird die Datenbank einschließlich der Sitzungen ersetzt; weder Restore noch Start widerrufen oder entwerten `owner_sessions`. Die Sitzungsprüfung bindet nur an Token-Hash, Credential-Fingerprint, Ablauf und `revoked_at` ([service.go](../../internal/auth/service.go)). Ein Logout nach dem Backup wird durch den Restore rückgängig gemacht; eine alte Sitzung kann bis zu ihrer absoluten Ablaufzeit (Default 12 h, max. 720 h) wieder gültig sein.
- Auswirkung: Verletzt die ausdrückliche M5-Vorgabe „Keine Wiederverwendung alter Sessions nach einem Restore“. Besonders relevant für Rollback/Disaster Recovery und für jeden Restore mit zuvor aktiven Sitzungen; ein alter, ggf. abgeflossener Cookie kann wieder Zugriff geben. Der Befund betrifft nicht die Erstellung/Rotation/Logout im laufenden Betrieb ohne Restore.
- Erforderliche Korrektur (nicht in diesem Auftrag umgesetzt): Sitzungen beim Restore bzw. bei der Wiederanlauf-Recovery atomar entwerten (z. B. `owner_sessions` leeren/widerrufen) und/oder Sitzungen an eine beim Restore wechselnde Generations-/Installationsidentität binden und in `LookupSession` prüfen; Regressionstest „Backup → Logout → Restore → alter Cookie 401“ ergänzen. Bis zur Korrektur darf kein Restore mit vorhandenen Sitzungen in die aktive Instanz erfolgen; der Erststart bleibt auf eine leere Neuinstallation ohne Restore begrenzt.

**B-02 · Owner-Hash-Datei für den Non-Root-Container lesbar machen (Deployment-Blocker)**

- Das Runbook setzt für die Owner-Hash-Datei nur `chmod 600` ([nas-deployment.md](../../docs/operations/nas-deployment.md)). Der Container läuft als UID/GID `10001`; File-backed Compose-Secrets sind Bind-Mounts und übernehmen Host-Eigentümer/Rechte nicht automatisch (so auch die bisherige Konvention). Auf der NAS gehört eine vom Betreiber angelegte Datei typischerweise nicht UID 10001; der Start würde die Hash-Datei dann nicht lesen können und fail-closed scheitern.
- Erforderlich: Hash-Datei (und ggf. ACL) für UID 10001 lesbar machen, ohne sie gruppen-/weltlesbar zu öffnen (z. B. `chown 10001:10001` + `chmod 600` oder äquivalenter DSM-ACL-Eintrag), private Verzeichnisse mit restriktiven Rechten; Lesbarkeit im Container ohne Ausgabe des Hash-Inhalts prüfen. Die Runtime-Env-Datei wird von Compose auf dem Host gelesen und muss für den Compose-Ausführer lesbar sein; sie enthält den Backup-Token und bleibt außerhalb Git. Bei der Hash-Erzeugung `umask 077` verwenden. Wird die Datei zu weit geöffnet (z. B. `0644`), ist der Hash unnötig exponiert.

**B-03 · `cpus`/`pids_limit` vs. dokumentierte DS423+-Kernel-/Cgroup-Grenzen (Deployment-Blocker bis Hostbestätigung)**

- Das Produktionsprofil setzt `pids_limit: 64` und `cpus: 1.0` ([docker-compose.prod.yml](../../docker-compose.prod.yml)). Die auf dem Ziel-NAS dokumentierten Host-Messungen (cgroup v1, Docker 24, Compose 2.20) zeigen **keine CFS-Bandbreite** und **keinen pids-Controller**; der Daemon lehnte `cpus` mit „NanoCPUs can not be set …“ und `pids_limit` mit „pids cgroup is not supported on this platform“ ab. Der Worker-Dienst verwendet deshalb `cpu_shares`/`mem_limit` ohne `pids_limit`.
- Erforderlich vor dem ersten Start: aktuelle Hostfähigkeiten read-only prüfen (`docker version`, `docker compose version`, `/proc/cgroups`, `/sys/fs/cgroup/...`); falls unverändert, das OpenPortfolio-Produktionsprofil für die NAS anpassen (z. B. `cpu_shares` statt `cpus`, `pids_limit` nur bei vorhandenem Controller) und die Anpassung freigeben. Ohne Klärung kann der Container auf der Ziel-NAS nicht starten oder die gesetzten Grenzen sind nicht durchsetzbar.

**B-04 · Compose-Pflichtvariablen und Ablauf der dokumentierten Befehle (Deployment-Blocker)**

- Jeder `docker compose`-Aufruf mit `docker-compose.prod.yml` interpoliert die Pflichtvariablen `OPENPORTFOLIO_ENV_FILE`, `OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE` und `OPENPORTFOLIO_LOOPBACK_PORT` (plus Image/Build-Variablen). Lokal enden `config`, `ps`, `stop` und `run` ohne diese Variablen mit Interpolationsfehler; die Variablen werden im Runbook nur im Startabschnitt exportiert. Der tägliche Backup-Befehl im Task Scheduler sowie Verify-/Restore-/Update-/Rollback-Aufrufe in neuen Shells bzw. im Task Scheduler haben diese Exporte nicht und können daher fehlschlagen. Zusätzlich wird die Hash-Erzeugung per `docker compose run` gezeigt, bevor die private Env-Datei existiert und bevor die Pflichtvariablen gesetzt sind (Hash-/Env-Datei-Abhängigkeit).
- Erforderlich: eine private, nicht versionierte Compose-Interpolationsdatei (nur Pfade/Port/Image-Tag, keine Secrets) bereitstellen und bei jedem Compose-Aufruf per `--env-file` verwenden, oder äquivalent eine geprüfte Wrapper-/Dienstumgebung; die Hash-Erzeugung ohne Compose-Pflichtvariablen mit dem gebauten Image bzw. Binary per stdin durchführen; alle Befehle im Runbook entsprechend korrigieren. Der Backup-Token bleibt in der Runtime-Env-Datei und darf nicht in Kommandozeilen oder Logs erscheinen.

### 4.2 Vor Start zwingend zu bestätigende Host- und Netzwerkbedingungen

1. **Loopback-Isolation:** Die dokumentierte NAS-Docker-Version `24.0.2` (Stand 13.12.2026, vor Ort zu prüfen) ist älter als 28; nach der bisherige Konvention können loopback-publizierte Ports in manchen Konfigurationen aus demselben L2-Netz erreichbar sein. `docker port openportfolio` muss ausschließlich die Bindung an `127.0.0.1:<LOOPBACK_PORT>` zeigen; zusätzlich negativer Test von einem zweiten LAN-Gerät gegen `<NAS_LAN_IP>:<LOOPBACK_PORT>`. Bei Erreichbarkeit keinen Start freigeben, bis eine freigegebene Firewall- oder Engine-Mitigation vorliegt.
2. **Tatsächlicher Proxy-Pfad:** Quelladresse des Synology Reverse Proxy im Container ermitteln (Docker-Netz-/Portpfad; nicht raten) und nur diese Adresse bzw. einen eng begrenzten CIDR in `OPENPORTFOLIO_TRUSTED_PROXIES` setzen. Verhalten des Synology-Proxy für `X-Forwarded-For` (rechts ergänzter echter Client) und `X-Forwarded-Proto: https` prüfen; ohne Bestätigung bleibt die Liste leer (Secure-Cookies bleiben aktiv, kein HSTS, ein gemeinsamer Rate-Limit-Schlüssel). Breite private CIDRs nicht eintragen.
3. **Hostname, DDNS und TLS:** Eigener, konfliktfreier Hostname im bestehenden DDNS-/TLS-Konzept; das bestehende Zertifikat muss ihn abdecken (SAN/Wildcard). Der bestehende bestehender Reverse Proxy belegt laut frühere Analyse die gesamte Basisadresse; daher keinen Pfad auf derselben Basis unterstellen, sondern eine eigene, freie Hostname-Regel für die gesamte Origin `/` planen. Keine neue WAN-Portfreigabe; nur den bestehenden HTTPS-Port 443 verwenden; LAN- und WAN-Zugriff über dieselbe HTTPS-URL mit NAT-Loopback-/Split-DNS-Prüfung.
4. **Freier Loopback-Port und keine Portkonflikte:** `<LOOPBACK_PORT>` vom Betreiber bestätigen; Konfliktprüfung gegen die dokumentierten bestehenden Dienste (u. a. Ports weiterer Dienste) und gegen laufende Container. Keine Ports erfinden oder aus alten Messungen ungeprüft übernehmen.
5. **Persistente Volumes:** Eigene Named Volumes (`openportfolio_data`, `openportfolio_backups`); tatsächliche projektspezifische Volume-Namen/Mountpoints, lokales Dateisystem (Btrfs/ext4, nicht SMB/NFS) und Schreibbarkeit durch UID 10001 bestätigen. Backup und Daten getrennt halten; keine `docker compose down -v`-Löschung.
6. **Backup und Off-NAS:** Backup-Zeitfenster, Aufbewahrungszahl, technisches Backup-Token und verschlüsseltes Off-NAS-Ziel bestätigen; vor jedem echten Finanzdatenimport muss eine verschlüsselte Off-NAS-Kopie vorhanden und ein Restore mit leerem/synthetischem Bestand nachgewiesen sein. Die Off-NAS-Übertragung ist nicht automatisiert und bleibt Betreiberverfahren.

---

## 5. Konkreter Deployment-Plan (nach ausdrücklicher Freigabe, Platzhalter)

Die vorhandenen Konventionen aus externe Dienste werden übernommen: eigener Compose-Dienst/Projektname, eigenes Named Volume, UID 10001, keine gemeinsamen Netze/Secrets/Mounts mit anderen Diensten, Loopback-Port für den Synology Reverse Proxy, bestehende DDNS-/TLS-Konventionen, keine zusätzlichen WAN-Portfreigaben. Herangezogen wurden die lokal gelesenen Dokumente weiterer Dienste (`README.md` zu Docker, Reverse Proxy, Firewall und Secrets; `docker-compose.yml`) sowie Worker MCP (`DEPLOYMENT.md` zu den DS423+-Messungen, Ports, Netz und Betrieb; `docker-compose.core.yml`). Die DS423+-Messungen des Worker MCP (Kernel/Cgroup/Compose/Docker, Stand 13.12.2026) sind vor Ort zu bestätigen und bei der Ressourcenkonfiguration zu berücksichtigen. Alle `<...>`-Werte sind Betreiberparameter, keine erfundenen Werte.

1. **Read-only-Vorprüfung (vor jeder Änderung):** Bestehende Container/Ports/Ressourcen prüfen; Docker-/Compose-Version und Cgroup-Fähigkeiten erfassen; freien Loopback-Port `<LOOPBACK_PORT>` und privates Deploy-/Secret-Verzeichnis bestätigen; vorhandene Reverse-Proxy-Regeln, DNS-/TLS-Zertifikat und Wildcard-Abdeckung prüfen; potentiellen Loopback-L2-Pfad gemäß 4.2 testen. Konflikt mit bestehenden Diensten ausschließen; keine bestehende Dienstkonfiguration ändern.
2. **Image bauen:** Checkout auf dem freigegebenen Commit; Image mit eindeutigem Tag und OCI-Labels `version`/`revision` bauen; Image-ID und Revision protokollieren; kein `latest`; Build-Kontext frei von Secrets halten. (Die Base-Image-Digest-Pinung bleibt Backlog.)
3. **Private Dateien vorbereiten:** `<PRIVATES-VERZEICHNIS>` außerhalb Git mit restriktiven Rechten; Runtime-Env-Datei aus [openportfolio.env.example](../../deploy/nas/openportfolio.env.example) mit Backup-Token und optionalen Parametern; Owner-Hash per `hash-password` nur über stdin mit `umask 077` erzeugen, nicht in Argumente/Logs/Shell-History schreiben; Hash-Datei für UID 10001 lesbar, aber nicht gruppen-/weltlesbar machen (B-02); private Compose-Interpolationsdatei mit Pfaden/Port/Image-Tag anlegen (B-04).
4. **Start mit leerer Datenbank:** Produktionsprofil mit `--env-file <PRIVATE_COMPOSE_ENV_FILE> -p openportfolio` validieren (`config --services`, nicht nur `--quiet`; Compose-Version der NAS beachten); `up -d --no-build`; Healthzustand und Logs prüfen; mit `docker inspect` UID 10001, Read-only-Rootfs, Capability-Drop, No-New-Privileges, Mounts, Loopback-Portbindung und Labels verifizieren. Kein synthetischer Seed in Produktion; erster Start ausschließlich mit leerer DB. Keine Secrets in Logs ausgeben; kein vollständiger Compose-Konfigurationsdump.
5. **Synology Reverse Proxy und HTTPS (durch Betreiber):** Eigene Hostname-Regel im bestehenden DSM-Reverse-Proxy (HTTPS 443, Hostname `<OPENPORTFOLIO_HOSTNAME>`, Pfad `/`, Ziel HTTP `127.0.0.1:<LOOPBACK_PORT>`); bestehendes TLS-Zertifikat/TLS-Konvention verwenden; Host-/Pfadweiterleitung nicht einschränken; keine neue WAN-Portfreigabe und keine Änderung an Regeln weiterer Dienste. Keine direkte LAN-/WAN-Bindung des Containerports. NAT-Loopback/Split-DNS gemäß vorhandener Konvention testen.
6. **Trusted Proxy konfigurieren:** Zunächst `OPENPORTFOLIO_TRUSTED_PROXIES` leer lassen (Sicherheitsdefault). Danach die tatsächliche Quelladresse des Proxy nach 4.2 bestimmen, eng setzen, Container neu starten und prüfen: unauthentifizierte API weiter `401`, HSTS nur bei vertrauenswürdigem `X-Forwarded-Proto: https`, manipulierte Header von nicht vertrauenswürdiger Quelle wirkungslos, Rate-Limit nutzt die korrekte Client-Adresse. Bei fehlender Bestätigung bleibt der Wert leer; Secure-Cookies sind davon unabhängig aktiv.
7. **Smoke-Tests LAN/WAN (nur leer/synthetisch):** `/healthz` `200`; `/login` `200` mit CSP; unauthentifizierte API `401`; falscher Login generisch `401`; erfolgreicher Login; Cookie-Flags `__Host-`/`HttpOnly`/`Secure`/`SameSite=Strict`; fehlender/falscher CSRF `403`; Logout `204` und anschließend `401`; Login-Rotation; Rate-Limit `429` mit `Retry-After`; Sitzungs-/Datenpersistenz nach Container-Neustart; PWA-Cache ohne `/api`/`/healthz`; HSTS/Forwarded-Verhalten; negativer Test `<NAS_LAN_IP>:<LOOPBACK_PORT>` von zweitem LAN-Gerät; keine Auswirkung auf bestehende Dienste. Keine echten Finanzdaten.
8. **Einfache regelmäßige Sicherung:** Technisches Backup-Token in der privaten Runtime-Env-Datei setzen; tägliche Synology-Aufgabe (Zeitpunkt und Aufbewahrungszahl N vom Betreiber) mit dem Container-`wget`/Compose-Aufruf und persistenten Compose-Variablen; erstes Bundle erzeugen, mit `verify-backup`/HTTP-Verify prüfen, `bundleId`/Prüfsummen protokollieren; ältere Bundles erst nach verifizierter Off-NAS-Kopie entfernen. Aufbewahrung mindestens nach Betreiberentscheidung; Worker-Konvention „mehrere Tagesstände plus letzter qualifizierter Stand“ als Orientierung. Off-NAS-Kopie clientseitig verschlüsseln (z. B. bestehendes Hyper-Backup-/Offsite-Verfahren des Betreibers); Restore-Test vor echten Finanzdaten in isolierter Zielumgebung. **Bis zur Behebung von F-01 kein Restore in die aktive Instanz.**
9. **Update und Rollback:** Vor jedem Update Backup und Verify; aktuelle Image-ID/Revision protokollieren; neues Image mit neuer Version/Revision bauen; `up -d --no-build`; Healthcheck, Logs und Login-Smoke-Test. Migrationen laufen vorwärts; ein älteres Binary darf ggf. einen neueren Schemastand nicht öffnen. Rollback auf das vorherige Image-Tag, sofern schema-kompatibel; andernfalls Rückweg über das verifizierte Pre-Update-Backup (mit F-01-Gate) und akzeptiertem Datenverlust seit dem Backup. Altes Image und Bundles aufbewahren; kein automatisches Löschen, kein `down -v`.
10. **Nach der Erstbereitstellung:** Nur nach gesonderter ausdrücklicher Freigabe den Dienst in eine bestehende Betriebsverwaltung aufnehmen; Originalbelege, Finanzdaten, DB-Inhalte und Secrets verbleiben auf der NAS. M6 und echte Finanzdatenimporte bleiben separate Freigaben. Der leere/synthetische Erstbetrieb ist kein Freibrief für produktive Daten.

---

## 6. Noch erforderliche Betreiberbestätigungen

| Bestätigung / Parameter | Status |
|---|---|
| Eigener, konfliktfreier `<OPENPORTFOLIO_HOSTNAME>` im bestehenden DDNS-/TLS-Konzept; Zertifikat deckt ihn ab; bestehende bestehende Proxy-Regel bleibt unverändert | **offen** |
| Freier `<LOOPBACK_PORT>`; Konfliktprüfung gegen bestehende Dienste/Container | **offen** |
| Private Pfade für Deploy-Verzeichnis, Runtime-Env, Owner-Hash und Compose-Interpolationsdatei außerhalb Git; Besitz/ACL für UID 10001 | **offen** |
| Tatsächliche Proxy-Quelladresse/CIDR und Header-Verhalten (`X-Forwarded-For`/`X-Forwarded-Proto`); HSTS- und Rate-Limit-Smoke-Test | **offen, nach Messung** |
| Docker-/Compose-Version, Cgroup-/CPU-/Pids-Fähigkeiten; Ergebnis des Loopback-LAN-Negativtests | **offen, vor Start** |
| Backup-Zeitpunkt, Aufbewahrungszahl N, technisches Backup-Token; verschlüsseltes Off-NAS-Ziel und Restore-Nachweis | **offen** |
| Update-Fenster, Rollback-Image-Aufbewahrung, Wartungsfenster für Restore | **offen** |
| Initiales Owner-Passwort (durch Betreiber sicher erzeugt/hinterlegt; nie an den Agenten), Hash-Datei-Berechtigungen | **offen** |
| Ausdrückliche Freigabe dieses eingeschränkten Erst-Deployments; spätere separate Freigabe für die Betriebsaufnahme, echte Finanzdaten und M6 | **erforderlich** |

---

## 7. Nicht blockierende Verbesserungen (Release-Backlog)

- **Argon2id-Mindestgrenzen:** Produktionsstart sollte schwächere als die Generator-Defaults (`m=65536,t=3,p=2`) ablehnen oder mindestens warnen; der Parser akzeptiert bereits `m=19456,t=1,p=1`. Kein unmittelbarer Angriff (Hash-Datei ist operatorseitig geschützt), aber Defense-in-Depth.
- **Login-CSRF/Origin:** Login bleibt ohne CSRF-Token; optionale Origin-/Referer-Prüfung für `POST /api/v1/auth/login` in Betracht ziehen. Im Ein-Owner-Modell ohne Registrierung derzeit ohne praktischen Angriffswert.
- **Rate-Limit-Betrieb:** In-Memory-Zustand setzt bei Neustart zurück; globales 20-Fehlversuchs-Limit kann für temporäre Owner-Login-Sperren (DoS) missbraucht werden. Optionale Persistenz, Auditlog und getrennte Behandlung des Owner-Zugangs.
- **Backup/Sicherung:** Aufbewahrungsrotation, automatische verschlüsselte Off-NAS-Übertragung und Integration in die bestehende Sicherungslösung; Restore-Scratch `/tmp` (tmpfs 64 MiB) kann bei größeren Echt-Datenbeständen zu klein sein und ist vor produktivem Datenbestand zu prüfen; `OPENPORTFOLIO_CONFIG_FILES` explizit dokumentieren/konfigurieren, falls Konfigurationsdateien gesichert werden sollen.
- **Secret-/Build-Hygiene:** `.dockerignore` als Allowlist (wie bei anderen Diensten) statt Denylist, damit `.env*`, `secrets/`, `private/`, Logs und Testartefakte nie in den Build-Kontext gelangen; optionale Base-Image-Digest-Pinung; technisches Backup-Token optional als Datei-Secret statt Env-Variable (derzeit per `env_file` auch in `docker inspect` sichtbar).
- **Betriebs-Hinweis:** `restart: unless-stopped` startet einen gesunden, aber „unhealthy“ laufenden Container nicht automatisch neu; Healthcheck-Auswertung durch den Betreiber/Monitoring vorsehen.
- **Dokumentation:** Die vorhandene M5-Beschreibung nennt die Session-Wiederverwendung nach Restore nicht; nach Behebung von F-01 Abnahmebericht, Runbook und HANDOFF entsprechend aktualisieren. Anmerkung: `git diff --check` meldet Trailing Whitespace in [m5-deployment-readiness.md](m5-deployment-readiness.md) (nicht sicherheitsrelevant).

---

## 8. Freigabeentscheidung

**CONDITIONAL-GO für das erste NAS-Deployment — ausschließlich mit leerer Datenbank und synthetischer Validierung. Kein GO für Restore in die aktive Instanz oder für echte Finanzdaten bis zur Behebung von F-01.**

Bedingungen für die Freigabe des leeren Erststarts:

1. Ausdrückliche Freigabe des Betreiber für genau dieses eingeschränkte Deployment.
2. B-02 (Secret-Lesbarkeit für UID 10001), B-03 (Host-/Cgroup-Kompatibilität der Ressourcengrenzen) und B-04 (persistente Compose-Interpolationsvariablen; Hash-Erzeugung ohne unerfüllbare Abhängigkeiten) vor dem Start geklärt bzw. korrigiert.
3. Host- und Netzwerkbedingungen aus 4.2 bestätigt: Loopback-Negativtest aus dem LAN, tatsächlicher Proxy-Pfad/Quell-CIDR, konfliktfreier Hostname mit TLS-Abdeckung, freier Port, lokale Volumes und keine Port-/Dienstkonflikte.
4. F-01 ist ein materieller Sicherheitsbefund. Der Erststart ohne Restore ist zulässig; jeder Restore in die aktive Instanz und der Import echter Finanzdaten bleiben bis zur Korrektur von F-01 und einem erneuten gezielten Nachweis gesperrt.
5. Vor echten Finanzdaten zusätzlich: verschlüsselte Off-NAS-Sicherung nachgewiesen und ein Restore mit leerem/synthetischem Bestand in isolierter Zielumgebung erfolgreich getestet.

**M5 als vollständige Sicherheitsabnahme:** wegen F-01 **nicht bestanden**; M6 bleibt gesondert freigabepflichtig. Es ist keine große neue Review-Schleife nötig: die Behebung von F-01 ist eng begrenzt und sollte mit einem gezielten Regressionstest nachverifiziert werden.

---

*Erstellt am 2026-12-16. Einzige Repository-Änderung ist diese Datei; keine Codeänderungen, keine Commits, kein Push, kein tatsächliches Deployment, keine NAS-/Reverse-Proxy-/Finanzänderungen, ausschließlich synthetische Testdaten.*
