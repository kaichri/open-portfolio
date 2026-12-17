# OpenPortfolio · M5-NAS-Deployment

Stand 17.12.2026. **GO für den Betrieb des leeren M5-MVP auf der DS423+.** LAN- und externer HTTPS-Zugriff über den Reverse Proxy sind verifiziert. Für Geräte ohne lokale Namenszuordnung bleibt Zugriff über diesen Namen im lokalen Netz eine MVP-Einschränkung. Split-DNS steht als optionale Verbesserung für v0.2.0 im [Release-Backlog](../release-backlog.md).

Der freigegebene Deployment-Plan wurde mit SHA-256 `9d1f95cabb54f01512fe80d780ff430768306953b52dbfe5af812a6be6dfff57` geprüft. Die gebundenen Prüfsummen von Quellarchiv, NAS-Compose-Profil und Backup-Skript stimmten. Der unabhängige [M5-Review](m5-independent-verification.md) und die [M5.1-Qualifikation](m5.1-remediation-report.md) dokumentieren insbesondere die lokale F-01-Reproduktion über Backup und Offline-Restore.

## Installierter Stand

| Parameter | Beobachteter Stand |
| --- | --- |
| Release | `v0.1.0`, Revision `f3d7e875abd7f5456b2ad31f781d47dde8b2194e` |
| Image | `openportfolio:v0.1.0-f3d7e87` |
| Digest-Art | Lokale Docker-Image-ID des Builds auf der NAS. Die Installation verwendet keinen Registry-Manifest-Digest. |
| Plattform | Synology NAS, DSM 7, Docker 24, Cgroup v1 |
| Projekt | Eigenständiges Compose-Projekt auf lokalem Btrfs |
| Persistenz | `openportfolio_openportfolio_data` unter `/data` und `openportfolio_openportfolio_backups` unter `/backups` |
| Härtung | `10001:10001`, 256 MiB RAM, schreibgeschütztes Root-Dateisystem, `cap_drop: [ALL]`, `no-new-privileges`, 64 MiB `/tmp` als tmpfs, `unless-stopped`, Healthcheck und Logrotation |
| Secret | Private dateibasierte Owner-Hash-Datei mit `10001:10001` und `0600`, schreibgeschützt im Container gemountet. Start B bestätigte Lesbarkeit unter UID 10001. |
| Netz | Interne IPv4-Projektbridge ohne IPv6, Host-Portpublizierung oder regulären Container-Internetzugang |
| HTTPS | Bestehender DSM-Reverse-Proxy über TCP 443 mit dem zugeordneten Wildcard-Zertifikat |
| Trusted Proxy | Ausschließlich die einzelne, auf der Projektbridge gemessene IPv4 als /32. Image-ID und Daten-Mount stimmen nach der Neuerstellung überein. |

Das installierte NAS-Profil und die konkreten Adressen, Pfade und Betreiberparameter sind in der lokalen Betreiberablage dokumentiert. Das Repo-Profil `docker-compose.prod.yml` dient als Referenz. 

## Betriebsabnahme

| Prüfung | Ergebnis |
| --- | --- |
| Backend-Grenze | Health auf dem Host positiv. Direkte TCP-Verbindungen vom LAN zum Hostport und zur über die NAS gerouteten Container-Adresse scheiterten. Die temporäre Route wurde entfernt. Docker-Forwarding-Drops waren wirksam. |
| Proxy | DSM setzt `X-Forwarded-Proto = $scheme` und `X-Forwarded-For = $remote_addr` und erhält Host und Pfad. Die korrelierte Health-Anfrage bestätigte denselben einzelnen Upstream-Peer vor und nach der Aktivierung. |
| LAN HTTPS | Die lokale Namensauflösung führte zur NAS-Adresse. Die normale HTTPS-URL lieferte gültiges TLS, HSTS und Health `200` mit `status=ok` und `syntheticMode=false`. |
| WAN und WLAN | Die reguläre Health-URL war aus einem externen Netz erreichbar. In lokalen Netzen ohne Namensauflösung trat ein Timeout auf; diese MVP-Einschränkung ist akzeptiert. |
| Zugriffsschutz | Geschütztes `/api/v1/accounts` ohne Sitzung `401`. Owner-Login `200`. Das Sitzungscookie hatte `Secure`, `HttpOnly`, `SameSite=Strict`, `Path=/` und Host-Bindung. |
| CSRF und Logout | Logout mit fehlendem oder falschem CSRF-Token jeweils `403`. Mit gültigem Token `204`, der zuvor gültige Cookie anschließend `401`. |
| Neustart und F-01 | Nur OpenPortfolio neu gestartet. Der zuvor aktive Cookie wurde danach mit `401` abgewiesen. Erneuter Owner-Login `200`, abschließender Logout `204`. F-01 über tatsächlichen Offline-Restore ist durch den referenzierten isolierten M5.1-Drill belegt. |
| Persistenz | Derselbe Daten-Volume-Mount nach dem Neustart. Die authentifizierten Konto- und Portfolioabfragen waren davor und danach erfolgreich und leer. Es wurden keine Finanzdatensätze geschrieben. |
| PWA | Authentifizierte Übersicht im Browser geöffnet. Manifest mit `display=standalone` und Service-Worker-Skript über HTTPS ausgeliefert. Im tatsächlich ausgelieferten Workbox-Skript wurden 26 Precache-Einträge geprüft, davon kein privater API-, MCP- oder Health-Pfad. Einzige Runtime-Route ist die Navigation mit entsprechender Denylist. Auth- und Konto-API meldeten `Cache-Control: no-store`. Das CacheStorage-Inventar im laufenden Browser wurde aufgrund der Browser-Werkzeuggrenze nicht ausgelesen. |
| Bestehende Dienste | Die fünf bestehenden Dienstcontainer liefen nach Neustart und Backup weiter. Die drei zentral beobachteten Dienste meldeten dieselben Containeridentitäten, `healthy` und null Neustarts. |

### Ressourcen auf der NAS

| Zeitpunkt | RAM | CPU | Zustand |
| --- | --- | --- | --- |
| Leerlauf vor dem Trusted-Proxy-Schritt | 10,11 MiB von 256 MiB | 0,00 % | `healthy`, kein OOM |
| Nach Owner-Login, CSRF-/Logout-Smoke und Neustart | 70,43 MiB von 256 MiB | 0,00 % | `healthy`, kein OOM |

Beide Werte sind `docker stats --no-stream`-Stichproben auf der DS423+. Für den Neustart wurde zusätzlich der neue Startzeitpunkt `2026-12-17T07:34:33.277346382Z` erfasst. Ein festes CPU-Limit gehört nicht zum NAS-Profil.

### Sicherung und Bereinigung

- Die DSM-Backup-Aufgabe läuft täglich zur konfigurierten Zeit unter der dafür vorgesehenen Betreiberidentität. Die Winter- und Sommerzeit-Offsets der DSM-Zeitzone wurden abgeglichen.
- Der erste Lauf am 17.12.2026 endete mit Exitcode `0` und meldete **Backup verifiziert**. Die Prüfung umfasst die Integrität des SQLite-Bundles und seiner Fremdschlüssel mit dem vorgesehenen Verify-Ablauf. Die Bundle-ID ist in der Betreiberablage festgehalten.
- Aufbewahrung umfasst sieben verifizierte Tagesstände plus den letzten qualifizierten Stand. Der Betreiber rotiert erst nach verifizierter verschlüsselter Off-NAS-Kopie. Aktuell ist ein verifizierter NAS-Stand aus dem Erstlauf belegt.
- Temporäre Einrichtungsaufgaben und Upload-Kopien wurden nach ausdrücklicher Freigabe entfernt. Die Backup-Aufgabe blieb aktiv. Die Installations- und Sicherungsvolumes werden weiterverwendet.

## Update, Rückweg und Import-Freigabe

1. Vor Updates das aktuelle qualifizierte Image mit Revision und Image-ID behalten und ein vollständiges verifiziertes Backup herstellen. Die neue Revision und den konkreten Eingriff separat freigeben lassen. Das eigenständige Compose-Projekt nutzt bei Start und Wartung dieselben freigegebenen Compose-Parameter aus der Betreiberablage.
2. Nach einem Update Health, Authentifizierung, verifizierbares Backup und die Zugriffsgrenze für den Backend-Port prüfen. Bei einem Fehler Status und Backup-Bestand lesend erfassen und den nächsten Eingriff separat freigeben lassen.
3. Der Erststart-Rückweg beschränkt sich auf die OpenPortfolio-Reverse-Proxy-Regel, die OpenPortfolio-Backup-Aufgabe und `compose stop openportfolio`. Image und beide Volumes bleiben erhalten. Für einen späteren Versionsrückweg das letzte qualifizierte F-01-kompatible Image und bei Schema-Inkompatibilität das verifizierte Vorab-Bundle verwenden. Restore ausschließlich offline mit dem bestehenden Installations-Lock. [Runbook für Restore, Prüfung und Wartung](../operations/nas-deployment.md)

**Vor dem ersten Import echter Finanzdaten muss der Betreiber eine verschlüsselte Kopie außerhalb der NAS sichern und einen erfolgreichen Offline-Restore daraus in eine separate Instanz nachweisen.** Das erste lokale verifizierte Bundle erfüllt den NAS-Sicherungsnachweis. Der Restore aus der verschlüsselten Off-NAS-Kopie ist noch offen. Die M6-Umsetzung erfordert einen neuen Startauftrag.
