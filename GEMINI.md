# Einstieg für Gemini

1. [AGENTS.md](AGENTS.md) für dauerhafte Projektregeln, [HANDOFF.md](HANDOFF.md) für den aktuellen Stand und [ADRs](docs/adr/ADR-0001-backend-stack-and-modular-monolith.md) lesen.
2. [Roadmap](docs/roadmap.md), [Feature-Matrix](docs/analysis/feature-inventory.md), [Domänenmodell](docs/architecture/domain-model.md) und [API-Anforderungen](docs/architecture/api-requirements.md) für den aktiven Meilenstein lesen.
3. Für UI-Arbeit [Wireframes](docs/references/parqet/README.md), [Interaktionsregeln](docs/design/interaction-spec.md), [Komponentenkatalog](docs/design/component-catalog.md), [Design-Tokens](docs/design/design-tokens.json) und [UI-Abnahme](docs/testing/ui-acceptance.md) verwenden.

Der Fachkern läuft als schlanker, ressourcenschonender **Go**-Monolith mit eingebetteter **SQLite**-Datenbank (`modernc.org/sqlite`, WAL, `STRICT`, `cockroachdb/apd/v3`), versionierten SQL-Migrationen, atomaren `VACUUM INTO`-Backups, On-Demand-`pdftotext` und `go:embed`-Auslieferung der **React-/TypeScript-/Vite-/Tailwind-/shadcn/ui-/Motion-/ECharts-/TanStack-PWA** in einem einzigen Non-Root-Docker-Container.

Parqet-Zugriff ist nicht erforderlich. Browser und Playwright prüfen die lokale OpenPortfolio-Anwendung aktiv. Reale Zugangsdaten, Belege und produktive Systeme bleiben außerhalb des Repositories. Aktueller Stand und nächste Schritte stehen im [Handoff](HANDOFF.md).
