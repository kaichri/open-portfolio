# OpenPortfolio · M5-Deploymentplan und Betrieb auf der Synology DS423+

Stand: 2026-12-16 · Zielrelease **v0.1.0 (MVP First)**

Dieses Dokument beschreibt die konkrete Installation, den sicheren Betrieb, die Datensicherung
und den Rückweg für OpenPortfolio auf der Synology DS423+. Es ergänzt die allgemeinen Regeln in
[DEPLOYMENT.md](../../DEPLOYMENT.md) und ersetzt keine Betreiberfreigabe.

**Freigabegrenze:** Das tatsächliche Deployment auf der NAS, Änderungen am Synology Reverse Proxy
und produktive Finanzdatenimporte erfolgen erst nach ausdrücklicher Freigabe des Auftraggebers.
Der erste NAS-Betrieb läuft ausschließlich mit leerem Ledger beziehungsweise synthetischen Daten.
Werte in spitzen Klammern (`<...>`) sind vom Betreiber zu bestätigende Parameter und wurden bewusst
nicht erfunden.

## 1. Zielarchitektur (unverändert)

- Ein Go-Monolith mit eingebettetem SQLite, eingebetteter React-/TypeScript-PWA (`go:embed`) und
  On-Demand-`pdftotext` in **einem** Container.
- Kein separater Datenbankcontainer, kein Node-Runtime-Container, kein zusätzlicher interner
  Reverse Proxy.
- Persistente Daten außerhalb des Container-Dateisystems:
  - `/data` (Volume `openportfolio_data`): SQLite, Originalbelege, Konfiguration.
  - `/backups` (Volume `openportfolio_backups`): separate Backup-Bundles außerhalb des aktiven
    Datenverzeichnisses.
- Der interne HTTP-Port `8080` wird ausschließlich an `127.0.0.1:<LOOPBACK_PORT>` gebunden und ist
  nur für den Synology Reverse Proxy erreichbar. Keine direkte LAN-/WAN-Exposition.
- Bestehende NAS-Dienste (weitere selbst gehostete Dienste) bleiben unverändert;
  OpenPortfolio ist vollständig eigenständig und benötigt keine dieser Dienste.

## 2. Dateien

| Datei | Zweck |
| --- | --- |
| [docker-compose.prod.yml](../../docker-compose.prod.yml) | Eigenständiges gehärtetes Produktionsprofil (Non-Root, `read_only`, `cap_drop: [ALL]`, `no-new-privileges`, Loopback-Port, Secrets, Healthcheck, Log-Rotation, Limits) |
| [deploy/nas/openportfolio.env.example](../../deploy/nas/openportfolio.env.example) | Vorlage für die private Container-Env-Datei (außerhalb von Git kopieren, Modus `0600`) |
| [Dockerfile](../../Dockerfile) | 3-Stage-Build; OCI-Labels `version`/`revision`, Runtime als UID/GID `10001` |
| [scripts/verify-docker-m5.ps1](../../scripts/verify-docker-m5.ps1) | Isolierte lokale Qualifikation des Produktionsprofils inkl. Auth, Backup-Token, Restore-Drill und Ressourcenmessung |

## 3. Authentifizierung und Secrets

### 3.1 Owner-Konto und Sitzungen

- Genau ein Owner-Konto mit festem Benutzernamen `owner`; kein Registrierungsformular, keine
  Rollen- oder Benutzerverwaltung.
- Passwortspeicherung ausschließlich als Argon2id-PHC-String (`m=65536,t=3,p=2`, 16-Byte-Salt,
  32-Byte-Key). Mindestlänge neuer Passwörter: 12 Zeichen. Klartextpasswörter werden weder
  gespeichert noch geloggt oder in Antworten zurückgegeben.
- Serverseitige Sitzungen in SQLite (`owner_sessions`, Migration `0008`). Gespeichert wird nur der
  SHA-256-Hash des Sitzungstokens; das Roh-Token steht ausschließlich im Cookie.
- Cookie: `__Host-openportfolio_session` (in Produktion), `HttpOnly`, `Secure`, `SameSite=Strict`,
  `Path=/`, Standard-Lebensdauer 12 Stunden (`OPENPORTFOLIO_SESSION_TTL`, max. 720h). Abgelaufene
  oder widerrufene Sitzungen liefern `401`.
- Sitzungsrotation bei jeder Anmeldung: eine vorhandene Sitzung aus dem präsentierten Cookie wird
  widerrufen, danach werden neues Token und neues CSRF-Token ausgestellt.
- CSRF-Schutz: Alle zustandsändernden Browser-Anfragen (`POST`, `PUT`, `PATCH`, `DELETE` außer den
  Auth-Endpunkten) benötigen den zum Sitzungscookie passenden Header `X-CSRF-Token`.
- Login-Rate-Limit: 5 Fehlversuche pro Client und 15 Minuten sowie 20 Fehlversuche global pro
  15 Minuten (Sliding Window, in-memory; ein Neustart setzt den Zähler zurück). Fehlermeldungen
  sind generisch (`401 INVALID_CREDENTIALS`, identisch für falschen Benutzer und falsches Passwort);
  Limit-Überschreitung liefert `429 LOGIN_RATE_LIMITED` mit `Retry-After`.
- Logout (`POST /api/v1/auth/logout`, CSRF-geschützt) widerruft die Sitzung und löscht das Cookie.
- Ein Passwortwechsel (neuer Hash in der Secret-Datei + Neustart) invalidiert alle bestehenden
  Sitzungen automatisch über einen Credential-Fingerabdruck.

### 3.2 Öffentliche und geschützte Endpunkte

- Öffentlich ohne Sitzung: `/healthz` (nur Dienststatus, Zeit, Zeitzone, Extraktor, `syntheticMode`;
  keine Finanz- oder Authdaten), statische PWA-Hülle inkl. `/login`, sowie
  `GET /api/v1/auth/session`, `POST /api/v1/auth/login`, `POST /api/v1/auth/logout`.
- Alle übrigen `/api/v1/*`-Endpunkte erfordern eine gültige Browser-Sitzung (oder das unten
  beschriebene technische Backup-Token für ausschließlich die Backup-Admin-Endpunkte).
- Bestehendes technisches Bearer-Token (`OPENPORTFOLIO_AUTH_TOKEN`): In Produktion **nur** für
  `POST /api/v1/admin/backups` und `POST /api/v1/admin/backups/verify` akzeptiert (mindestens 32
  Zeichen); jeder andere API-Pfad antwortet `403 TECHNICAL_TOKEN_SCOPE_FORBIDDEN`. In der
  Entwicklung behält es optional vollen API-Zugriff für lokale Werkzeuge/Tests. Die spätere
  MCP-Authentifizierung (M6) ist davon vollständig getrennt und wird nicht vermischt.

### 3.3 Secrets außerhalb des Git-Repositories

Zwei private Dateien auf der NAS (oder im Betreiber-Zugriffsspeicher) außerhalb des Git-Checkouts,
jeweils Modus `0600`:

1. **Owner-Hash-Datei** (Compose-Secret, wird nach `/run/secrets/openportfolio_owner_password_hash`
   gemountet): enthält genau eine Zeile mit dem Argon2id-PHC-String. Der Hash wird bewusst nicht
   in die Env-Datei geschrieben, weil Compose `$`-Zeichen in Env-Dateien als Variablen interpretiert.
2. **Env-Datei** (Vorlage `deploy/nas/openportfolio.env.example`): optionale Laufzeitwerte wie
   `OPENPORTFOLIO_AUTH_TOKEN`, `OPENPORTFOLIO_SESSION_TTL`, `OPENPORTFOLIO_TRUSTED_PROXIES`.

Hash erzeugen (Klartext weder in Dateien noch in Shell-History schreiben):

```sh
# Auf der NAS oder lokal mit demselben Image/Binary:
read -rsp 'Owner-Passwort: ' OP_PW; printf '%s' "$OP_PW" | \
  docker compose -f docker-compose.prod.yml run --rm -T openportfolio hash-password \
  > <PRIVATES-VERZEICHNIS>/openportfolio_owner_password_hash; unset OP_PW
chmod 600 <PRIVATES-VERZEICHNIS>/openportfolio_owner_password_hash
cp deploy/nas/openportfolio.env.example <PRIVATES-VERZEICHNIS>/openportfolio.env
chmod 600 <PRIVATES-VERZEICHNIS>/openportfolio.env
```

`hash-password` lehnt zu kurze Passwörter ab und gibt ausschließlich den PHC-String auf stdout aus.
Der Produktionsstart verweigert ohne gültigen Owner-Hash den Start (`fail-closed`). Ein zu kurzes
oder fehlendes technisches Token sowie `OPENPORTFOLIO_COOKIE_SECURE=false`,
`OPENPORTFOLIO_SEED_SYNTHETIC=true` oder unbekannte Umgebungen werden in Produktion abgelehnt.

## 4. Produktionsprofil starten

### 4.1 Erforderliche Compose-Parameter (vom Betreiber zu bestätigen)

| Parameter | Bedeutung / Bestätigung |
| --- | --- |
| `OPENPORTFOLIO_LOOPBACK_PORT` | Freier Loopback-Port der NAS für den Reverse-Proxy-Zielport; kein öffentlicher Port. |
| `OPENPORTFOLIO_ENV_FILE` | Absoluter Pfad zur privaten Env-Datei (Abschnitt 3.3). |
| `OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE` | Absoluter Pfad zur privaten Owner-Hash-Datei (Compose-Secret). |
| `OPENPORTFOLIO_IMAGE` | Versionskontrolliertes Image-Tag, Standard `openportfolio:v0.1.0`. |
| `OPENPORTFOLIO_VERSION`, `OPENPORTFOLIO_REVISION` | OCI-Labels beim Build (z. B. `v0.1.0` und Git-Commit). |
| `OPENPORTFOLIO_DATA_VOLUME`, `OPENPORTFOLIO_BACKUP_VOLUME` | Optional abweichende Volume-Namen (Default `openportfolio_data`, `openportfolio_backups`). Müssen auf lokalem Btrfs/ext4 liegen, niemals SMB/NFS. |
| `OPENPORTFOLIO_TIMEZONE` | Optional, Default `Europe/Vienna`. |
| `OPENPORTFOLIO_TRUSTED_PROXIES` | Optional in der Env-Datei: tatsächliche Quell-IP/CIDR des Synology Reverse Proxy (Docker-Bridge-Gateway). Vor Aktivierung auf der NAS bestätigen; leer = Forwarded-Header werden ignoriert. |

### 4.2 Bauen und starten

```sh
# Im Checkout; alle Pfade als absolute Pfade außerhalb des Repositories setzen:
export OPENPORTFOLIO_IMAGE=openportfolio:v0.1.0
export OPENPORTFOLIO_VERSION=v0.1.0
export OPENPORTFOLIO_REVISION=<GIT-COMMIT>
export OPENPORTFOLIO_LOOPBACK_PORT=<LOOPBACK_PORT>
export OPENPORTFOLIO_ENV_FILE=<PRIVATES-VERZEICHNIS>/openportfolio.env
export OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE=<PRIVATES-VERZEICHNIS>/openportfolio_owner_password_hash

# Konfiguration validieren (ohne Secrets auszugeben; kein `config`-Dump in Logs):
docker compose -f docker-compose.prod.yml -p openportfolio config --quiet

# Image reproduzierbar aus dem versionierten Checkout bauen:
docker compose -f docker-compose.prod.yml -p openportfolio build

# Start (Loopback-Port und Secret-Datei werden erst beim Start eingebunden):
docker compose -f docker-compose.prod.yml -p openportfolio up -d --no-build
docker compose -f docker-compose.prod.yml -p openportfolio ps
```

Container-Eigenschaften des Profils:

- Dienst/Container `openportfolio` (Compose-Projekt `openportfolio`), UID/GID `10001:10001`.
- `read_only: true`, `cap_drop: [ALL]`, `no-new-privileges:true`, `tmpfs /tmp` (64 MiB),
  `pids_limit: 64`, `mem_limit: 256m`, `cpus: 1.0`, `restart: unless-stopped`,
  `stop_signal: SIGTERM`, Log-Rotation (`json-file`, 10 MiB × 3).
- Kein Docker-Socket, keine privilegierte Ausführung, keine zusätzlichen Host-Mounts; nur
  `/data`, `/backups` und das read-only Secret unter `/run/secrets/openportfolio_owner_password_hash`.
- Healthcheck: `wget -qO- http://127.0.0.1:8080/healthz` alle 60 s (Startfenster 10 s, 3 Versuche).
- `OPENPORTFOLIO_ENV=production` ist fest gesetzt; synthetische Seeds sind in Produktion gesperrt.

## 5. Reverse Proxy, HTTPS und Header-Vertrauen

OpenPortfolio folgt den bestehenden Synology-/DDNS-/TLS-Konventionen der anderen Dienste; es werden
**keine** neuen WAN-Portfreigaben und keine Änderungen an bestehenden Diensten vorgenommen.

1. In DSM 7 unter **Systemsteuerung → Anmeldeportal → Erweitert → Reverse Proxy** eine neue Regel
   für den vorgesehenen bestehenden Hostnamen anlegen (Parameter vom Betreiber bestätigen):
   - Quelle: `HTTPS`, Hostname `<NAS-DDNS-HOSTNAME>`, Port `443`, gesamter Origin `/`.
   - Ziel: `HTTP`, Host `127.0.0.1`, Port `<LOOPBACK_PORT>`, Pfade unverändert, `Host`-Header
     beibehalten.
   - Bestehendes TLS-Zertifikat für `<NAS-DDNS-HOSTNAME>` verwenden; HSTS wird von OpenPortfolio
     bei korrekt erkannter HTTPS-Verbindung selbst gesetzt (`Strict-Transport-Security:
     max-age=31536000`).
2. Keine Pfad-Einschränkung auf `/login` oder `/api`: die PWA benötigt `/`, `/assets/*`, `/login`,
   `/api/v1/*`, `/healthz`, `/sw.js`, `/manifest.webmanifest`.
3. Keine zusätzliche Router-Portfreigabe: der interne Port `8080` bleibt ausschließlich an
   `127.0.0.1` gebunden (`docker port openportfolio` prüfen). Auch LAN-Clients nutzen HTTPS über
   den Reverse Proxy; Authentifizierung ist im LAN und von außen identisch verpflichtend.
4. Alle API-Antworten sind `Cache-Control: no-store`; statische Assets werden von der PWA
   (Service Worker) gecacht, niemals `/api/*`, `/healthz` oder `/mcp`. Der Server setzt keine
   CORS-Header (Same-Origin only) und behält die bestehende strenge CSP bei.
5. **Vertrauenswürdige Proxy-Header:** Standardmäßig werden `X-Forwarded-Proto` und
   `X-Forwarded-For` vollständig ignoriert. Erst wenn `OPENPORTFOLIO_TRUSTED_PROXIES` die
   tatsächliche Quelladresse des Synology Reverse Proxy (typischerweise das Docker-Bridge-Gateway
   des Compose-Netzwerks; auf der NAS verifizieren, nicht raten) enthält, werden diese Header
   ausgewertet:
   - `X-Forwarded-Proto`: nur der rechteste Wert zählt und steuert die HTTPS-Erkennung/HSTS.
   - `X-Forwarded-For`: der rechteste nicht vertrauenswürdige Eintrag bestimmt den Rate-Limit-Client;
     vorangestellte gefälschte Einträge werden ignoriert.
   - `X-Real-IP` und andere Header werden nicht verwendet; Forwarded-Header dienen nie zur
     Authentifizierung. In Produktion sind Cookies unabhängig von der Header-Erkennung stets
     `Secure`.
6. Solange die Proxy-Quelladresse nicht bestätigt ist, bleibt `OPENPORTFOLIO_TRUSTED_PROXIES` leer;
   die Anmeldung funktioniert über HTTPS dennoch (Secure-Cookies werden immer gesetzt), nur
   HSTS/Proxy-Client-IP bleiben dann ohne Forwarded-Auswertung.

## 6. Einfache Datensicherung (MVP)

### 6.1 Umfang und Ziel

Der vorhandene, unabhängig abgenommene Backup-Mechanismus erzeugt per `POST /api/v1/admin/backups`
ein konsistentes Bundle (`VACUUM INTO` + `PRAGMA integrity_check` + `PRAGMA foreign_key_check` +
SHA-256 + Originalbelege + konfigurierte Config-Dateien) im separaten Volume `/backups`
außerhalb von `/data`. Es wird keine neue Backup-Orchestrierung eingeführt.

### 6.2 Regelmäßige Sicherung

- In der Synology-Aufgabenplanung (Zeitpunkt, z. B. nachts, vom Betreiber festzulegen) täglich
  folgenden Befehl ausführen (Container-Env enthält das technische Backup-Token; das Token
  erscheint nicht in der Aufgaben-Kommandozeile):

```sh
docker compose -f <DEPLOY-VERZEICHNIS>/docker-compose.prod.yml exec -T openportfolio \
  sh -c 'wget -qO- --header="Authorization: Bearer $OPENPORTFOLIO_AUTH_TOKEN" --post-data="{}" http://127.0.0.1:8080/api/v1/admin/backups'
```

  Ausgabe ist JSON mit `bundleId` und Manifest; Exitcode 0 bei Erfolg. Voraussetzung:
  `OPENPORTFOLIO_AUTH_TOKEN` (≥ 32 Zeichen) ist in der privaten Env-Datei gesetzt.
- Aufbewahrung: mindestens die letzten N erfolgreichen Bundles (N vom Betreiber festlegen) sowie
  mindestens ein Bundle außerhalb der NAS aufbewahren. Automatisches Pruning ist nicht Bestandteil
  des MVP; alte Bundles erst entfernen, nachdem ein aktuelles, verifiziertes Off-NAS-Backup vorliegt.
- Verifikation eines Bundles:

```sh
docker compose -f <DEPLOY-VERZEICHNIS>/docker-compose.prod.yml run --rm openportfolio \
  verify-backup --scratch-dir /tmp /backups/<BUNDLE-ID>
```

### 6.3 Off-NAS-Sicherung vor produktiven Finanzdaten

Vor dem ersten produktiven Finanzdatenimport ist **zwingend** mindestens eine verschlüsselte,
zugriffsgeschützte Kopie der Sicherungen außerhalb der NAS einzurichten und ein Restore daraus zu
testen (z. B. über die bestehende Synology-Hyper-Backup-Konfiguration mit clientseitiger
Verschlüsselung oder ein vorhandenes verschlüsseltes Offsite-Verfahren des Betreibers). Ziel,
Verschlüsselung und Aufbewahrung sind Betreiberentscheidungen; die Kopie darf keine Secrets
(Env-Datei, Owner-Hash) ungeschützt enthalten.

### 6.4 Restore-Ablauf (dokumentiert und getestet)

Ein Restore erfolgt **niemals** während der Container läuft (exklusiver Datenverzeichnis-Lock →
`TARGET_IN_USE`). Ablauf für die aktive Installation:

```sh
# 1. Dienst stoppen (Ausfallfenster einplanen)
docker compose -f docker-compose.prod.yml -p openportfolio stop openportfolio

# 2. Bundle verifizieren (read-only Scratch im tmpfs)
docker compose -f docker-compose.prod.yml -p openportfolio run --rm openportfolio \
  verify-backup --scratch-dir /tmp /backups/<BUNDLE-ID>

# 3. Dry-Run: Plan und planDigest prüfen (Exit 0 = erlaubt, 3 = blockiert)
docker compose -f docker-compose.prod.yml -p openportfolio run --rm openportfolio \
  restore --dry-run --scratch-dir /tmp /backups/<BUNDLE-ID> \
  /data/openportfolio.sqlite /data/receipts /data/config

# 4. Restore ausführen (bei blockiertem Plan nur nach Prüfung mit --confirm-plan <DIGEST>
#    und den explizit genannten --allow-*-Flags gemäß CLI-Vertrag)
docker compose -f docker-compose.prod.yml -p openportfolio run --rm openportfolio \
  restore --scratch-dir /tmp /backups/<BUNDLE-ID> \
  /data/openportfolio.sqlite /data/receipts /data/config

# 5. Starten und prüfen
docker compose -f docker-compose.prod.yml -p openportfolio start openportfolio
# Healthcheck, Anmeldung, Stichprobe Buchungen/Salden/Belege; bei unterbrochenem Restore
# führt der Startup-Guard die Recovery automatisch aus (manuell: `recover-restore`).
```

Der Restore sichert vorhandene Zielartefakte vor dem Austausch, ersetzt sie atomar und stellt bei
Fehlern den vorherigen Stand wieder her. Die Details (Manifest `2.1`, Plan-Digest, Flags) sind im
CLI-Vertrag in [api-requirements.md](../architecture/api-requirements.md) dokumentiert.

### 6.5 Repräsentativer Restore-Test

`scripts/verify-docker-m5.ps1` führt im isolierten Produktionsprofil einen vollständigen
Backup-/Restore-Drill mit ausschließlich synthetischen Daten aus: synthetisches Konto,
Deposit-Buchung `1234.56 EUR` und Portfolio werden über die authentifizierte API angelegt, per
geplantem Backup-Kommando gesichert, verifiziert, in ein frisches Volume restored und in einem
zweiten Produktionscontainer nach Anmeldung auf Konto, Buchung, Portfolio und `netEur = 1234.56`
verglichen. Zusätzlich besteht der bestehende vollständige M4.1e-Domain-Paritäts-Drill weiter.

## 7. Update- und Rollback-Verfahren

- **Versionierung:** Jedes Image wird mit eindeutigem Tag (`openportfolio:vX.Y.Z`),
  `OPENPORTFOLIO_VERSION` und `OPENPORTFOLIO_REVISION` gebaut. Image-ID und Git-Commit werden im
  Betreiberprotokoll festgehalten. `latest` wird nicht verwendet.
- **Update:** Vorher verifiziertes Backup erstellen; aktuelle Image-ID notieren; neues Image bauen
  bzw. bereitstellen; `docker compose -f docker-compose.prod.yml -p openportfolio up -d --no-build`;
  Healthcheck, Logs ohne Fehler und Login-Smoke-Test prüfen. Datenmigrationen laufen versioniert
  beim Start (vorwärts; bestehende Migrationen bleiben unverändert).
- **Rollback:** Vorheriges Image behalten und mit
  `OPENPORTFOLIO_IMAGE=<VORHERIGES-TAG> docker compose -f docker-compose.prod.yml -p openportfolio up -d --no-build`
  zurückschalten. Wurde mit dem neuen Stand bereits eine neue Schema-Migration angewandt, kann das
  ältere Binary den neueren Schemastand ablehnen; dann ist der dokumentierte Restore des
  Pre-Update-Backups der Rückweg. Kein automatisches Löschen alter Images/Bundles im MVP.

## 8. LAN-/WAN-Smoke-Tests nach der Installation

```sh
# Loopback/Container-lokal:
curl -fsS http://127.0.0.1:<LOOPBACK_PORT>/healthz
curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:<LOOPBACK_PORT>/api/v1/summary   # 401

# Über den Reverse Proxy (LAN und WAN, gleicher Hostname):
curl -sSI https://<NAS-DDNS-HOSTNAME>/healthz            # 200
curl -sSI https://<NAS-DDNS-HOSTNAME>/login              # 200 HTML + CSP
curl -sS -o /dev/null -w '%{http_code}\n' https://<NAS-DDNS-HOSTNAME>/api/v1/summary  # 401
```

Danach im Browser (LAN-Gerät und WAN-Gerät): Login mit falschem Passwort → generische Meldung;
korrekter Login → Weiterleitung zur ursprünglich gewünschten Seite; Cookie in den Entwicklerwerkzeugen
als `HttpOnly`, `Secure`, `SameSite=Strict`, Präfix `__Host-` prüfen; Abmelden → danach API `401`;
PWA-Installation und kurzer Offline-/Online-Check; Service-Worker-Cache enthält keine `/api/`-URLs.
Von einem zweiten LAN-Gerät prüfen, dass `<NAS-LAN-IP>:<LOOPBACK_PORT>` nicht erreichbar ist und
`docker port openportfolio` ausschließlich `127.0.0.1:<LOOPBACK_PORT>->8080/tcp` zeigt.

## 9. Erforderliche Betreiberentscheidungen

| Entscheidung | Status / Hinweis |
| --- | --- |
| Bestehender Hostname, DDNS und TLS-Zertifikat für den Reverse Proxy | Zu bestätigen; keine neuen WAN-Portfreigaben |
| Loopback-Port (`OPENPORTFOLIO_LOOPBACK_PORT`) | Frei wählen; nur `127.0.0.1` |
| Private Pfade für Env-Datei und Owner-Hash-Datei | Außerhalb Git, Modus `0600` |
| Initiales Owner-Passwort | Mit `hash-password` erzeugen, sicher hinterlegen; kein Klartext in Git/Logs |
| `OPENPORTFOLIO_TRUSTED_PROXIES` | Tatsächliche Proxy-Quelladresse auf der NAS verifizieren oder leer lassen |
| Sicherungszeitpunkt, Aufbewahrungszahl N | Synology-Aufgabenplanung; täglich empfohlen |
| Off-NAS-Sicherungsziel und Verschlüsselung | Vor produktivem Finanzdatenimport zwingend einrichten und testen |
| Update-Fenster und Rollback-Image-Aufbewahrung | Vor erstem Update festlegen |
| Freigabe des tatsächlichen Deployments | Ausdrückliche Freigabe des Auftraggebers erforderlich |

## 10. Nicht Bestandteil des MVP (Release-Backlog)

- In-Memory-Rate-Limit setzt bei Container-Neustart zurück; persistente Sperren sind nicht
  erforderlich (starkes Argon2id-Passwort, privater Zugang).
- Keine automatische Backup-Rotation, keine automatische verschlüsselte Off-NAS-Übertragung.
- Keine Multi-User-/Rollenverwaltung; M6-MCP-Authentifizierung folgt separat.
- Diese Themen stehen im [Release-Backlog](../release-backlog.md).
