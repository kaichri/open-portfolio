# OpenPortfolio · M5 Public Release Readiness

**Datum:** 2026-12-17  
**Gegenstand:** Vorbereitung der öffentlichen GitHub-Veröffentlichung von OpenPortfolio  
**Zielrepository:** `https://github.com/kaichri/open-portfolio` (Sichtbarkeit PUBLIC)  
**Geprüfter Ausgangsstand:** Branch `main`, 38 Commits (37 Entwicklungscommits bis `3a5be8a` plus Dokumentationscommit), 7 annotierte Tags  
**Status:** Freigabe am 2026-12-17 erteilt; Historienbereinigung in separater Publikationskopie ausgeführt; Veröffentlichung gemäß Freigabe  
**Empfehlung:** **CONDITIONAL-GO** (Bedingungen in Abschnitt 10; mit der Freigabe vom 2026-12-17 erfüllt)

> **Hinweis zum Redaktionsstand:** Dieser Bericht beschreibt die Prüfung vor der Freigabe. Das finale
> Commit- und Tag-Mapping (Original → bereinigt) wird ausschließlich in der privaten Betreiberablage geführt
> und ist nicht Bestandteil dieses Berichts oder des öffentlichen Repositorys.

> Dieser Bericht ist selbst für eine spätere öffentliche Veröffentlichung formuliert. Vertrauliche
> Detailbefunde (konkrete personenbezogene Werte, lokale Pfade, vollständige Ersetzungsregeln) wurden
> ausschließlich in der lokalen Betreiberablage außerhalb des Repositories abgelegt und werden hier nicht
> wiedergegeben.

---

## 1. Ergebnis in Kürze

- **Keine echten Secrets** in der gesamten Historie oder im Arbeitsbaum. Gitleaks meldete zwei Treffer; beide
  sind synthetische Testwerte in `Idempotency-Key`-Headern und als False Positives bestätigt. Keine
  Zugangsdaten, Schlüssel, Cookies, Kontoauszüge, Depotbestände, Datenbanken, Backups oder Screenshots.
- **Personenbezogene Daten in der Git-Historie:** 36 der 38 Commits (alle Entwicklungscommits außer `3a5be8a`)
  und 6 von 7 Tag-Objekten trugen eine persönliche E-Mail-Adresse des Maintainers in den Metadaten. Der
  Dokumentationscommit und `m5-complete` verwenden die GitHub-noreply-Adresse. Der konkrete Wert ist nicht Teil
  dieses Berichts und wurde in der Publikationskopie durch die GitHub-noreply-Adresse ersetzt.
- **Vertrauliche Betreiberinformationen** (private NAS-Konfiguration, Co-hosted-Dienste, interne Ports,
  Host-Versionen, Backup-Zeit, lokale Verifikationspfade, interne Verwaltungs-CLI) waren in mehreren
  Dokumenten und historischen Fassungen enthalten. Die Arbeitskopie wurde bereinigt; die
  Historienbereinigung wurde mit Freigabe vom 2026-12-17 in einer separaten Publikationskopie ausgeführt.
- **Keine Projektlizenz war vorhanden.** Mit der Veröffentlichungsfreigabe vom 2026-12-17 wurde die MIT-Lizenz
  bestätigt (`LICENSE`, Copyright `OpenPortfolio contributors`). Drittanbieterhinweise in
  `THIRD-PARTY-NOTICES.md` dokumentiert; Poppler (`pdftotext`) ist GPL-2.0-or-later und wird als separates
  Programm (nicht gelinkt) im Container mitgeführt.
- **GitHub:** `gh` ist als `kaichri` authentifiziert (Scopes `gist`, `read:org`, `repo`, `workflow`). Zum
  Prüfzeitpunkt existierte das Zielrepository nicht (HTTP 404) und kein Remote war konfiguriert. Mit der
  Freigabe vom 2026-12-17 wurde das Repository erstellt und veröffentlicht.
- **Historienbereinigung war erforderlich**, damit persönliche E-Mail und Betreiberdetails nicht in die
  öffentliche Historie gelangen. Trockenlauf und anschließende Bereinigung in einer separaten
  Publikationskopie mit `git-filter-repo` erhalten alle 38 Commits und 7 Tags; das Original wurde nicht
  verändert.
- **README, SECURITY.md, LICENSE und THIRD-PARTY-NOTICES.md** wurden neu erstellt; die öffentlichen Dokumente
  wurden gezielt bereinigt und die MCP-/Parqet-Aussagen auf den tatsächlichen Stand (M6 geplant, nicht
  implementiert; Parqet-Format unverifiziert) korrigiert.
- **Keine neuen Code-Änderungen.** Verifikation daher kompakt: Go-Build und `go vet`, Binary-Smoke, Frontend-
  Typecheck, 9/9 Unit-Tests, PWA-Build, Compose-Konfigurationsprüfung, Markdown-Linkprüfung (423 Links, 0
  defekt). Docker-Daemon war nicht erreichbar; kein neuer Container-Build in diesem Lauf.

---

## 2. Geprüfter Git-Stand und Historie

### 2.1 Ausgangsstand

| Merkmal | Wert |
| --- | --- |
| Branch | `main` |
| HEAD | 38 Commits (37 bis `3a5be8a` plus Dokumentationscommit); finale öffentliche Hashes siehe Abschlussbericht |
| Commits | 38, linear (keine Merges) |
| Tags | 7 annotierte Tags: `phase-1.5-complete`, `m1-complete`, `m2a-complete`, `m2-complete`, `m3-complete`, `m4-complete`, `m5-complete` |
| Tag-Ziele | Alle Tags sind Ancestors von `main` |
| Installierte NAS-Revision | `f3d7e87` (Original-Hash; M5.1-Fix, direkter Vorgänger von `3a5be8a`; Zuordnung zur öffentlichen Historie nur in der privaten Betreiberablage) |
| Arbeitsbaum | sauber |
| Remotes | keine |
| Getrackte Dateien | 220; über die Historie 221 Pfade |
| Größte getrackte Datei | `frontend/package-lock.json`, ca. 282 KB |

### 2.2 Geprüfter Historienumfang

- **38 Commits**: 37 Entwicklungscommits von `923dd2f` bis `3a5be8a` plus Dokumentationscommit,
  einschließlich aller Dateiversionen, Commit-Nachrichten und Tag-Objekte/Tag-Nachrichten.
- **Keine** vorher entfernten sensiblen Dateien. Einzige historisch entfernte Datei ist
  `frontend/tsconfig.tsbuildinfo` (Build-Artefakt, 554/535 Bytes, nur relative Pfade und TypeScript-Version;
  keine sensiblen Daten).
- **Keine** Datenbanken, Backups, Belege, PDFs, Screenshots, Binaries oder `.exe`-Dateien in der Historie.
  Fünf SVGs: vier abstrakte Wireframes unter `docs/references/parqet/` und `frontend/public/icon.svg`.
- **Nicht** Teil der vorgesehenen öffentlichen Historie, aber lokal im `.git` vorhanden:
  `refs/codex/turn-diffs/checkpoints/...` (zwei Tree-Refs), zwei unreachable Commits (`5f8127e`, `ca87020`),
  ein unreachable alter Tag (`56fbb2f`) und vier unreachable Blobs. Ein normaler Push von `main` und Tags
  überträgt diese nicht. **Kein `--mirror`-Push**; die Publikationskopie wird ohne diese Refs erstellt.
- Lokale, ignorierte Artefakte (nicht getrackt): `data/` (lokale EXEs und SQLite/WAL/SHM), `frontend/node_modules/`,
  `web/dist/`, `frontend/test-results/`, `frontend/debug.log`, `frontend/tsconfig.tsbuildinfo`.

### 2.3 Bewertung der Git-Konfiguration

- `user.name=Christian Kainz`, `user.email` = persönliche Adresse (nicht in diesem Bericht), global gesetzt.
- `credential.helper=manager`; für `github.com` ist der GitHub-CLI-Credential-Helper konfiguriert.
- `core.autocrlf=true`; `.gitattributes` erzwingt LF für Text und CRLF für PowerShell-Skripte.
- Der neue Dokumentationscommit verwendet die GitHub-noreply-Identität, damit nicht weitere persönliche
  Metadaten hinzukommen.

---

## 3. Tatsächlich verwendete Werkzeuge und Prüfungen

Alle Prüfungen liefen lokal. Es wurden keine Repository-Inhalte an externe Scanner, Cloud-Dienste oder andere
LLM-Provider übertragen.

| Werkzeug / Prüfung | Umfang | Ergebnis |
| --- | --- | --- |
| **gitleaks 8.30.1** (GitHub-Release, lokal) | `gitleaks git --log-opts=--all` über alle 38 Commits und `gitleaks dir` über den Arbeitsbaum | 2 Treffer, beide False Positives (Abschnitt 4.2) |
| Gezielte Regex-Scans über Historie/Arbeitsbaum | E-Mails, IPs, lokale Pfade, Tokens/Keys, Private-Key-Marker, SQLite/Backups/Binaries, Betreiber-/Infrastrukturmerkmale | Keine echten Secrets; PII/Infrastrukturdetails gefunden und klassifiziert |
| Manuelle Sichtprüfung | Trefferstellen, M5-/M4.3-Berichte, Templates, Skripte, Parqet-Referenzen, Lizenz-/Favicon-Assets | Bestätigt; keine proprietären Parqet-Assets |
| **git-filter-repo** (`83f33ab098f0`, lokal) | Trockenlauf in temporärer Kopie und Historienbereinigung in der separaten Publikationskopie | 38 Commits und 7 Tags erhalten; Metadaten, Betreiberdetails und privates Mapping redigiert |
| `git fsck --full --unreachable`, `git rev-list`, `git for-each-ref` | Git-Integrität, Ref-Umfang, Tag-Ziele, unreachable Objekte | Konsistent; unreachable/codex-Refs dokumentiert |
| Lizenzinventur | `go.mod`/`go.sum` + Go-Modulcache; `frontend/package.json`, `package-lock.json`, `node_modules`; `Dockerfile`; Fonts/SVGs | Inventar erstellt; Hinweise dokumentiert (Abschnitt 6) |
| `go build`, `go vet` | `./cmd/openportfolio`, gesamtes Modul | Exit 0 (Workspace-lokaler GOCACHE; nur Modulstat-Cache-Warnung) |
| Binary-Smoke | `OPENPORTFOLIO_ENV=development`, temporäres Datenverzeichnis | `/healthz` 200 (`status=ok`, `milestone=M5`), `/` 200, `/api/v1/summary` 200; Fail-closed in Produktion ohne Owner-Hash Exit 1 |
| Frontend | `tsc --noEmit -p tsconfig.json`, `npm test`, `npm run build` | Typecheck 0; Unit-Tests 9/9; PWA-Build erfolgreich (26 Precache-Einträge, 1496,79 KiB) |
| Compose | `docker compose config --quiet` für lokales und Produktionsprofil mit privaten Test-Env-Dateien | Exit 0 für beide |
| Markdown-Linkprüfung | 62 Markdown-Dateien, relative Links | 423 Links geprüft, 0 defekt |
| Docker-Build/Container-Smoke | Docker Engine | **Nicht ausgeführt:** Docker-Daemon im Lauf nicht erreichbar (`npipe ... dockerDesktopLinuxEngine` fehlt). Keine Codeänderung; vorhandene M5-/M4-Qualifikationsnachweise bleiben gültig. |
| Vollständige Go-/Race-/Playwright-/Fresh-Checkout-/NAS-Suite | – | **Bewusst nicht wiederholt:** keine Codeänderungen, nur Dokumentation/Konfiguration; bestehende Nachweise unverändert. |

---

## 4. Secret- und Datenschutzbefunde

### 4.1 Kategorien und Anzahl

| Kategorie | Befund | Bewertung |
| --- | --- | --- |
| Echte Secrets (API-Keys, Tokens, Cookies, OAuth, Private Keys, Zugangsdaten) | **0** | Keine Rotation erforderlich |
| Private Schlüssel | 0 echte; 1 synthetischer Teststring `-----BEGIN PRIVATE KEY-----\nabc...` in einem Backup-Manifest-Test | Synthetischer Testinhalt |
| Persönliche E-Mail in Commit-/Tag-Metadaten | 36 Commits + 6 Tag-Objekte (Autor/Committer/Tagger); `3a5be8a`/`m5-complete` bereits noreply | Personenbezug; in der Publikationskopie durch GitHub-noreply ersetzt |
| Lokale Verifikationspfade | In mehreren Review-Berichten (historisch und teils aktuell) | In Arbeits- und Publikationskopie bereinigt; Historienregeln im Trockenlauf validiert |
| Betreiber-/NAS-Infrastrukturdetails | Private NAS-Konfiguration, Co-hosted-Dienste, interne Ports, Host-/Kernel-/Container-Versionen, Backup-Zeit, Hosts-/Netz-/Browserdetails, interne Verwaltungs-CLI in mehreren Dokumenten | In Arbeits- und Publikationskopie bereinigt; Historienregeln im Trockenlauf validiert |
| Private IPs / Hostnamen / DDNS-Adressen | **0**; nur `127.0.0.1`, RFC-5737-Testnetze und private Test-CIDRs in Fixtures | Harmlose technische Beispiele |
| Reale Finanzdaten / Depotbestände / Belege / Kontoauszüge | **0** | Alle Fixtures synthetisch |
| SQLite-Datenbanken / Backups / Screenshots | **0** in Historie und Arbeitsbaum | Lokale, ignorierte Entwicklungsartefakte nicht getrackt |
| Test-Credentials (Argon2id-Hashes, Test-Passphrasen, `Idempotency-Key`-Werte) | Mehrere, klar als synthetisch gekennzeichnet | Synthetische Testdaten, keine echten Zugangsdaten |
| Proprietäre Parqet-Assets | 0; vier eigene abstrakte Wireframes, keine Screenshots/Logos/Quelltexte | Unbedenklich; Trademark-Hinweis ergänzt |

### 4.2 False Positives im Detail

1. `cmd/openportfolio/session_startup_test.go:247` (Commit `f3d7e87`): synthetischer
   `Idempotency-Key`-Testwert in einem Test-Header.
2. `scripts/verify-docker-m5.ps1:246` (Commit `d8d9b0a`): synthetischer `Idempotency-Key`-Testwert im
   Verifikationsskript.
3. Die in der Historie gefundenen IP-Adressen sind `127.0.0.1`, RFC-5737-Dokumentationsnetze und private
   Test-CIDRs. `6.18.33.2` ist eine WSL2-Kernelversion, keine IP.
4. Synthetische Test-Hashes/Passphrasen in Tests und Verifikationsskripten sind absichtlich enthalten und
   nicht mit realen Zugangsdaten verbunden.
5. Autoren-Metadaten von Drittanbieterpaketen in `frontend/package-lock.json` sind keine Betreiberadressen.

### 4.3 Durchgeführte Bereinigung in der Arbeitskopie

Die zulässigen Dokumentationsänderungen wurden in einem separaten lokalen Commit auf `main` nach `3a5be8a`
gesichert. Im Originalrepository bleibt `m5-complete` unverändert auf `3a5be8a`; in der bereinigten
Publikationskopie verweist der Tag auf den bereinigten M5-Abschlusscommit (Mapping nur in der privaten
Betreiberablage).

- **Neu:** `README.md`, `SECURITY.md`, `LICENSE`, `THIRD-PARTY-NOTICES.md`, dieser Bericht.
- **Bereinigt:** `AGENTS.md`, `DEPLOYMENT.md`, `HANDOFF.md`, `docs/roadmap.md`, `docs/release-backlog.md`,
  `docs/operations/nas-deployment.md`, `docs/architecture/api-requirements.md`,
  `docs/analysis/feature-inventory.md`, `docs/contracts/m0-open-integration-proofs.md`,
  `docs/contracts/m2b-market-monitor-evaluation.md`, `docs/contracts/m4-credit-and-stress-contracts.md`,
  `docs/adr/ADR-0001`, `docs/adr/ADR-0006`, `docker-compose.yml`, `docker-compose.prod.yml` sowie
  die betroffenen Review-Berichte.
- **Korrigiert:** MCP-Aussagen sind durchgängig als **M6, geplant, noch nicht implementiert** gekennzeichnet;
  keine Ankündigung einer nativen MCP-Schnittstelle; Parqet-Migration ausdrücklich als unverifiziert markiert.
- **Gehärtet:** `.gitignore` und `.dockerignore` schließen lokale Daten, Backups, `.env*`, `private/`,
  `secrets/`, Schlüsseldateien und Build-/Testartefakte aus.
- **Unverändert:** Anwendungscode, Tests, Migrationen, Skriptlogik, `m5-complete`-Tag und die lokale Historie.

### 4.4 Bewusst belassene technische Referenzen

- `Synology DS423+` als Referenz-/Kompatibilitätshardware.
- Produktnamen `Tailscale`/`Tailnet`, `CK MCP`, `Worker MCP`, `OpenClaw` in Architektur-, Planungs- und
  historischen Review-Kontexten (ohne Zugangsdaten, Hostnamen oder interne Ports).
- Generische Beispiele wie `127.0.0.1`, RFC-5737-IPs, `C:\...`, `\\localhost\C$`.
- Synthetische Finanzdaten und Test-Fixtures.

Diese Referenzen enthalten keine Betreiberidentifikation und keine Zugangsdaten.

---

## 5. Notwendigkeit der Historienbereinigung und konkreter Plan

### 5.1 Notwendigkeit

**Ja.** Vor der Bereinigung enthielt die Historie:

1. die persönliche E-Mail-Adresse in 36 Commit-Metadaten und 6 Tag-Objekten,
2. Betreiber-/Infrastrukturdetails in älteren Fassungen von `AGENTS.md`, `DEPLOYMENT.md`, `HANDOFF.md`,
   `docs/roadmap.md`, `docs/release-backlog.md`, `docs/operations/nas-deployment.md`, `docs/adr/*`,
   `docs/contracts/*` und den M4.3-/M5-Review-Berichten (u. a. lokale Windows-Pfade,
   Co-hosted-Dienste, interne Ports, Host-/Image-Details, Backup-Zeit, Netz-/Browserdetails, interne
   Verwaltungs-CLI).

Ein unveränderter Push hätte diese Daten dauerhaft öffentlich gemacht. Das Originalrepository blieb
unverändert; die Bereinigung erfolgte in einer separaten lokalen Publikationskopie.

### 5.2 Vorgesehene Strategie

1. **Original unverändert lassen:** kein `git filter-repo`, kein `rebase`, kein Tag-Move, kein Force-Push im
   ursprünglichen lokalen Repository.
2. **Separate Publikationskopie** aus dem Original erzeugen (frischer Klon ohne `refs/codex` und ohne
   unreachable Objekte; alternativ Kopie und anschließendes Entfernen der Codex-Refs). Nur `main` und die
   sieben Meilenstein-Tags werden veröffentlicht; **kein `--mirror`**.
3. **Metadaten:** `git-filter-repo --mailmap` ersetzt die persönliche Adresse in Author, Committer und Tagger
   durch `Christian Kainz <15179101+kaichri@users.noreply.github.com>`. Name, Commit-Nachrichten, Daten und
   Tag-Nachrichten bleiben erhalten.
4. **Inhalte:** `git-filter-repo --replace-text` mit einem privaten Regelwerk redigiert historische
   Betreiberdetails (lokale Pfade, Co-hosted-Dienste, Host-/Image-Details, Backup-Zeit, Hosts-/Netz-/
   Browserdetails, interne Verwaltungs-CLI) in allen Blobs. Die Regeln liegen außerhalb des öffentlichen
   Repositories.
5. **Dokumentationscommit:** Der sanitiserte Dokumentationsstand ist als 38. Commit Teil der bereinigten
   Historie.
6. **Nachkontrolle:** erneuter Gitleaks-Lauf, PII-/Operator-Scan, `git fsck`, Vergleich der Commit-Anzahl (38),
   Tag-Ziele und Tag-Nachrichten, Markdown-Linkprüfung. Erst danach Push.
7. **Zuordnung dokumentieren:** Das finale Mapping Original → bereinigt wird ausschließlich in der privaten
   Betreiberablage geführt; es ist nicht Bestandteil dieses Berichts oder des öffentlichen Repositorys.

### 5.3 Validierter Trockenlauf und durchgeführte Bereinigung

Der Plan wurde zunächst in einer temporären Kopie getestet und anschließend in der separaten
Publikationskopie ausgeführt. Ergebnis: 38 Commits, 7 annotierte Tags, unveränderte Tag-Nachrichten,
durchgehend GitHub-noreply in Author/Committer/Tagger; gitleaks danach nur die bekannten zwei False
Positives; keine der Ziel-Betreibermerkmale mehr im Baum. Das Originalrepository blieb unverändert.

Die vollständige Zuordnung Original → bereinigt (Commits, Tag-Objekte und installierte Originalrevision) wird
ausschließlich in der privaten Betreiberablage geführt und ist nicht Bestandteil dieses Berichts oder des
öffentlichen Repositorys. Der finale öffentliche Commit-Hash und die sieben veröffentlichten Tags werden im
Abschlussbericht festgehalten.

**Hinweis zur installierten Revision:** Die NAS betreibt unverändert die Originalrevision. Im öffentlichen
Repository existiert der Original-Hash nach der Bereinigung nicht mehr; die Zuordnung zur öffentlichen
Historie ist ausschließlich in der privaten Betreiberablage dokumentiert. Die Tag-Nachricht von
`m5-complete` nennt weiterhin die installierte Originalrevision; sie bleibt aus Gründen der Authentizität
unverändert. Das Originalrepository behält alle Original-Hashes und -Tags.

---

## 6. Lizenzstatus

### 6.1 Projektlizenz

- Vor diesem Auftrag existierte **keine** Projektlizenz.
- Mit der Veröffentlichungsfreigabe vom 2026-12-17 wurde **MIT** für den eigenen Quellcode bestätigt:
  `LICENSE`, Copyright `(c) 2026 OpenPortfolio contributors`.
- Die MIT-Lizenz des eigenen Quellcodes ersetzt nicht die Lizenzen der mitgelieferten Komponenten; die
  Abgrenzung ist in `LICENSE`, `THIRD-PARTY-NOTICES.md` und im README-Abschnitt „License“ dokumentiert.

### 6.2 Drittanbieter (Auszug; vollständig in `THIRD-PARTY-NOTICES.md`)

| Komponente | Lizenz | Hinweis |
| --- | --- | --- |
| Go: `cockroachdb/apd/v3` | Apache-2.0 | Exakte Dezimalarithmetik |
| Go: `google/uuid`, `golang.org/x/crypto`, `golang.org/x/sys`, `modernc.org/sqlite` (+ `libc`, `mathutil`, `memory`), `bigfft` | BSD-3-Clause | SQLite selbst Public Domain; sqlite-vec MIT |
| Go: `go-humanize`, `go-isatty`, `go-strftime` | MIT | Indirekte Abhängigkeiten |
| Frontend: React, TanStack, Radix, Motion, clsx, tailwind-merge, Workbox, Tailwind | MIT | Gebündelt |
| Apache ECharts (+ zrender) | Apache-2.0 (zrender BSD-3) | NOTICE übernommen |
| Lucide React | ISC | Icons |
| `class-variance-authority` | Apache-2.0 | UI-Varianten |
| Instrument Sans, JetBrains Mono | SIL OFL 1.1 | Selbst gehostete Fonts |
| Playwright, TypeScript | Apache-2.0 | Nur Build/Test |
| axe-core (`@axe-core/playwright`) | MPL-2.0 | Nur Test |
| Alpine 3.21 Runtime | diverse | Paketmetadaten im Image |
| `poppler-utils` (`pdftotext`) | GPL-2.0-or-later | Separates Binary, kein Linking; Quellcode-/Lizenzpflichten bei Image-Veröffentlichung |
| `tzdata`, `ca-certificates` | Public Domain/IANA bzw. MPL-2.0 | Runtime |

### 6.3 Bewertung

- Keine GPL-/AGPL-/LGPL-Komponente ist in das OpenPortfolio-Binary gelinkt. Poppler wird als externes
  Programm mit `CGO_ENABLED=0` aufgerufen; die GPL-Pflichten betreffen ausschließlich das Poppler-Binary in
  einem veröffentlichten Image. Das Projekt veröffentlicht keine Container-Images; bei späterer
  Image-Veröffentlichung sind Quellcodeangebot und Lizenzerhalt für Poppler sicherzustellen.
- Keine proprietären Parqet-Quelltexte, Logos, Screenshots oder sonstigen nicht freigegebenen Assets
  gefunden. Die vier SVGs sind eigene abstrakte Wireframes; „Parqet“ ist als Marke des jeweiligen Inhabers
  gekennzeichnet, eine Verbindung wird nicht behauptet.
- **Kein Lizenzkonflikt** identifiziert. Offene Punkte: endgültige Lizenzwahl/Copyright-Zeile; bei späterer
  Image-Veröffentlichung Poppler-GPL-Pflichten; Base-Images nicht per Digest gepinnt (Backlog).
- Einschränkung: Inventar anhand von Lockdateien, Modulcache und `node_modules`-Metadaten; keine
  anwaltliche Prüfung; Alpine-Paketmetadaten im Image konnten ohne Docker-Daemon nicht eingesehen werden.

---

## 7. README- und Dokumentationsstatus

### 7.1 Neu erstellt

- **`README.md`** (englisch): Positionierung, tatsächlicher Funktionsumfang, Architektur, Quickstart,
  Voraussetzungen, lokale Entwicklung, Docker-Build, sichere Produktionskonfiguration, persistente Daten,
  Backup/Restore, Sicherheitsmodell, unterstützte Importe, bekannte Einschränkungen, Roadmap, Entwicklung,
  Dokumentationsindex, Lizenz und Disclaimer. Implementiert/getestet vs. geplant ist explizit getrennt.
- **`SECURITY.md`**: unterstützte Versionen, private Meldewege (GitHub Security Advisories, keine persönliche
  E-Mail), Scope, Erwartungen, sichere Deployment-Anforderungen, Umgang mit Secrets.
- **`LICENSE`**: MIT-Lizenz, mit der Veröffentlichungsfreigabe bestätigt (siehe Abschnitt 6).
- **`THIRD-PARTY-NOTICES.md`**: Komponenten, Lizenzen, Copyright-Hinweise, Poppler-/GPL-Hinweis,
  Parqet-/Asset-Hinweis, Lizenztext-Verweise.
- **`docs/reviews/m5-public-release-readiness.md`**: dieser Bericht.

### 7.2 Korrigierte Aussagen

- Keine native MCP-Schnittstelle für OpenPortfolio angekündigt; `/mcp` und CK-MCP-Adapter sind M6 und **nicht
  implementiert**. Die REST-Verträge bleiben als Vorbereitung dokumentiert.
- Keine vollständige Parqet-Kompatibilität behauptet; das reale Exportformat ist unverifiziert, nur der
  synthetische Beispieladapter existiert.
- Flatex-PDF-Adapter nur für synthetische Layouts belegt; reale Layouts unverifiziert.
- Coinbase-Live-Modus als gesperrt/unverifiziert dokumentiert; CSV-Fallback verfügbar.
- Keine automatische Marktdatenquelle impliziert; Kurse/FX werden lokal gepflegt.
- Betreiberinformationen aus den öffentlichen Dokumenten entfernt; technische Ergebnisse, Benchmarks und
  Review-Nachweise weitgehend erhalten (sprachlich bereinigt).
- Die technischen Dokumente sind überwiegend deutsch; README und die neuen öffentlichen Metadaten sind
  englisch. Das ist im README vermerkt.

### 7.3 Link- und Konsistenzprüfung

- 423 relative Markdown-Links in 62 Dateien geprüft; **0 defekt**.
- README verweist auf vorhandene Dokumente; MCP-/Parqet-Aussagen konsistent mit dem Code.
- Die `.dockerignore`-Härtung verhindert, dass `.env*`, `private/`, `secrets/`, Schlüssel, Datenbanken,
  Backups oder Testartefakte in den Build-Kontext gelangen.

---

## 8. GitHub-Authentifizierung und Repository-Verfügbarkeit

| Prüfung | Ergebnis |
| --- | --- |
| GitHub CLI | `gh` installiert; eingeloggt als `kaichri` (Keyring) |
| Token-Scopes | `gist`, `read:org`, `repo`, `workflow` |
| Umgebungs-Token | `GITHUB_TOKEN`/`GH_TOKEN` nicht gesetzt |
| Zielrepository | Zum Prüfzeitpunkt `kaichri/open-portfolio` nicht vorhanden (`gh api` → HTTP 404); mit Freigabe vom 2026-12-17 erstellt und veröffentlicht |
| Remote | Zum Prüfzeitpunkt kein Remote; in der Publikationskopie `origin` = `https://github.com/kaichri/open-portfolio.git` |
| Erstellung | Mit Scope `repo` freigegeben und ausgeführt |

### Vorbereitete Repository-Metadaten

- **Beschreibung (freigegeben):** „Lightweight, self-hosted portfolio tracker with portfolio analytics and
  securities-backed lending.“ Im README ist klargestellt, dass AI-/MCP-Integration erst für M6 geplant und
  nicht implementiert ist.
- **Topics (freigegeben):** `portfolio-tracker`, `self-hosted`, `golang`, `sqlite`, `react`, `typescript`,
  `docker`, `finance`, `portfolio-management`, `investment-tracker`, `pwa`.
- **Einstellungen nach Erstellung:** Sichtbarkeit PUBLIC; keine automatische Initialisierung mit README,
  LICENSE oder `.gitignore`; Default-Branch `main`; Private Vulnerability Reporting, Secret Scanning +
  Push Protection, Dependabot-Alerts und Branch Protection für `main` aktivieren.

---

## 9. Verbleibende Risiken und offene Punkte

| Risiko / offener Punkt | Auswirkung | Umgang |
| --- | --- | --- |
| Unveränderter Push hätte PII/Infrastrukturdetails veröffentlicht | Personenbezug und private Infrastruktur öffentlich | Historienbereinigung vor Push ausgeführt; Plan in Abschnitt 5 |
| Bereinigte Hashes weichen von Original ab | Installierte Originalrevision und Tag-Objekte nicht mehr identisch | Finales Mapping nur in privater Betreiberablage; Originalrepository erhalten; NAS nicht angefasst |
| `refs/codex`/unreachable Objekte im lokalen `.git` | Bei `--mirror` oder Kopie des `.git` versehentliche Veröffentlichung | Frische Publikationskopie, nur `main` + Tags, kein `--mirror` |
| Persönliche E-Mail in Originalrepo | Nur lokal; nicht veröffentlicht | Original unverändert; Bereinigung nur in Publikationskopie |
| Lizenzwahl/Copyright | Mit Freigabe vom 2026-12-17 bestätigt (MIT, `OpenPortfolio contributors`) | Abgrenzung zu Drittanbieterlizenzen in `THIRD-PARTY-NOTICES.md` dokumentiert |
| Poppler (GPL) im Image | Pflichten bei Image-Veröffentlichung | Keine Images veröffentlichen; Hinweis in `THIRD-PARTY-NOTICES.md` |
| Reale Datenformate unverifiziert | Funktionale Erwartung an Flatex/Coinbase/Parqet | Im README und in den offenen Nachweisen dokumentiert |
| Kein neuer Docker-Build in diesem Lauf | Docker-Daemon nicht erreichbar | Compose-Konfiguration validiert; vorhandene M5-/M4-Nachweise; bei Bedarf erneut prüfen |
| Keine CI-Konfiguration | Keine automatischen Checks auf GitHub | Bewusst keine umfangreiche CI eingeführt; als optionaler nächster Schritt dokumentiert |
| Base-Images nicht per Digest gepinnt | Geringere Reproduzierbarkeit | Release-Backlog |
| Dokumentation überwiegend deutsch | Kleinere Hürde für internationales Publikum | README englisch; Übersetzung als Backlog |

---

## 10. Empfehlung und konkrete nächste Schritte

### Empfehlung: **CONDITIONAL-GO**

Es wurden **keine echten Secrets** gefunden; die Anwendung ist qualifiziert, die Dokumentation ist
veröffentlichungsfähig vorbereitet, und der Lizenzstatus ist geklärt (MIT bestätigt). Die Veröffentlichung war
an vier Bedingungen geknüpft; sie wurden mit der Freigabe vom 2026-12-17 erfüllt:

1. **Lizenz freigeben:** MIT und Copyright-Zeile `OpenPortfolio contributors` wurden bestätigt.
2. **Historienbereinigung freigeben und ausführen:** separate Publikationskopie, `git-filter-repo` mit
   Mailmap und Redaktionsregeln, erneute Secret-/PII-Prüfung, Mapping nur in privater Betreiberablage.
   Original blieb unverändert.
3. **GitHub-Repository erstellen** (`kaichri/open-portfolio`, PUBLIC, ohne Initialisierung) und ausschließlich
   die bereinigte `main` plus die sieben Tags pushen.
4. **Nachkontrolle:** Remote-HEAD, Remote-Tags, Sichtbarkeit, README/License, Git-Status; GitHub-
   Sicherheitseinstellungen aktivieren.

### Konkrete Reihenfolge nach Freigabe

1. Freigabe von Lizenz und Bereinigungsplan dokumentieren.
2. Sanitiserten Dokumentationscommit im Original unverändert lassen; im Original bleibt `m5-complete` auf
   `3a5be8a`.
3. Publikationskopie erstellen; Codex-Refs/unreachable Objekte nicht übernehmen; `main` + Tags prüfen.
4. `git-filter-repo` mit Mailmap und Regeln ausführen; finale Zuordnung nur in der privaten Betreiberablage
   festhalten; Nachkontrolle durchführen.
5. Dokumentationsstand ist als Tip-Commit in der bereinigten Historie enthalten; `git fsck`, `git status`,
   `gitleaks`, Linkprüfung und Stichproben erneut ausführen.
6. Leeres öffentliches Repository `kaichri/open-portfolio` anlegen (keine README/License/.gitignore-
   Initialisierung), Remote setzen, `main` und alle sieben Tags pushen.
7. Sichtbarkeit PUBLIC, Remote-HEAD = `main`, Remote-Tags und Tag-Ziele verifizieren; README, LICENSE,
   SECURITY.md und Topics prüfen.
8. Sicherheitseinstellungen aktivieren (Private Vulnerability Reporting, Secret Scanning + Push Protection,
   Dependabot, Branch Protection).
9. Abschließenden `git status` prüfen; die Zuordnung Original → veröffentlicht ausschließlich im privaten
   Release-Protokoll festhalten.

**Kein NO-GO.** Die Historienbereinigung wurde freigegeben und ausgeführt; die Lizenz wurde bestätigt.

---

## 11. Vertrauliche Detailbefunde

Die vollständigen vertraulichen Details (konkrete persönliche E-Mail-Adresse, vollständige lokale Pfade,
Co-hosted-Dienstliste, interne Ports, Host-/Image-Details, exakte Ersetzungsregeln, Trockenlauf-Kommando und
finales Commit-/Tag-Mapping) liegen ausschließlich in der lokalen Betreiberablage außerhalb des Repositories.
Sie sind **nicht** Bestandteil dieses Repositorys und wurden nicht in die Publikationskopie übernommen.
