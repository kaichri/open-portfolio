# OpenPortfolio · Release-Backlog (MVP First)

Stand: 2026-12-16

Dieses Backlog hält Themen fest, die gemäß der Prioritätsänderung **OpenPortfolio MVP First** den MVP auf der Synology DS423+ (Zielrelease **v0.1.0**) nicht blockieren. Sie werden erst nach dem MVP bzw. in v0.2.0+ angegangen, sofern der tatsächliche Betrieb sie als relevant zeigt.

Release-Blocker bleiben ausschließlich: nachgewiesener Datenverlust/-korruption im normalen Betrieb; materiell falsche Finanzberechnungen; unzureichende Authentifizierung/Zugriffssicherheit; grundlegende Funktions-/Deployment-Probleme; fehlende einfache, überprüfbare Datensicherung.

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

### Performance, Konfiguration, Komfort, Kosmetik, Zusatztests
- Weitere Performanceoptimierungen (z. B. ECharts-Chunk-Splitting, zusätzliche 20k-/Langzeit-Benchmarks) nach realer DS423+-Evaluierung in v0.2.0+.
- Erweiterte Konfigurationsmöglichkeiten, Komfortfunktionen und kosmetische UI-Verbesserungen (inkl. ggf. feinerer Playwright-Locator-Eingrenzung in `m2a-ui.spec.ts:141` und Firefox/WebKit-Zusatzläufen).
- Zusätzliche Testabdeckung außerhalb materieller Risiken (z. B. dedizierter `0004→0005`-Upgrade-Migrationstest).

## Nicht Bestandteil des MVP-Backlogs

Deployment, produktive Datenimporte und externe Änderungen (NAS, Tailscale, Coinbase-Livezugriff, echte Finanzdaten) benötigen weiterhin die ausdrückliche Freigabe des Auftraggebers. Parqet bleibt während der Evaluierungsphase Referenzsystem; echte Finanzdaten werden erst nach gesonderter Freigabe und vorhandener Datensicherung importiert.
