# OpenPortfolio · M5 Deployment Readiness (MVP First)

**Datum:** 2026-12-16  
**Referenzbasis:** `82b130a` (M4.3c-Abschluss), unabhängiger M4.3bc-Bericht unverändert gesichert in `2d36817`  
**Umfang:** Lokale Umsetzung und Qualifikation von M5 „Secure NAS Deployment Preparation (MVP First)“  
**Status:** Umgesetzt und qualifiziert; **kein NAS-Deployment, keine Reverse-Proxy-Änderung, kein Push, kein produktiver Finanzdatenimport**  
**Empfehlung:** **CONDITIONAL-GO** für das erste NAS-Deployment mit leerem bzw. synthetischem Ledger (Bedingungen siehe Abschnitt 9)

---

## 1. Ausgangslage und Abgrenzung

- Der unabhängige M4.3bc-Bericht wurde unverändert als lokaler Dokumentationscommit `2d36817` gesichert.
- Die bestätigte Architektur bleibt unverändert: ein modularer Go-Monolith mit eingebettetem SQLite, eingebettetem React/TypeScript-PWA-Frontend und `go:embed`-Auslieferung in einem einzigen schlanken Container. Keine zusätzliche Datenbank, kein Node-/Reverse-Proxy-Container, keine neue externe Abhängigkeit außer `golang.org/x/crypto` (Argon2id). Der Finanzkern wurde nicht verändert.
- Keine Zugriffe auf die Synology DS423+, keine Änderungen an bestehenden NAS-Diensten (weitere selbst gehostete Dienste), keine Änderungen am Synology Reverse Proxy.
- Alle Tests, Beispiele und Drills verwenden ausschließlich synthetische Daten. M6 (MCP) ist nicht implementiert. Der M5-Backup-/Restore-Pfad baut auf dem abgenommenen Backup-Subsystem auf; es gab keine grundlegende Neukonstruktion und keine weiteren Backup-/Restore-Optimierungen.

---

## 2. Umgesetzte Authentifizierung und Zugriffssicherheit

### 2.1 Einzel-Owner-Konto und Passwortprüfung

- Genau ein Eigentümerkonto mit festem Benutzernamen `owner`; keine Registrierung, keine Rollen-/Benutzerverwaltung, keine Öffentlichkeitsfreigabe.
- Passwort wird ausschließlich als Argon2id-PHC-String gespeichert/konfiguriert (`m=65536` KiB, `t=3`, `p=2`, 16-Byte-Salt, 32-Byte-Key). Mindestlänge 12 Zeichen (Runen), maximale Eingabe 1024 Bytes, keine reine Leerzeichenfolge.
- Strenges PHC-Parsing mit Grenzen (Speicher 19–512 MiB, Iterationen 1–16, Parallelität 1–16, Salt 8–64 Bytes, Key 16–128 Bytes) verhindert teure Fehlkonfigurationen.
- CLI `openportfolio hash-password` liest das Passwort nur von `stdin` (eine Zeile, CRLF-tolerant, max. 4096 Bytes), gibt ausschließlich den PHC-String aus und schreibt niemals Klartext in Dateien oder Logs.
- Quelle des Hashes in Produktion: `OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE` (Datei-Secret) oder `OPENPORTFOLIO_OWNER_PASSWORD_HASH`; Compose mountet die private Hash-Datei als Secret, um `$`-Interpolation des PHC-Strings in `env_file` zu vermeiden.
- Produktionsstart ist **fail-closed**: ohne gültigen Owner-Hash, mit Setzungsversuch synthetischer Daten (`OPENPORTFOLIO_SEED_SYNTHETIC=true`), mit unsicherem Cookie-Schalter oder zu kurzem technischem Token (`< 32` Zeichen) verweigert der Server den Start.

### 2.2 Serverseitige Sitzungen, Cookies, CSRF

- Migration `0008_m5_owner_sessions.sql` legt `owner_sessions` als `STRICT`-Tabelle an. Gespeichert werden nur SHA-256-Hash des Sitzungstokens, CSRF-Token, Credential-Fingerprint, Zeitstempel und Widerrufszeitpunkt – niemals das Klartext-Token.
- Sitzungstoken: 32 Zufallsbytes (base64url); CSRF-Token pro Sitzung; Credential-Fingerprint (SHA-256 des kanonischen Hashes) invalidiert alle Sitzungen automatisch bei Passwortwechsel.
- Cookie in Produktion: `__Host-openportfolio_session` mit `HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/` (kein `Domain`). In Entwicklung ist der unsichere Cookie-Name nur mit `OPENPORTFOLIO_ENV=development` und explizitem `OPENPORTFOLIO_COOKIE_SECURE=false` zulässig.
- Absolute Sitzungsdauer: Standard 12h, konfigurierbar über `OPENPORTFOLIO_SESSION_TTL` (Maximum 720h). Sitzungen sind in SQLite persistiert und überleben einen Container-Neustart; abgelaufene/widerrufene Sitzungen werden bei der nächsten Anmeldung bereinigt.
- **Rotation:** Jede erfolgreiche Anmeldung widerruft eine vorhandene alte Cookie-Sitzung und stellt ein neues Token/Cookie aus. Ein erneutes Einloggen mit demselben Konto erzeugt also eine neue Sitzung; das alte Token liefert `401`.
- **Logout:** `POST /api/v1/auth/logout` ist idempotent (`204`), bei gültiger Cookie-Sitzung CSRF-geschützt, widerruft die Sitzung serverseitig und löscht das Cookie (`Max-Age=0`). Danach liefert die alte Sitzung `401`.
- **CSRF:** Alle unsicheren Methoden (`POST`/`PUT`/`PATCH`/`DELETE`) auf authentifizierten API-Routen mit Cookie-Sitzung benötigen den Header `X-CSRF-Token` mit dem Sitzungstoken (Vergleich in konstanter Zeit). Fehlender oder falscher Header liefert `403`. Reine Lese-Requests (`GET`/`HEAD`) benötigen kein CSRF-Token.
- **Login-Rate-Limit:** In-Memory-Sliding-Window mit Standard `5` Fehlversuchen pro Client und `20` global pro `15 min`; Antwort `429 LOGIN_RATE_LIMITED` mit `Retry-After`. Erfolgreiche Anmeldung setzt den Client-Zähler zurück. Das Limit setzt bei Container-Neustart zurück (dokumentierter, nicht blockierender Backlog-Punkt).
- **Generische Fehler:** Falscher Benutzername und falsches Passwort liefern identisch `401 INVALID_CREDENTIALS`; auch bei falschem Benutzernamen wird eine Argon2-Verifikation durchgeführt, um Timing-Unterschiede zu vermeiden. Es gibt keine Auskunft über Existenz von Konten.

### 2.3 Endpunkt- und Middleware-Schutz

- Öffentlich: `/healthz` (keine privaten Daten), statische SPA-/PWA-Assets inkl. Login-Seite sowie `GET /api/v1/auth/session`, `POST /api/v1/auth/login`, `POST /api/v1/auth/logout`.
- Alle übrigen `/api/v1/*`-Routen sind ohne gültige Owner-Session oder gültiges technisches Token nicht erreichbar (`401`).
- `/api/*` erhält weiterhin `Cache-Control: no-store`; bestehende CSP, `Permissions-Policy` und SPA-Fallback-/404-Regeln bleiben erhalten; es werden keine CORS-Header ausgegeben (same-origin).
- **Technisches Bearer-Token** (`OPENPORTFOLIO_AUTH_TOKEN`, mindestens 32 Zeichen): In Produktion ausschließlich für `POST /api/v1/admin/backups` und `POST /api/v1/admin/backups/verify` zugelassen (für die geplante Sicherung); jeder andere API-Aufruf mit diesem Token liefert `403 TECHNICAL_TOKEN_SCOPE_FORBIDDEN`. In Entwicklung bleibt das Token für bestehende Tooling-/Testpfade voll nutzbar. Browser-Session und technisches Token sind getrennte Identitäten; MCP-Authentifizierung folgt separat in M6.
- **Dev-Kompatibilitätsmodus:** Ohne Owner-Hash und ohne Token ist der Server nur mit `OPENPORTFOLIO_ENV=development` startbar (bestehende lokale Tests/Tooling). In Produktion ist dieser Modus unmöglich.

### 2.4 Proxy-Vertrauen und HTTPS-Erkennung

- `OPENPORTFOLIO_TRUSTED_PROXIES` (kommaseparierte IPs/CIDRs): Standard leer, dann werden sämtliche Forwarded-Header ignoriert.
- Nur wenn die direkte TCP-Quelladresse in der Trusted-Liste liegt, wird das **rechtsseitige** `X-Forwarded-Proto` für HTTPS-Erkennung und HSTS (`Strict-Transport-Security: max-age=31536000`) ausgewertet. `X-Forwarded-For` wird nur vom vertrauten Peer und nur bis zum ersten nicht vertrauten Eintrag von rechts für den Rate-Limit-Clientkey verwendet. `X-Real-IP` wird ignoriert.
- Secure-Cookies sind in Produktion unabhängig von Proxy-Headern immer aktiv; HTTPS-Erkennung beeinflusst nur HSTS und Weiterleitungs-/Schemainformationen. Die tatsächliche Quelladresse des Synology Reverse Proxy (Docker-Bridge-Gateway) ist vor Aktivierung auf der NAS zu bestätigen.

### 2.5 Frontend, Login und PWA-Cache-Grenze

- React-Auth-Kontext (`AuthProvider`) prüft `/api/v1/auth/session`, injiziert das CSRF-Token für unsichere API-Aufrufe und reagiert zentral auf `401` (Query-Cache leeren, Ablaufstatus setzen).
- Neue deutschsprachige Login-Seite (`/login`) im bestehenden Designsystem: Benutzername (vorbelegt `owner`), Passwort, generische Fehlermeldungen, Hinweis bei abgelaufener Sitzung („Deine Sitzung ist abgelaufen. Bitte melde dich erneut an.“), Rate-Limit-Hinweis.
- Geschützte Routen leiten auf `/login?scope=all&next=<originärer Pfad inkl. Query>&reason=expired` (bei Ablauf) um; nach erfolgreicher Anmeldung Rückkehr zum ursprünglich angefragten Pfad. `sanitizeNextPath` verhindert Open-Redirects (nur same-origin-Pfade ab einzelnem `/`, keine `//`, kein Backslash, keine Steuerzeichen, nicht `/login`, max. 2048 Zeichen).
- Logout-Schaltfläche mit Benutzername in Desktop-Sidebar und mobilem Drawer; nach Logout Weiterleitung zur Login-Seite.
- Service Worker unverändert statisch-only: `runtimeCaching: []`, Navigations-Denylist für `/api/`, `/healthz`, `/mcp`, `/assets/`. Keine Finanzdaten im PWA-Cache (per Playwright und Docker-Smoke geprüft).

---

## 3. Unterstützte Sicherheits- und Deployment-Konfiguration

### 3.1 Laufzeit- und Sicherheitsprofil (`docker-compose.prod.yml`)

| Merkmal | Umsetzung |
| --- | --- |
| Dienst/Container | Einzelner Dienst `openportfolio`, Compose-Projektname `openportfolio`, Image `${OPENPORTFOLIO_IMAGE:-openportfolio:v0.1.0}` |
| Identität | `user: "10001:10001"`, `read_only: true`, `cap_drop: [ALL]`, `security_opt: no-new-privileges:true` |
| Ressourcen | `pids_limit: 64`, `mem_limit: 256m`, `cpus: 1.0`, `tmpfs /tmp` 64 MiB (`rw,noexec,nosuid,nodev`) |
| Neustart/Stopp | `restart: unless-stopped`, `stop_signal: SIGTERM`, `stop_grace_period: 30s` |
| Netzwerk | Ausschließlich `127.0.0.1:${OPENPORTFOLIO_LOOPBACK_PORT}:8080` (Loopback-Bindung für den Synology Reverse Proxy); keine öffentliche Portfreigabe |
| Persistenz | Named Volumes `openportfolio_data:/data` (SQLite, Originalbelege, Config) und `openportfolio_backups:/backups` (separates Backup-Ziel, nicht im aktiven Datenverzeichnis) |
| Secrets | Private Env-Datei `${OPENPORTFOLIO_ENV_FILE}` außerhalb Git; Owner-Passwort-Hash als Compose-Secret-Datei `${OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE}` → `/run/secrets/openportfolio_owner_password_hash` |
| Healthcheck | `wget -qO- http://127.0.0.1:8080/healthz`, Intervall 60s, Timeout 3s, Startperiode 10s, 3 Retries |
| Logging | `json-file` mit Rotation `max-size: 10m`, `max-file: 3` |
| Kein Docker-Socket | Keine Socket-Mounts, keine zusätzlichen Host-Mounts |
| Image-Metadaten | OCI-Labels `org.opencontainers.image.title/version/revision`; Build-Args `OPENPORTFOLIO_VERSION`/`OPENPORTFOLIO_REVISION`; `/data/{backups,receipts,config}` und `/backups` im Image vorbereitet und `10001:10001` zugeordnet |

### 3.2 Konfigurationsvariablen

| Variable | Bedeutung | Produktionsverhalten |
| --- | --- | --- |
| `OPENPORTFOLIO_ENV` | Laufzeitmodus | `production` im Compose-Profil fixiert |
| `OPENPORTFOLIO_OWNER_PASSWORD_HASH` / `_FILE` | Argon2id-PHC-Hash des Owner-Passworts | In Produktion Pflicht; fehlend/ungültig = Startabbruch |
| `OPENPORTFOLIO_AUTH_TOKEN` | Technisches Bearer-Token | Optional; in Produktion nur Backup-/Verify-Endpunkte, min. 32 Zeichen |
| `OPENPORTFOLIO_SESSION_TTL` | Absolute Sitzungsdauer | Default `12h`, max. `720h`, ungültig = Startabbruch |
| `OPENPORTFOLIO_COOKIE_SECURE` | Nur Entwicklung: unsicheren Cookie erlauben | In Produktion `false` = Startabbruch |
| `OPENPORTFOLIO_TRUSTED_PROXIES` | Vertrauenswürdige Reverse-Proxy-IPs/CIDRs | Default leer (Forwarded-Header ignorieren); ungültige Einträge = Startabbruch |
| `OPENPORTFOLIO_TIMEZONE` | Zeitzone für Stichtag/Monatsgrenzen | Default `Europe/Vienna` |
| `OPENPORTFOLIO_SEED_SYNTHETIC` | Synthetischer Testbestand | In Produktion `true` = Startabbruch |
| `OPENPORTFOLIO_DATA_DIR`/`_DB_PATH`/`_RECEIPTS_DIR`/`_CONFIG_DIR`/`_BACKUP_DIR` | Persistenzpfade | Im Compose-Profil fest auf `/data/*` bzw. `/backups` gesetzt |

Vorlage: `deploy/nas/openportfolio.env.example` (ohne echte Werte).

### 3.3 Reverse Proxy und HTTPS (Plan, nicht auf NAS ausgeführt)

- Vorgesehen ist der bestehende **Synology Reverse Proxy** mit dem vorhandenen DDNS-/TLS-Setup; **keine neue WAN-Portfreigabe**, keine Erstellung/Änderung von Zertifikaten oder Proxy-Regeln durch dieses Arbeitspaket.
- Der Reverse Proxy terminiert TLS auf dem bestehenden HTTPS-Hostnamen und leitet intern an `http://127.0.0.1:<LOOPBACK_PORT>` (Container-Port 8080, nur Loopback) weiter.
- Hostname, Loopback-Port, private Pfade und die tatsächliche Proxy-Quelladresse sind **Platzhalter** und müssen vom Betreiber bestätigt werden; der Plan erfindet keine NAS-Pfade, Ports, Hostnamen oder Zugangsdaten.
- Nach Bestätigung der Proxy-Quelladresse wird `OPENPORTFOLIO_TRUSTED_PROXIES` gesetzt, damit HTTPS-Erkennung, HSTS und der Client-IP-Schlüssel des Login-Rate-Limits korrekt funktionieren. Ohne diesen Eintrag bleiben Cookies sicher, aber Forwarded-Header werden ignoriert und kein HSTS gesendet.

### 3.4 Backup- und Restore-Strategie (MVP)

- Bestehendes atomares Backup (`VACUUM INTO` + `integrity_check` + `foreign_key_check` + SHA-256 + Manifest/Originalbelege/Config) wird unverändert genutzt; Ziel ist das separate Volume `/backups`.
- **Regelmäßige Sicherung:** tägliche Synology-Aufgabe (Task Scheduler), die im laufenden Container per `wget` mit dem technischen Backup-Token `POST /api/v1/admin/backups` gegen `127.0.0.1:8080` auslöst; Token liegt in der privaten Env-Datei und wird im Container über die Umgebung genutzt (kein Klartext in Skripten/Logs).
- **Verifikation:** `POST /api/v1/admin/backups/verify` (bzw. CLI `verify-backup`) prüft Integrität und Manifest; im Docker-Drill mit `200` bestätigt.
- **Restore:** dokumentierter Ablauf in `docs/operations/nas-deployment.md` (Dienst stoppen, Bundle verifizieren, Dry-Run mit Plan-Digest, Restore mit Bestätigung, Start, Stichprobe). Der bestehende Startup-Recovery-Guard für unterbrochene Restores bleibt erhalten.
- **Off-NAS-Pflicht:** Vor dem ersten produktiven Finanzdatenimport muss der Betreiber eine verschlüsselte Off-NAS-Kopie außerhalb der DS423+ nachweisen und einen Restore mit leerem/synthetischem Bestand bestätigen. Automatisierte Off-NAS-Übertragung und Aufbewahrungsrotation sind bewusst nicht Teil des MVP (Backlog).
- **Repräsentativer Restore-Test:** Im M5-Docker-Skript mit synthetischem Bestand (Konto, Einzahlung `1234.56`, Portfolio) vollständig ausgeführt: Backup erzeugt, verifiziert, offline in ein frisches Volume restauriert, wiederhergestellter Container gestartet, Konten/Buchungen/Portfolios/Nettowert (`1234.56`) mit dem Original verglichen.

### 3.5 Update und Rollback

- Image versioniert über Tag `OPENPORTFOLIO_IMAGE` (Default `openportfolio:v0.1.0`), OCI-Label `version`/`revision` und revisionierten Checkout; Build-Ablauf im Runbook dokumentiert.
- Update: Image mit neuem Tag/Revision bauen, Backup + Verify ausführen, Container neu erstellen (`docker compose ... up -d`), Healthcheck und Smoke-Tests prüfen; Rollback auf vorheriges Image-Tag mit denselben persistierten Volumes (bei inkompatiblen Migrationen vorher Backup-Restore gemäß Runbook). Details: `docs/operations/nas-deployment.md`, Abschnitt 7.

---

## 4. Tatsächlich ausgeführte Qualifikation

Alle Prüfungen wurden lokal bzw. in isolierten lokalen Docker-Containern mit synthetischen Daten ausgeführt. Nicht auf der DS423+ und nicht gegen produktive Finanzdaten.

| Prüfung | Befehl / Artefakt | Ergebnis |
| --- | --- | --- |
| Go-Formatierung/Vet | `go vet ./...` | **PASS**, 0 Befunde |
| Vollständige Go-Regressionssuite (Windows) | `go test -count=1 ./...` | **PASS**, alle 10 Pakete: `api` 107.727s (inkl. neuer M5-Suiten), `auth` 0.816s, `backup` 40.184s, `coinbase` 1.307s, `credit` 2.355s, `db` 5.992s, `imports` 0.713s, `ledger` 1.009s, `money` 0.242s, `valuation` 10.119s |
| Linux Race-Detector (`auth`) | `CGO_ENABLED=1 go test -race -count=1 ./internal/auth` in `golang:1.25-alpine` | **PASS**, `1.781 s`, 0 Races |
| Linux Race-Detector (`api`, M5-Fokus) | `CGO_ENABLED=1 go test -race -count=1 -run '^TestM5' ./internal/api` in `golang:1.25-alpine` | **PASS**, `4.428 s`, 0 Races |
| Neue M5-Go-Tests | `internal/auth/auth_test.go`, `internal/api/m5_auth_test.go` | **PASS**: Passwort-Policy/PHC-Grenzen, Argon2-Verifikation, Sliding-Window-/Global-/Success-Reset-Limiter, Sitzungsrotation/-widerruf/-ablauf/-Fingerprint; Login-Cookie/Secure/HttpOnly/SameSite, Rotation, CSRF-Matrix, Sitzungsablauf + Persistenz über Store-/Server-Neustart, geschützte Endpunktmatrix, öffentliche Endpunkte, Produktions-Fail-Closed und Token-Scope, Dev-Modi, Proxy-Header-Vertrauensgrenzen/HSTS, CORS/Security-Header |
| Frontend-Typcheck | `npm run typecheck` | **PASS** |
| Frontend-Unit-Tests | `npm test` | **PASS**, **9/9** (8 bestehende + `sanitizeNextPath`-Matrix inkl. `//evil`, Backslash, `/login`, Steuerzeichen, Längenlimit) |
| PWA-Build | `npm run build` | **PASS**; PWA-Precache 26 Einträge / 1496,79 KiB; `sw.js` + Workbox erzeugt; Bundle JS+CSS gzip ca. 424,9 kB (M4-Stand 418,5 kB, Zuwachs durch Auth-UI/Client) |
| Playwright-E2E gesamt | `npx playwright test --workers=2 --retries=0` mit `OP_BINARY_PATH` | **PASS**, **20/20** in `19,2 s` (18 bestehende Tests im Dev-No-Auth-Kompatibilitätsmodus unverändert grün + 2 neue M5-Tests) |
| Neue Playwright-Tests | `frontend/tests/m5-auth.spec.ts` | **PASS**: (1) Login-Redirect auf ursprüngliche Route `/positions?scope=flatex&asOf=2026-12-11`, generische Fehlermeldung, erfolgreicher Login, Cookie `HttpOnly`/`SameSite=Strict`, Cache Storage ohne `/api`/`/healthz`, Logout, danach API `401` und geschützte Route → `/login`; (2) Sitzungsverlust per Cookie-Löschung + Navigation → `/login?...reason=expired` mit Ablaufhinweis, Re-Login zurück zu `/imports` („Importvorschau & Dublettenprüfung“) |
| CLI `hash-password` | manuell mit gültigem und zu kurzem synthetischem Passwort | **PASS**: gültig liefert `$argon2id$v=19$m=65536,t=3,p=2$…` auf stdout; zu kurz exit `1` mit Policy-Meldung; kein Klartext in Ausgabe/Datei/Log |
| Gehärteter Produktions-Docker-Drill | `powershell -ExecutionPolicy Bypass -File scripts/verify-docker-m5.ps1` | **EXIT=0**, alle Schritte grün, Cleanup ohne Reste (Details unten) |
| Geplantes Backup per Container-Aufruf | `docker exec … sh -c 'wget … --header=Authorization: Bearer $OPENPORTFOLIO_AUTH_TOKEN --post-data={} http://127.0.0.1:8080/api/v1/admin/backups'` im M5-Skript | **PASS**: Bundle `openportfolio-backup-20261216T132902.801478665Z`, HTTP-Verify `200`, Token-Scope `403` auf `/api/v1/summary` |
| Offline-Restore-Drill (synthetisch) | im M5-Skript: Restore in frisches Volume `op-verify-m5-dst-*`, Neustart mit Produktionsprofil | **PASS**: Parität `accounts=ok activities=ok portfolios=ok netEur=1234.56` |

### Details des M5-Docker-Drills (`scripts/verify-docker-m5.ps1`)

Der Drill baut das Produktions-Image mit OCI-Labels (`org.opencontainers.image.version`/`revision` aus dem Skript übergeben), prüft Fail-Closed-Fälle, startet das Produktionsprofil isoliert mit privaten temporären Dateien außerhalb Git und verifiziert:

1. **Fail-Closed:** Start ohne Owner-Hash (`missingOwner=1`), mit `OPENPORTFOLIO_SEED_SYNTHETIC=true` (`prodSeed=1`), mit `OPENPORTFOLIO_COOKIE_SECURE=false` (`insecureCookie=1`) und mit zu kurzem Token (`shortToken=1`) jeweils Exit ungleich 0.
2. **Hardening:** `user=10001:10001`, `read_only=true`, `cap_drop=ALL`, `no-new-privileges=true`, ausschließlich die erwarteten Mounts `/data`, `/backups`, `/run/secrets/openportfolio_owner_password_hash`, Portbindung nur an Loopback, OCI-Labels `version=v0.1.0-verify`, `revision=2d36817`.
3. **Öffentliche Oberfläche:** SPA `200`, CSP vorhanden, `sw.js` `200` mit `runtimeCaching` leer, unauthentifizierte API `401`, keine CORS-Header, Forwarded-Header von nicht vertrauter Quelle ohne HSTS.
4. **Cookie-Sicherheit:** `__Host-openportfolio_session`, `HttpOnly=true`, `Secure=true`, `SameSite=Strict`.
5. **Auth/CSRF/Resource:** falscher Login → generisches `401`; Login → Cookie; POST ohne/mit falschem CSRF-Token → `403`; mit Token synthetisches Konto, Einzahlung `1234.56` und Portfolio angelegt (`201`), Nettowert `1234.56`.
6. **Rotation:** Zweiter Login mit demselben Konto → alter Cookie `401`, neuer Cookie `200`.
7. **Restart-Persistenz:** `docker compose restart` → Sitzung weiter gültig, Konto und Nettowert `1234.56` persistiert.
8. **Backup/Token-Scope:** Backup über den geplanten Container-`wget`-Aufruf erfolgreich, technisches Token auf `/api/v1/summary` `403`, Verify `200`.
9. **Restore:** Offline-Restore in frisches Volume, Containerstart mit Produktionsprofil, Parität von Konten, Buchungen, Portfolios und `netEur=1234.56`.
10. **Logout/Rate-Limit:** Logout `204`, Cookie gelöscht, alte Sitzung `401`; fünf fehlerhafte Anmeldungen → `429` mit `Retry-After`.

**Hinweis zur Testabdeckung:** Die bestehenden Skripte `scripts/verify-docker-backup-restore-m41e.ps1` und `scripts/verify-fresh-checkout-m41f.ps1` wurden auf den neuen Produktions-Auth-Pfad (synthetischer Owner-Hash + Login statt Bearer) angepasst, aber im kompakten M5-Lauf nicht erneut ausgeführt. Der M5-Drill deckt Backup/Verify/Restore und den gehärteten Produktionsstart inklusive Auth ab; die M4.1e-/M4.1f-Fachlogik selbst wurde nicht verändert.

---

## 5. Gemessener Ressourcenverbrauch

Messung im isolierten gehärteten Produktionscontainer auf dem lokalen Docker-Host (Docker Engine 29.8.0, Linux-Container). **Keine DS423+-Messung**; diese erfolgt nach ausdrücklicher Deployment-Freigabe.

| Metrik | Budget (DS423+) | Messung M5 | Bewertung |
| --- | --- | --- | --- |
| Image-Größe (`openportfolio:m5-20261216142849-7284`) | schlank | **70,9 MB** | gegenüber M4 (68,7–70,7 MB) praktisch unverändert |
| Start bis `/healthz` ok | schnell | **728,8 ms** | gut |
| Idle-RAM / CPU / PIDs | `< 100 MB` / nahe 0 % | **6,383 MiB / 0,00 % / 7** | deutlich unter Budget |
| Post-Load-RAM / CPU | `< 200 MB` / nahe 0 % | **141 MiB / 0,00 %** | innerhalb Budget; höher als M4 wegen mehrfacher Argon2id-Verifikationen (64-MiB-Speicherbedarf pro Login) im Drill |
| Disk-I/O Idle → Post-Load | minimal | `0 B` Read / `733 kB` → `2,79 MB` Write | minimal |

Der Post-Load-Wert enthält die kumulierte Go-Heap-Spitze nach wiederholten Anmeldungen (erfolgreiche Logins, Rate-Limit-Fehlversuche). Für den Normalbetrieb mit einem einzelnen Login bleibt die Spitze kurzzeitig; das Budget `< 200 MB` wird eingehalten. Eine optionale Absenkung der Argon2id-Parameter oder Speicherfreigabe ist als nicht blockierender Backlog-Punkt notiert.

---

## 6. Verbleibende materielle Blocker

**Keine offenen materiellen Code- oder Sicherheitsblocker für den M5-Umfang.** Die lokal qualifizierten Anforderungen sind erfüllt; die frühere Lücke `TD-01` (nur optionaler Bearer-Token, keine Browser-Session) ist geschlossen.

Vor dem ersten NAS-Deployment verbleiben betriebliche Bestätigungen und Host-Prüfungen, die per Auftrag nicht ohne Freigabe durchgeführt werden durften:

1. Bestätigung der Betreiberparameter: DDNS-/HTTPS-Hostname, Loopback-Port, private Pfade für Env-Datei und Owner-Hash-Datei, tatsächliche Reverse-Proxy-Quelladresse für `OPENPORTFOLIO_TRUSTED_PROXIES`, Backup-Zeitplan und Off-NAS-Ziel.
2. Einrichtung der Reverse-Proxy-Regel und des TLS-Zertifikats auf der DS423+ durch den Betreiber (nicht Teil dieses Repos/Commits).
3. LAN-/WAN-Smoke-Tests auf der NAS (HTTPS, HSTS, Cookie-Flags, unauthentifiziert `401`, Login, Logout, Rate-Limit, Persistenz nach Neustart, PWA-Cache) sowie reale RAM-/CPU-/Latenzmessung auf der DS423+.
4. Erstes Deployment ausschließlich mit leerer Datenbank bzw. synthetischem Bestand; **keine produktiven Finanzdaten**, bis eine verschlüsselte Off-NAS-Sicherung vorhanden und ein Restore mit leerem/synthetischem Bestand nachgewiesen ist.

---

## 7. Konkreter NAS-Deployment-Plan (nach ausdrücklicher Freigabe)

Vollständiges Runbook mit Befehlen und Platzhaltern: `docs/operations/nas-deployment.md`.

1. **Parameter bestätigen:** Hostname/TLS, Loopback-Port, private Env-/Hash-Pfade außerhalb Git, Trusted-Proxy-CIDR, Backup-Zeitplan, Off-NAS-Ziel und Datenvolume-Pfade auf lokalem Btrfs/ext4 (niemals SMB/NFS).
2. **Image bauen/verifizieren:** im Checkout mit `OPENPORTFOLIO_VERSION`/`OPENPORTFOLIO_REVISION` bauen, OCI-Labels prüfen, Image-Tag festlegen.
3. **Secrets vorbereiten:** Owner-Passwort über `hash-password` (stdin) erzeugen, Hash-Datei mit Modus `0600` außerhalb Git ablegen, private Env-Datei aus Template erstellen, optional technisches Backup-Token generieren.
4. **Produktionsprofil starten:** `docker-compose.prod.yml` mit `OPENPORTFOLIO_ENV_FILE`, `OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE`, `OPENPORTFOLIO_LOOPBACK_PORT` starten; Healthcheck `/healthz` = ok; Logs auf Startmodus `owner-session` prüfen (keine Secrets).
5. **Reverse Proxy (Betreiber):** bestehende Synology-Reverse-Proxy-Regel auf den Loopback-Port setzen, TLS über vorhandenes DDNS-Setup; keine neue WAN-Portfreigabe; danach `OPENPORTFOLIO_TRUSTED_PROXIES` auf die bestätigte Quelladresse setzen und neu starten.
6. **Smoke-Tests LAN/WAN:** erzwungenes HTTPS, HSTS, `401` ohne Session, Login mit Owner-Passwort, falsches Passwort generisch, Cookie-Flags, CSRF-Schutz, Logout, Sitzungswiderruf, Rate-Limit `429`, PWA-/Service-Worker-Cache ohne private Daten, Container-Neustart-Persistenz; nur leere/synthetische Daten.
7. **Backup einrichten:** tägliche Aufgabe (Container-`wget` mit Backup-Token) anlegen, erstes Bundle erzeugen, `verify-backup` prüfen; verschlüsselte Off-NAS-Kopie außerhalb der NAS nachweisen und einen Restore mit leerem/synthetischem Bestand bestätigen.
8. **Aufnahme in eine bestehende Betriebsverwaltung:** nach Erstbereitstellung den Dienst nach ausdrücklicher Freigabe aufnehmen; Originalbelege, Finanzdaten, DB-Inhalte und Secrets verbleiben auf der NAS.
9. **Erst dann:** reale DS423+-Ressourcen-/Latenzmessung dokumentieren; Freigabe für Produktionsdaten und -importe separat durch den Auftraggeber; M6 anschließend.

Alle Befehle und Platzhalter sind im Runbook beschrieben; keine NAS-spezifischen Werte wurden erfunden oder vorweggenommen.

---

## 8. Nicht blockierende Verbesserungen (Release-Backlog)

Aufgenommen in `docs/release-backlog.md` (Abschnitt „M5-Authentifizierung und NAS-Betrieb“):

- In-Memory-Login-Rate-Limit setzt bei Neustart zurück; optional persistente Sperren/Audit-Log.
- Absolute Sitzungs-TTL ohne gleitende Leerlaufverlängerung; abgelaufene Sitzungen werden nur opportunistisch bereinigt.
- Passwortwechsel via neue Hash-Datei + Neustart; optionales CLI-Kommando für direktes Setzen/Rotieren.
- Backup-Aufbewahrungsrotation, automatische verschlüsselte Off-NAS-Übertragung und Integration in eine bestehende Backup-Lösung.
- Technisches Backup-Token optional als Datei-Secret statt Env-Variable.
- Argon2id-Speicherspitze bei Anmeldungen (`64 MiB` pro Verifikation; Post-Load `141 MiB`, innerhalb Budget); optionale Parameter-/GC-Optimierung.
- Basis-Images nicht per Digest gepinnt; optionales Digest-Pinning.
- HSTS/Proxy-Client-IP hängen von korrekt bestätigter `OPENPORTFOLIO_TRUSTED_PROXIES`-Quelladresse ab (Secure-Cookies immer aktiv).
- Optionaler Theme-Umschalter auf der Login-Seite; weitere Browserläufe und zusätzliche Randfalltests.

---

## 9. Empfehlung und Freigabegate

**Empfehlung: CONDITIONAL-GO für das erste NAS-Deployment mit leerer Datenbank bzw. ausschließlich synthetischem Bestand.**

**Begründung:** Die M5-Implementierung ist lokal vollständig umgesetzt und qualifiziert (alle Go-Tests inkl. M5-Suiten, Linux-Race-Läufe, `go vet`, Frontend-Typecheck/Unit-Tests, Playwright `20/20`, gehärteter Produktions-Docker-Drill inkl. Auth, CSRF, Rotation, Persistenz, Backup-Token-Scope, geplantem Backup und synthetischem Offline-Restore). Es gibt keine offenen materiellen Code-/Sicherheitsblocker. Da die NAS-spezifischen Parameter und Host-Prüfungen (Reverse Proxy/TLS, Loopback-Port, Trusted-Proxy-Quelladresse, private Pfade, Backup-Ziel, reale DS423+-Ressourcen) auftragsgemäß nicht ohne Freigabe geprüft oder geändert werden durften, ist die Empfehlung an folgende **Bedingungen** geknüpft:

1. Ausdrückliche Deployment-Freigabe durch den Auftraggeber.
2. Bestätigung der Betreiberparameter (Abschnitt 7, Schritt 1) und Einrichtung der Reverse-Proxy-Regel/TLS durch den Betreiber ohne neue WAN-Portfreigabe.
3. Erfolgreiche LAN-/WAN-Smoke-Tests nach Abschnitt 7, Schritt 6 mit leerem/synthetischem Ledger.
4. Nachweis einer verschlüsselten Off-NAS-Sicherung und eines Restore-Tests mit leerem/synthetischem Bestand **vor** jedem produktiven Finanzdatenimport.

**Kein NO-GO.** Nach Erfüllung der Bedingungen ist der Weg für den ersten sicheren NAS-Betrieb und anschließend M6 frei. Bis zur ausdrücklichen Freigabe bleibt jedes NAS-Deployment, jede Reverse-Proxy-Änderung und jeder produktive Finanzdatenimport gesperrt.
