# OpenPortfolio · Release-Backlog (MVP First)

Stand: 2026-12-16

Dieses Backlog hält Themen fest, die gemäß der Prioritätsänderung **OpenPortfolio MVP First** den MVP auf der Synology DS423+ (Zielrelease **v0.1.0**) nicht blockieren. Sie werden erst nach dem MVP bzw. in v0.2.0+ angegangen, sofern der tatsächliche Betrieb sie als relevant zeigt.

Release-Blocker bleiben ausschließlich: nachgewiesener Datenverlust/-korruption im normalen Betrieb; materiell falsche Finanzberechnungen; unzureichende Authentifizierung/Zugriffssicherheit; grundlegende Funktions-/Deployment-Probleme; fehlende einfache, überprüfbare Datensicherung.

## Zurückgestellte Themen

### Backup/Restore-Randfälle (nicht blockierend)
- **L-23:** Explizit konfigurierter Custom-Scratch wächst bei wiederholten Recovery-Crash-Loops `O(k)`; Default-Scratch ist auf `O(1)` begrenzt.
- **L-24:** Fünf nachgelagerte Copy-/Sync-Stellen im Restore melden rohe I/O-Fehler nur zur Diagnose (keine ENOSPC-Klassifikation).
- **L-25:** L-18-Randfälle der Fresh-Case-2-Heuristik (Zero-Event-/Zero-Document-/Zero-Receipt-Guard).
- **L-26:** Schema-Typprüfung nur über `schema_migrations`-Spaltenzugriff und `LIKE 'sqlite_%'`-Wildcard ohne Escape-Sonderfälle.
- **L-11:** 32-MiB-Heuristik in `PlanRestore`; `verify-backup`-Default-Scratch im Bundle-Elternverzeichnis (für `:ro`-Mounts `--scratch-dir`).
- **L-07:** Nicht-kooperativer lokaler Akteur mit Schreibrecht im Elternverzeichnis außerhalb des Advisory-Lock-Threat-Models.
- **L-21(c):** Config-only-Ziel + leere 0-Tabellen-DB gilt als Bootstrap.
- **Windows-Grenzen:** Kein Benutzerraum-Directory-`fsync`; Windows-Quota-/Storage-Grenzen nur theoretisch; SUBST-/gemappte-Laufwerk-Aliase werden nicht als Alias erkannt (Restgrenze); reale Stromausfall-/Hardware-Garantien nicht nachgewiesen.
- **Manifest-Minor-Laxheiten:** `SHA256SUMS` ohne finales LF, `integrityCheck` case-insensitiv; Integrität ≠ Authentizität (Signatur/Pinning/verschlüsselte Off-NAS-Backups in M5).

### Erweiterte Recovery-Automatisierung
- Zusätzliche Automatisierung seltener Recovery-Zustände und Legacy-Komfortpfade; Option C′ und die bestehende Zustandsmaschine bleiben unverändert.

### Seltene numerische Sonderfälle
- Nur sofern zuverlässig als nicht berechenbar erkannt (`NUMERICAL_LIMIT`/Unsicherheitsstatus); keine Ausweitung auf theoretische Vollständigkeit im MVP.

### Performance, Konfiguration, Komfort, Kosmetik, Zusatztests
- Weitere Performanceoptimierungen und 20k-/Langzeit-Benchmarks außerhalb der M4.3c-Release-Qualifikation.
- Erweiterte Konfigurationsmöglichkeiten, Komfortfunktionen und kosmetische UI-Verbesserungen.
- Zusätzliche Testabdeckung außerhalb materieller Risiken.
- **N-20:** Flaky Playwright-Locator / Abschlussdoku (im Rahmen der kompakten M4.3c-Qualifikation prüfen).

## Nicht Bestandteil des MVP-Backlogs

Deployment, produktive Datenimporte und externe Änderungen (NAS, Tailscale, Coinbase-Livezugriff, echte Finanzdaten) benötigen weiterhin die ausdrückliche Freigabe des Auftraggebers. Parqet bleibt während der Evaluierungsphase Referenzsystem; echte Finanzdaten werden erst nach gesonderter Freigabe und vorhandener Datensicherung importiert.
