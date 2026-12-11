# Einstieg für Gemini

1. [AGENTS.md](AGENTS.md) für dauerhafte Projektregeln und [HANDOFF.md](HANDOFF.md) für den aktuellen Stand lesen.
2. [Roadmap](docs/roadmap.md), [Feature-Matrix](docs/analysis/feature-inventory.md), [Domänenmodell](docs/architecture/domain-model.md) und [API-Anforderungen](docs/architecture/api-requirements.md) für M0/M1 lesen.
3. Für UI-Arbeit [Wireframes](docs/references/parqet/README.md), [Interaktionsregeln](docs/design/interaction-spec.md), [Komponentenkatalog](docs/design/component-catalog.md) und [UI-Abnahme](docs/testing/ui-acceptance.md) verwenden.

Phase 1 und 1.5 liefern Dokumentation. Der Workspace enthält noch keinen Anwendungscode. Der erste Entwicklungsschnitt ist lokales, transaktionales Ledger mit Flatex-PDF-Vorschau, deduplizierter Übernahme und Rechenreferenzen. PostgreSQL/Flyway und Spring Boot tragen den Fachkern. Das Frontend folgt als React-/TypeScript-/Vite-PWA; die Detailentscheidungen stehen in AGENTS.md.

Parqet-Zugriff ist für Phase 2 nicht erforderlich. Browser und Playwright können die lokale OpenPortfolio-Anwendung verwenden. Reale Zugangsdaten, Belege und produktive Systeme sind für den Start entbehrlich. Der nutzbare Startprompt steht im [Handoff](HANDOFF.md#startprompt-für-gemini).
