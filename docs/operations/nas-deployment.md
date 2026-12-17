# OpenPortfolio · M5.1-Deployment und Betrieb auf der Synology DS423+

Stand: 2026-12-17 · Zielrelease **v0.1.0 (MVP First)**

Dieses Dokument beschreibt die konkrete Installation, den sicheren Betrieb, die Datensicherung
und den Rückweg für OpenPortfolio auf der Synology DS423+. Es ergänzt die allgemeinen Regeln in
[DEPLOYMENT.md](../../DEPLOYMENT.md) und ersetzt keine Betreiberfreigabe.

**Referenzprofil.** Die unten beschriebene Loopback-Konfiguration ist das Referenzprofil für den Betrieb hinter einem Reverse Proxy; eine interne Projektbridge ohne veröffentlichten Hostport ist eine gleichwertige Alternative. Start, Backup, Verify und Offline-Restore verwenden die privaten Parameter aus der lokalen Betreiberablage. Der [NAS-Deployment-Bericht](../reviews/m5-nas-deployment-report.md) dokumentiert die Laufzeitprüfungen, die bekannte Einschränkung der lokalen Namensauflösung und den noch offenen Off-NAS-Restore-Nachweis.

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
  - `/data` (Compose-Volume-Schlüssel `openportfolio_data`): SQLite, Originalbelege, Konfiguration.
  - `/backups` (Compose-Volume-Schlüssel `openportfolio_backups`): separate Backup-Bundles außerhalb des aktiven
    Datenverzeichnisses.
- Der interne HTTP-Port `8080` wird an `127.0.0.1:<LOOPBACK_PORT>` für den Synology Reverse Proxy
  veröffentlicht. Die LAN-Isolation wird vor Ort nach Abschnitt 8 bestätigt.
- Bestehende NAS-Dienste (weitere selbst gehostete Dienste) bleiben unverändert;
  OpenPortfolio ist vollständig eigenständig und benötigt keine dieser Dienste.

## 2. Dateien

| Datei | Zweck |
| --- | --- |
| [docker-compose.prod.yml](../../docker-compose.prod.yml) | Eigenständiges gehärtetes Produktionsprofil (Non-Root, `read_only`, `cap_drop: [ALL]`, `no-new-privileges`, Loopback-Port, Secrets, Healthcheck, Log-Rotation, Limits) |
| [deploy/nas/openportfolio.env.example](../../deploy/nas/openportfolio.env.example) | Vorlage für die private Container-Env-Datei (außerhalb von Git kopieren, Modus `0600`) |
| [Dockerfile](../../Dockerfile) | 3-Stage-Build; OCI-Labels `version`/`revision`, Runtime als UID/GID `10001` |
| [M5.1-Qualifikation](../reviews/m5.1-remediation-report.md) | Lokale Prüfergebnisse und ausstehende Bestätigungen auf der NAS |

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
- Jeder Serverstart löscht unter dem exklusiven Installations-Lock alle Browser-Sitzungen, bevor
  der HTTP-Listener öffnet. Nach Neustart oder Offline-Restore erneut anmelden. Schlägt das Löschen
  fehl, bricht der Serverstart ab. Backup und Verify lassen Sitzungen bestehen.
- CSRF-Schutz: Zustandsändernde Browser-Anfragen mit Sitzungscookie einschließlich Logout
  benötigen den passenden Header `X-CSRF-Token`. Der öffentliche Login ist ausgenommen.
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

Private Dateien liegen außerhalb von Git-Checkout und Docker-Build-Kontext. Ihr Verzeichnis
gehört dem Betreiber und hat Modus `0700` oder eine entsprechend restriktive DSM-ACL.

1. **Owner-Hash-Datei** (Compose-Secret, wird nach `/run/secrets/openportfolio_owner_password_hash`
   gemountet): eine Zeile mit dem Argon2id-PHC-String. Host-Eigentümer `10001:10001`
   und Modus `0600` setzen. Alternativ per DSM-ACL ausschließlich der auf dem Host auf
   Container-UID `10001` abgebildeten Identität Leserecht gewähren und allgemeine sowie
   geerbte Gruppen-/Freigaberechte entfernen. Compose übernimmt Rechte und Eigentümer des
   Datei-Bind-Mounts. Die Compose-Attribute `uid`, `gid` und `mode` greifen für File-backed
   Secrets nicht. [Docker-Referenz](https://docs.docker.com/reference/compose-file/services/#secrets)
2. **Runtime-Env-Datei** (Vorlage `deploy/nas/openportfolio.env.example`): optionale Laufzeitwerte
   wie `OPENPORTFOLIO_AUTH_TOKEN`, `OPENPORTFOLIO_SESSION_TTL` und
   `OPENPORTFOLIO_TRUSTED_PROXIES`. Modus `0600`, lesbar für den Compose-Ausführer auf dem Host.
3. **Compose-Env-Datei** (Abschnitt 4): Modus `0600`, lesbar für den Compose-Ausführer und die
   Identität der geplanten Backup-Aufgabe. Sie enthält Pfade und Deployment-Parameter.

Hash für die Erstinstallation mit dem gebauten Image aus Abschnitt 4 erzeugen. Die Werte für
`owner_hash_file` und `image_tag` entsprechen der Compose-Env-Datei. Der folgende Aufruf liest
das Passwort in einer interaktiven Shell ohne Echo und übergibt es ausschließlich über stdin.
Shell-Tracing bleibt aus.

```sh
owner_hash_file='<PRIVATES-VERZEICHNIS>/openportfolio_owner_password_hash'
image_tag='<IMAGE-TAG>'
(
  set +x
  umask 077
  tty_state=$(stty -g) || exit 1
  hash_tmp=$(mktemp "${owner_hash_file}.XXXXXX") || exit 1
  trap 'stty "$tty_state"; rm -f "$hash_tmp"' EXIT
  trap 'exit 1' HUP INT TERM
  printf 'Owner-Passwort: ' >&2
  stty -echo && IFS= read -r op_pw || exit 1
  stty "$tty_state"
  printf '\n' >&2
  printf '%s' "$op_pw" | docker run --rm -i --network none "$image_tag" hash-password > "$hash_tmp" &&
    chmod 600 "$hash_tmp" &&
    mv "$hash_tmp" "$owner_hash_file"
)
# Nach erfolgreicher Erzeugung durch den Betreiber mit den nötigen Dateirechten:
chown 10001:10001 "$owner_hash_file"
```

`hash-password` lehnt zu kurze Passwörter ab und gibt ausschließlich den PHC-String auf stdout aus.
Der Produktionsstart verweigert ohne lesbaren und gültigen Owner-Hash den Start (`fail-closed`).
Ein gesetztes, zu kurzes technisches Token sowie `OPENPORTFOLIO_COOKIE_SECURE=false`,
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
| `OPENPORTFOLIO_DATA_VOLUME`, `OPENPORTFOLIO_BACKUP_VOLUME` | Optional abweichende Docker-Volume-Namen. Standard im Projekt `openportfolio`: `openportfolio_openportfolio_data` und `openportfolio_openportfolio_backups`. Beide separat, lokal auf Btrfs/ext4 und schreibbar für UID 10001. |
| `OPENPORTFOLIO_TIMEZONE` | Optional, Default `Europe/Vienna`. |
| `OPENPORTFOLIO_TRUSTED_PROXIES` | Optional in der Env-Datei: tatsächliche Quell-IP/CIDR des Synology Reverse Proxy (Docker-Bridge-Gateway). Vor Aktivierung auf der NAS bestätigen; leer = Forwarded-Header werden ignoriert. |

### 4.2 Einheitlicher Compose-Aufruf

Zuerst die Runtime-Env-Datei gemäß Abschnitt 3.3 anlegen. Eine separate private Compose-Env-Datei
mit diesen Angaben speichern (alle Platzhalter ersetzen, Pfade absolut):

```sh
OPENPORTFOLIO_IMAGE='<IMAGE-TAG>'
OPENPORTFOLIO_VERSION='<VERSION>'
OPENPORTFOLIO_REVISION='<GIT-COMMIT>'
OPENPORTFOLIO_LOOPBACK_PORT='<LOOPBACK_PORT>'
OPENPORTFOLIO_ENV_FILE='<PRIVATES-VERZEICHNIS>/openportfolio.env'
OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE='<PRIVATES-VERZEICHNIS>/openportfolio_owner_password_hash'
```

Diese Funktion am Beginn jeder Betreiber-Shell oder des Skripts für die geplante Aufgabe
definieren. Absolute Pfade erlauben den Aufruf aus jedem Arbeitsverzeichnis. Bereits exportierte
gleichnamige Projektvariablen vorher aus der Shell entfernen. Compose gibt ihnen Vorrang vor
der Env-Datei. [Docker-Referenz](https://docs.docker.com/compose/how-tos/environment-variables/variable-interpolation/)

```sh
op_compose() {
  docker compose --env-file '<PRIVATE-COMPOSE-ENV-DATEI>' \
    -f '<DEPLOY-VERZEICHNIS>/docker-compose.prod.yml' -p openportfolio "$@"
}
```

### 4.3 Bauen, Secret prüfen und starten

```sh
op_compose config --quiet
op_compose config --services
op_compose build openportfolio

# Jetzt Owner-Hash mit dem gebauten Image erzeugen und Host-Rechte setzen (Abschnitt 3.3).
# Vor Freigabe des Starts Lesbarkeit und read-only Mount unter UID/GID 10001 prüfen.
# Gibt bei Erfolg nur die Dateimetadaten aus.
op_compose run --rm --no-deps -T --entrypoint sh openportfolio -ec '
  path=/run/secrets/openportfolio_owner_password_hash
  test "$(id -u):$(id -g)" = 10001:10001
  test -r "$path"
  test -s "$path"
  grep -q " $path ro[, ]" /proc/self/mountinfo
  stat -c "%u:%g %a" "$path"
'

# Erwartung bei POSIX-Rechten: 10001:10001 600. Bei DSM-ACL zusätzlich die effektiven Host-ACLs prüfen.
# Erster Start mit leerem Datenvolume.
op_compose up -d --no-build openportfolio
op_compose ps
# Bei Bedarf geplant stoppen:
op_compose stop openportfolio
```

Container-Eigenschaften des Profils:

- Compose-Dienst und Projekt `openportfolio`, UID/GID `10001:10001`.
- `read_only: true`, `cap_drop: [ALL]`, `no-new-privileges:true`, `tmpfs /tmp` (64 MiB),
  `mem_limit: 256m`, `restart: unless-stopped`,
  `stop_signal: SIGTERM`, Log-Rotation (`json-file`, 10 MiB × 3).
- Kein Docker-Socket, keine privilegierte Ausführung, keine zusätzlichen Host-Mounts; nur
  `/data`, `/backups` und das read-only Secret unter `/run/secrets/openportfolio_owner_password_hash`.
- Healthcheck: `wget -qO- http://127.0.0.1:8080/healthz` alle 60 s (Startfenster 10 s, 3 Versuche).
- `OPENPORTFOLIO_ENV=production` ist fest gesetzt; synthetische Seeds sind in Produktion gesperrt.

Die DS423+-Messung vom 13.12.2026 dokumentiert einen cgroup-v1-Host ohne CFS-Bandbreite und
ohne PID-Controller. Das MVP-Profil lässt die CPU-Quote und das PID-Limit weg und behält das
Speicherlimit. Vor Ort Docker Engine, Compose, `docker info`, `/proc/cgroups` und die
gemounteten Controller unter `/sys/fs/cgroup` prüfen. Speicherlimit, Volume-Schreibbarkeit und
Härtung am gestarteten Container verifizieren. [Unabhängiger M5-Review, B-03](../reviews/m5-independent-verification.md#41-bestätigte-materielle-blocker)

## 5. Reverse Proxy, HTTPS und Header-Vertrauen

OpenPortfolio folgt den bestehenden Synology-/DDNS-/TLS-Konventionen der anderen Dienste; es werden
**keine** neuen WAN-Portfreigaben und keine Änderungen an bestehenden Diensten vorgenommen.

1. In DSM 7 unter **Systemsteuerung → Anmeldeportal → Erweitert → Reverse Proxy** eine neue Regel
   für einen eigenen, konfliktfreien Hostnamen anlegen (Parameter vom Betreiber bestätigen):
   - Quelle: `HTTPS`, Hostname `<OPENPORTFOLIO-HOSTNAME>`, Port `443`, gesamter Origin `/`.
   - Ziel: `HTTP`, Host `127.0.0.1`, Port `<LOOPBACK_PORT>`, Pfade unverändert, `Host`-Header
     beibehalten.
   - Bestehendes TLS-Zertifikat mit Abdeckung für `<OPENPORTFOLIO-HOSTNAME>` verwenden; HSTS wird von OpenPortfolio
     bei korrekt erkannter HTTPS-Verbindung selbst gesetzt (`Strict-Transport-Security:
     max-age=31536000`).
2. Keine Pfad-Einschränkung auf `/login` oder `/api`: die PWA benötigt `/`, `/assets/*`, `/login`,
   `/api/v1/*`, `/healthz`, `/sw.js`, `/manifest.webmanifest`.
3. Keine zusätzliche Router-Portfreigabe: der interne Port `8080` bleibt ausschließlich an
   `127.0.0.1` gebunden (`op_compose port openportfolio 8080` prüfen). Auch LAN-Clients nutzen HTTPS über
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

- In der Synology-Aufgabenplanung die Funktion aus Abschnitt 4.2 gefolgt von diesem Befehl
  hinterlegen. Die Aufgabenidentität benötigt Docker-Zugriff und Leserecht für die privaten
  Env-Dateien. Das technische Backup-Token kommt aus der Container-Umgebung.

```sh
op_compose exec -T openportfolio \
  sh -c 'wget -qO- --header="Authorization: Bearer $OPENPORTFOLIO_AUTH_TOKEN" --post-data="{}" http://127.0.0.1:8080/api/v1/admin/backups'
```

  Ausgabe ist JSON mit `bundleId` und Manifest; Exitcode 0 bei Erfolg. Voraussetzung:
  `OPENPORTFOLIO_AUTH_TOKEN` (≥ 32 Zeichen) ist in der privaten Env-Datei gesetzt.
- Aufbewahrung: mindestens die letzten N erfolgreichen Bundles (N vom Betreiber festlegen) sowie
  mindestens ein Bundle außerhalb der NAS aufbewahren. Automatisches Pruning ist nicht Bestandteil
  des MVP; alte Bundles erst entfernen, nachdem ein aktuelles, verifiziertes Off-NAS-Backup vorliegt.
- Verifikation eines Bundles:

```sh
bundle_id='<BUNDLE-ID>'
op_compose run --rm --no-deps -T openportfolio \
  verify-backup --scratch-dir /tmp "/backups/$bundle_id"
```

### 6.3 Off-NAS-Sicherung vor produktiven Finanzdaten

Vor dem ersten produktiven Finanzdatenimport ist **zwingend** mindestens eine verschlüsselte,
zugriffsgeschützte Kopie der Sicherungen außerhalb der NAS einzurichten und ein Restore daraus zu
testen (z. B. über die bestehende Synology-Hyper-Backup-Konfiguration mit clientseitiger
Verschlüsselung oder ein vorhandenes verschlüsseltes Offsite-Verfahren des Betreibers). Ziel,
Verschlüsselung und Aufbewahrung sind Betreiberentscheidungen; die Kopie darf keine Secrets
(Env-Datei, Owner-Hash) ungeschützt enthalten.

### 6.4 Restore-Ablauf (dokumentiert und getestet)

Ein Restore erfolgt ausschließlich offline. Bei laufendem Server blockiert der exklusive
Installations-Lock den Zugriff mit `TARGET_IN_USE`. Ablauf für die gestoppte Installation
mit der Funktion aus Abschnitt 4.2:

```sh
bundle_id='<BUNDLE-ID>'

# 1. Dienst stoppen (Ausfallfenster einplanen)
op_compose stop openportfolio

# 2. Bundle verifizieren (Scratch im tmpfs)
op_compose run --rm --no-deps -T openportfolio \
  verify-backup --scratch-dir /tmp "/backups/$bundle_id"

# 3. Dry-Run: Plan und planDigest prüfen (Exit 0 = erlaubt, 3 = blockiert)
op_compose run --rm --no-deps -T openportfolio \
  restore --dry-run --scratch-dir /tmp "/backups/$bundle_id" \
  /data/openportfolio.sqlite /data/receipts /data/config

# 4. Restore ausführen (bei blockiertem Plan nur nach Prüfung mit --confirm-plan <DIGEST>
#    und den explizit genannten --allow-*-Flags gemäß CLI-Vertrag)
op_compose run --rm --no-deps -T openportfolio \
  restore --scratch-dir /tmp "/backups/$bundle_id" \
  /data/openportfolio.sqlite /data/receipts /data/config

# 5. Starten und prüfen
op_compose start openportfolio
# Healthcheck, Anmeldung, Stichprobe Buchungen/Salden/Belege; bei unterbrochenem Restore
# führt der Startup-Guard die Recovery automatisch aus (manuell: `recover-restore`).
```

Der Restore sichert vorhandene Zielartefakte vor dem Austausch, ersetzt sie atomar und stellt bei
Fehlern den vorherigen Stand wieder her. Die Details (Manifest `2.1`, Plan-Digest, Flags) sind im
CLI-Vertrag in [api-requirements.md](../architecture/api-requirements.md) dokumentiert.

Der anschließende Serverstart verwirft auch die Sitzungen aus dem Bundle. Vorherige Cookies
bleiben nach dem Wiederanlauf ungültig.

## 7. Update- und Rollback-Verfahren

- **Versionierung:** Jedes Image wird mit eindeutigem Tag (`openportfolio:vX.Y.Z`),
  `OPENPORTFOLIO_VERSION` und `OPENPORTFOLIO_REVISION` gebaut. Image-ID und Git-Commit werden im
  Betreiberprotokoll festgehalten. `latest` wird nicht verwendet.
- **Update:** Backup und Verify nach Abschnitt 6 durchführen. Vorheriges Image samt Tag, Image-ID
  und Revision aufbewahren. Im freigegebenen Checkout und in der privaten Compose-Env-Datei
  Image-Tag, Version und Revision auf den neuen Stand setzen. Dann `op_compose config --quiet`,
  `op_compose build openportfolio` und `op_compose up -d --no-build openportfolio`. Healthcheck,
  Logs und erneute Anmeldung prüfen. Datenmigrationen laufen beim Start vorwärts.
- **Rollback:** Image-Tag, Version und Revision des zuvor qualifizierten Stands wieder in der
  Compose-Env-Datei setzen. `op_compose config --quiet` und
  `op_compose up -d --no-build openportfolio` ausführen und prüfen. Bei inkompatiblem Schema
  den Dienst stoppen und in der Compose-Env-Datei für Verify, Dry-Run und Offline-Restore des
  Pre-Update-Bundles das neuere Image verwenden (Abschnitt 6.4, Schritte 1–4). Erst danach auf
  das vorherige Image umstellen und per `op_compose up -d --no-build openportfolio` starten. Den Verlust
  von Änderungen seit dem Backup vorher freigeben lassen. Das Rollback-Image muss die
  M5.1-Invalidierung enthalten. Für die Erstinstallation ist der Rückweg
  `op_compose stop openportfolio`. Daten- und Backup-Volumes bleiben erhalten.

## 8. LAN-/WAN-Smoke-Tests nach der Installation

```sh
# Loopback/Container-lokal:
curl -fsS http://127.0.0.1:<LOOPBACK_PORT>/healthz
curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:<LOOPBACK_PORT>/api/v1/summary   # 401

# Über den Reverse Proxy (LAN und WAN, gleicher Hostname):
curl -sSI https://<OPENPORTFOLIO-HOSTNAME>/healthz            # 200
curl -sSI https://<OPENPORTFOLIO-HOSTNAME>/login              # 200 HTML + CSP
curl -sS -o /dev/null -w '%{http_code}\n' https://<OPENPORTFOLIO-HOSTNAME>/api/v1/summary  # 401
```

Danach im Browser (LAN-Gerät und WAN-Gerät): Login mit falschem Passwort → generische Meldung;
korrekter Login → Weiterleitung zur ursprünglich gewünschten Seite; Cookie in den Entwicklerwerkzeugen
als `HttpOnly`, `Secure`, `SameSite=Strict`, Präfix `__Host-` prüfen; Abmelden → danach API `401`;
nach Container-Neustart erneut anmelden und Daten prüfen.
Von einem zweiten LAN-Gerät prüfen, dass `<NAS-LAN-IP>:<LOOPBACK_PORT>` unerreichbar ist und
`op_compose port openportfolio 8080` ausschließlich `127.0.0.1:<LOOPBACK_PORT>` zeigt.
Docker Engine vor Version 28 kann Loopback-Ports im selben L2-Netz erreichbar machen. Bei
Erreichbarkeit den Dienst stoppen und erst nach einer freigegebenen Gegenmaßnahme erneut starten.
[Docker-Portpublizierung](https://docs.docker.com/engine/network/port-publishing/#publishing-ports)

## 9. Erforderliche Betreiberentscheidungen

| Entscheidung | Status / Hinweis |
| --- | --- |
| Eigener freier Hostname, DDNS/DNS und TLS-Zertifikat am Reverse Proxy | TLS-Abdeckung und Erreichbarkeit aus LAN/WAN über die bestehende HTTPS-Oberfläche bestätigen |
| Loopback-Port (`OPENPORTFOLIO_LOOPBACK_PORT`) | Frei wählen; nur `127.0.0.1` |
| Deploy-Pfad und private Pfade für Compose-Env, Runtime-Env und Owner-Hash | Abschnitt 3.3; Besitzer und effektive ACL vor Ort prüfen |
| Initiales Owner-Passwort | Mit `hash-password` erzeugen, sicher hinterlegen; kein Klartext in Git/Logs |
| `OPENPORTFOLIO_TRUSTED_PROXIES` | Tatsächliche Proxy-Quelladresse auf der NAS verifizieren oder leer lassen |
| Docker-/Compose-Version, Cgroups und Loopback-Isolation | Hostdaten und negativer Zugriffstest aus einem zweiten LAN-Gerät |
| Daten- und Backup-Volume | Namen, lokales Dateisystem und Schreibbarkeit für UID 10001 bestätigen |
| Backup-Token, Sicherungszeitpunkt, Aufgabenidentität und Aufbewahrungszahl N | Synology-Aufgabenplanung |
| Off-NAS-Sicherungsziel und Verschlüsselung | Vor produktivem Finanzdatenimport zwingend einrichten und testen |
| Freigegebene Image-Version/Revision, Wartungsfenster und Rückweg | Erststart und spätere Update-/Restore-Fenster festlegen |
| Freigabe des tatsächlichen Deployments | Ausdrückliche Freigabe des Auftraggebers erforderlich |

## 10. Nicht Bestandteil des MVP (Release-Backlog)

- In-Memory-Rate-Limit setzt bei Container-Neustart zurück; persistente Sperren sind nicht
  erforderlich (starkes Argon2id-Passwort, privater Zugang).
- Keine automatische Backup-Rotation, keine automatische verschlüsselte Off-NAS-Übertragung.
- Keine Multi-User-/Rollenverwaltung; M6-MCP-Authentifizierung folgt separat.
- Diese Themen stehen im [Release-Backlog](../release-backlog.md).
