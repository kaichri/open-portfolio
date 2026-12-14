-- OpenPortfolio M4 Schema: Credit Collateral Rules (ISIN/Venue, versioned/dated), Interest Rates,
-- Broker-Reported Availability Snapshots (incl. open orders & restrictions), and Configurable Stress Scenarios.
-- All financial values, rates, and lending factors are stored as canonical decimal TEXT strings (never REAL).
-- Coinbase accounts remain strictly excluded from Flatex credit collateral via existing CHECK constraints and triggers.

CREATE TABLE instrument_lending_factors (
    id              TEXT PRIMARY KEY,
    instrument_id   TEXT NOT NULL REFERENCES instruments(id) ON DELETE CASCADE,
    venue           TEXT NOT NULL DEFAULT '',
    lending_factor  TEXT NOT NULL CHECK (length(lending_factor) > 0 AND lending_factor NOT GLOB '*[^0-9.]*'),
    rule_source     TEXT NOT NULL CHECK (rule_source IN ('CONTRACT_CONFIRMED', 'USER_CONFIGURED', 'UNCONFIRMED_MODEL')),
    valid_from      TEXT NOT NULL,
    valid_to        TEXT,
    notes           TEXT,
    created_at      TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX ux_instrument_lending_factors_key
    ON instrument_lending_factors (instrument_id, venue, valid_from);

CREATE INDEX ix_instrument_lending_factors_lookup
    ON instrument_lending_factors (instrument_id, valid_from DESC);

CREATE TABLE credit_facility_rates (
    id              TEXT PRIMARY KEY,
    facility_id     TEXT NOT NULL REFERENCES credit_facilities(id) ON DELETE CASCADE,
    annual_rate_pct TEXT NOT NULL CHECK (length(annual_rate_pct) > 0 AND annual_rate_pct NOT GLOB '*[^0-9.]*'),
    rate_source     TEXT NOT NULL CHECK (rate_source IN ('CONTRACT_CONFIRMED', 'USER_CONFIGURED', 'UNCONFIRMED_MODEL')),
    valid_from      TEXT NOT NULL,
    valid_to        TEXT,
    notes           TEXT,
    created_at      TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX ux_credit_facility_rates_key
    ON credit_facility_rates (facility_id, valid_from);

CREATE TABLE credit_facility_external_snapshots (
    id                      TEXT PRIMARY KEY,
    facility_id             TEXT NOT NULL REFERENCES credit_facilities(id) ON DELETE CASCADE,
    as_of                   TEXT NOT NULL,
    reported_available_eur  TEXT NOT NULL CHECK (length(reported_available_eur) > 0 AND reported_available_eur NOT GLOB '*[^0-9.-]*'),
    open_orders_reserved_eur TEXT NOT NULL DEFAULT '0.00' CHECK (length(open_orders_reserved_eur) > 0 AND open_orders_reserved_eur NOT GLOB '*[^0-9.]*'),
    other_restrictions_eur  TEXT NOT NULL DEFAULT '0.00' CHECK (length(other_restrictions_eur) > 0 AND other_restrictions_eur NOT GLOB '*[^0-9.]*'),
    source_label            TEXT NOT NULL,
    notes                   TEXT,
    created_at              TEXT NOT NULL
) STRICT;

CREATE INDEX ix_credit_external_snapshots_facility_asof
    ON credit_facility_external_snapshots (facility_id, as_of DESC, created_at DESC);

CREATE TABLE credit_stress_scenarios (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    description TEXT,
    config_json TEXT NOT NULL,
    is_preset   INTEGER NOT NULL DEFAULT 0 CHECK (is_preset IN (0, 1)),
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
) STRICT;
