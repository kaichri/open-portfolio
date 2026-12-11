# M0 · Offene Integrationsnachweise und Verifikationsplan

Stand: 2026-12-11 · Ergebnis aus Meilenstein M0

Diese Checkliste trennt **bestätigte Projektentscheidungen** klar von **noch nicht verifizierten externen Schnittstellen, realen Dokumentformaten und produktiven Host-Parametern**. Keine dieser offenen Schnittstellen wird blind angenommen oder im Repository mit realen privaten Daten hinterlegt.

| Nr. | Bereich | Aktueller Stand (M0) | Erforderlicher Nachweis vor produktiver Nutzung | Ziel-Meilenstein |
| --- | --- | --- | --- | --- |
| IN-01 | **Flatex AT reale PDF-Layouts** | Synthetischer Parser `flatex-at-synthetic-v1` deckt Kauf, Verkauf und Dividende ab; unbekannte PDFs liefern `UNSUPPORTED_FORMAT` | Privaten lokalen Abgleich realer Flatex-AT-Belege (Kauf, Verkauf, Sparplan, Fondsausschüttung mit Agio/KESt/Quellensteuer, Storno, Zins-/Kreditabrechnung) durchführen und abstrahierte Layout-Profile (`flatex-at-v1`) ohne private Daten ergänzen | Vor erstem Real-Import (M1 -> M2) |
| IN-02 | **Reales historisches Parqet-Exportformat** | **Unverifiziert** (im beobachteten Parqet-Basistarif gesperrt). Synthetischer Beispieladapter `parqet-synthetic-example-v0` verifiziert nur Cutover-, Überlappungs- und Konfliktmechanik | Vom Eigentümer freigegebenen realen Parqet-Export lokal außerhalb des Repos inspizieren (Spalten, Datums-/Zahlenformat, Währungen, Transfers, Splits, Gebühren/Steuern) und dedizierten Adapter bauen | Vor historischer Migration |
| IN-03 | **Kostenbasis-Methode (FIFO vs. Durchschnitt)** | `FIFO_V1` als reproduzierbarer V1-Standard implementiert | Produktentscheidung bestätigen, ob für österreichische Depots zusätzlich ein gleitendes Durchschnittskostenverfahren für die Anzeige gewünscht ist (Steuerberechnung bleibt außerhalb V1) | M0 / M2 |
| IN-04 | **Flatex-Kreditvertrag & Sicherheitenregeln** | Datenmodell und DB-Isolation (`Coinbase != Flatex-Sicherheit`) verankert | Reale Vertragsgrenzen (Kreditlimit, Beleihungssätze je Instrument/Klasse, Kappungen, Zinsberechnung/Kapitalisierung, Warn- und Nachschussschwellen) lokal erfassen und als versionierte Vertragsregeln abbilden | M4 |
| IN-05 | **Coinbase API-Abdeckung** | Getrennte Konten und interne Transfermodellierung vorbereitet; keine produktiven API-Calls | Mit lesendem API-Key (minimaler Leseumfang) am eigenen Konto prüfen, welche Historie über App Track APIs vs. Advanced Trade Fills abgedeckt ist (Käufe, Verkäufe, Swaps, Staking-Rewards, Ein-/Auszahlungen, Gebühren) und ob ein CSV-Fallback nötig ist | M3 |
| IN-06 | **Market Monitor & historische Kurs-/FX-Quellen** | Kein Market-Monitor-Code im Workspace vorhanden | Vertrag/API des bestehenden OpenClaw Market Monitors prüfen; Testuniversum (EUR-ETF, USD-Aktie, ETC, Krypto inkl. Wochenende, EZB-FX) auf historische Abdeckung, Zeitstempel, Corporate Actions und Lizenz prüfen; Fallback-Feed festlegen | M2 |
| IN-07 | **Synology DS423+ & Tailscale-Netzpfad** | 18 GB RAM als Projektvorgabe dokumentiert (offizielle Synology-Spec nennt 6 GB); kein produktiver Eingriff erfolgt | Auf der NAS DSM-Version, Container-Manager-Version, tatsächlich verfügbaren RAM, Tailscale-Serve-HTTPS-Pfad und Backup-Zielpfade verifizieren | M5 |
| IN-08 | **OpenClaw MCP-Kompatibilität** | Lesender `/mcp`-Vertrag spezifiziert | Installierte OpenClaw-Version, Streamable-HTTP-Transport und Auth-Mechanismus im Tailnet testen | M6 |

## Regeln für die Nachweisführung

1. Reale Belege, Exporte, API-Keys, Kontostände und Namen verlassen niemals den privaten Zugriffsspeicher und werden **nicht** im Repository gespeichert.
2. Jeder abgeschlossene Nachweis ergänzt die zugehörige Spezifikation sowie deterministische **synthetische** Test-Fixtures im Repository.
3. Unbekannte Formate werden vom Parser stets explizit abgewiesen (`UNSUPPORTED_FORMAT` / `PARSE_FAILED`) — niemals still ignoriert oder geraten.
