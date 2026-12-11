# ADR-0001: Backend-Stack, modularer Monolith und lokale Entwicklungslaufzeit

- **Status:** Angenommen
- **Datum:** 2026-12-11
- **Meilenstein:** M0 / M1

## Kontext

OpenPortfolio ist eine selbst gehostete persönliche Single-User-Anwendung für eine Synology DS423+ mit begrenztem Ressourcenbudget. Die Spezifikation verlangt Java, Spring Boot, PostgreSQL, Flyway und Docker Compose sowie deterministische Facharithmetik und Container-Integrationstests. Auf der Entwicklungsmaschine ist JDK 25.0.2 LTS mit Apache Maven 3.9.12 installiert; Open-Source-Support für Spring Boot 3.5 endete im Juni 2026.

## Entscheidung

1. **Laufzeit und Framework:** Das Backend wird mit **Java 25 LTS**, **Spring Boot 4.x** (Maven) und **PostgreSQL 17** umgesetzt.
2. **Modularer Monolith ohne unnötige Infrastruktur:** Ein einzelner Spring-Boot-Dienst mit klar getrennten Paketgrenzen (`account`, `ledger`, `costbasis`, `imports`, `credit`, `shared`) teilt eine PostgreSQL-Datenbank. Es werden kein Message Broker, keine Microservices und kein mandantenfähiges Mehrbenutzermodell eingeführt.
3. **Schema-Versionierung:** Sämtliche Datenbanktabellen, Constraints und Indizes werden ausschließlich über versionierte **Flyway**-SQL-Migrationen (`db/migration/V*.sql`) verwaltet. Hibernate `ddl-auto` bleibt auf `validate`.
4. **Persistenz:** Spring Data JPA / JDBC gegen PostgreSQL mit expliziten `numeric`-Spalten und Datenbank-Constraints als letzte Sicherheitsinstanz (Unique-Indizes, Foreign Keys, Check-Constraints).
5. **Lokale Laufzeit:** Eine zentrale `docker-compose.yml` stellt das lokale Entwicklungsprofil (`postgres` im internen Netz bzw. lokal gebunden auf `127.0.0.1` für Entwicklung, optional App-Container) bereit. Integrationstests nutzen **Testcontainers** mit echtem PostgreSQL.

## Konsequenzen

- **Positiv:** Aktive LTS-Plattform (Java 25 + Spring Boot 4), geringer Speicher- und Betriebsaufwand für die DS423+, volle Transaktionskonsistenz über Modulgrenzen hinweg.
- **Negativ / Risiko:** Spring Boot 4 nutzt modulare Starter (`spring-boot-starter-webmvc`, `spring-boot-starter-flyway`, `spring-boot-starter-webmvc-test`), die explizit gepflegt werden müssen.
- **Prüfpunkt:** Speicherverbrauch unter Last auf der DS423+ wird in M5 gemessen.
