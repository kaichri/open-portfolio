# OpenPortfolio · Betrieb

## Betrieb und Veröffentlichung

OpenPortfolio läuft eigenständig als Docker-Container. Deployment, Reverse Proxy, TLS, Backup und Restore
sind in [docs/operations/nas-deployment.md](docs/operations/nas-deployment.md) beschrieben.
Zugangsdaten, SSH-Schlüssel, Hostschlüssel und Betreiberparameter bleiben ausschließlich außerhalb des
Repositories. Produktive Änderungen und echte Finanzdatenimporte erfordern eine ausdrückliche Freigabe.
Die lokalen Docker-Prüfungen sind Entwicklungstests.

## OpenPortfolio Produktionsprofil (M5, MVP v0.1.0)

Das eigenständige Produktionsprofil liegt in `docker-compose.prod.yml`; die konkrete
Deployment-, Reverse-Proxy-, Backup-, Update-/Rollback- und Smoke-Test-Anleitung mit den noch
zu bestätigenden Betreiberparametern steht in [docs/operations/nas-deployment.md](docs/operations/nas-deployment.md).

Kurzüberblick:

- Browser-Anmeldung als einziger Owner (`owner`) mit Argon2id-Passwort-Hash (Secret-Datei außerhalb
  Git, Compose-Secret), serverseitigen Sessions (`HttpOnly`, `Secure`, `SameSite=Strict`,
  `__Host-`-Cookie), CSRF-Schutz, Sitzungsrotation, Logout, Rate-Limit und generischen Fehlern.
- Produktionsstart ist fail-closed ohne gültigen Owner-Hash; `OPENPORTFOLIO_SEED_SYNTHETIC=true`,
  `OPENPORTFOLIO_COOKIE_SECURE=false` und zu kurze technische Tokens werden in Produktion abgelehnt.
- `OPENPORTFOLIO_AUTH_TOKEN` ist in Produktion ausschließlich für `/api/v1/admin/backups*` zulässig
  (tägliche Sicherung über die Aufgabenplanung) und hat keinen Zugriff auf Finanz-APIs.
- Ein Container (UID/GID `10001`, `read_only`, `cap_drop: [ALL]`, `no-new-privileges`), Loopback-only-
  Port `127.0.0.1:<OPENPORTFOLIO_LOOPBACK_PORT>`, Synology Reverse Proxy mit bestehendem
  DDNS/TLS-Hostnamen, keine zusätzlichen WAN-Portfreigaben, Volume `/data` und separates
  Backup-Volume `/backups`.
- Erste NAS-Inbetriebnahme ausschließlich mit leerem Ledger/synthetischen Daten; vor produktivem
  Finanzdatenimport ist eine verschlüsselte Off-NAS-Sicherung und ein getesteter Restore Pflicht.
  Das tatsächliche Deployment erfolgt erst nach ausdrücklicher Betreiberfreigabe.
