-- OpenPortfolio M4.1b Schema: Revision-Keyed Performance Cache & EUR FX Lookup Index
-- Invalidate any legacy pre-M4.1b cached valuation snapshots so historical asOf FIFO & FX fixes apply cleanly (K01/K11/K18).

UPDATE valuation_snapshots SET valid = 0 WHERE valid = 1;

CREATE INDEX ix_fx_quotes_eur_lookup
    ON fx_quotes (base_currency, quote_currency, quote_date DESC, revision DESC);

CREATE TABLE performance_snapshots (
    id              TEXT PRIMARY KEY,
    scope_key       TEXT NOT NULL,
    scope_hash      TEXT NOT NULL,
    from_date       TEXT NOT NULL,
    to_date         TEXT NOT NULL,
    method_version  TEXT NOT NULL,
    input_revision  INTEGER NOT NULL CHECK (input_revision >= 0),
    payload_json    TEXT NOT NULL,
    valid           INTEGER NOT NULL DEFAULT 1 CHECK (valid IN (0, 1)),
    created_at      TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX ux_performance_snapshots_key
    ON performance_snapshots (scope_key, scope_hash, from_date, to_date, method_version, input_revision);

CREATE INDEX ix_performance_snapshots_created
    ON performance_snapshots (created_at DESC);
